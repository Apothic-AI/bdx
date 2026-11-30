package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// backend is the SQL transport for the beads Dolt database. bdx never writes
// bead metadata through it; bead metadata always goes through `bd`. It is used
// for the bdx_schemas table and for read-only JSON queries over
// issues.metadata.
type backend struct {
	mode     string // "server" or "embedded"
	database string
	info     *doltInfo

	sqlDB   *sql.DB // server mode
	dataDir string  // embedded mode
	doltBin string  // embedded mode
}

// dbOverrides carries the CLI flags that override the values reported by
// `bd dolt show --json`.
type dbOverrides struct {
	database    string
	host        string
	port        int
	hasDatabase bool
	hasHost     bool
	hasPort     bool
}

func newBackend(info *doltInfo, ov dbOverrides) (*backend, error) {
	if info.Embedded {
		if ov.hasHost || ov.hasPort {
			return nil, fmt.Errorf("--host/--port only apply in server mode; this beads project is embedded (data dir %s)", info.DataDir)
		}
		db := info.Database
		if ov.hasDatabase {
			db = ov.database
		}
		if db == "" {
			return nil, fmt.Errorf("bd dolt show --json did not report a database name")
		}
		if info.DataDir == "" {
			return nil, fmt.Errorf("bd dolt show --json did not report data_dir for embedded mode")
		}
		doltBin, err := exec.LookPath("dolt")
		if err != nil {
			return nil, fmt.Errorf("embedded mode needs the dolt CLI on PATH (bd runs Dolt in-process; bdx does not): %w", err)
		}
		return &backend{mode: "embedded", database: db, info: info, dataDir: info.DataDir, doltBin: doltBin}, nil
	}

	host := info.Host
	if host == "" {
		host = "127.0.0.1"
	}
	if ov.hasHost {
		host = ov.host
	}
	port := info.Port
	if port == 0 {
		port = 3307
	}
	if ov.hasPort {
		port = ov.port
	}
	db := info.Database
	if ov.hasDatabase {
		db = ov.database
	}
	if db == "" {
		return nil, fmt.Errorf("bd dolt show --json did not report a database name")
	}

	cfg := mysql.NewConfig()
	cfg.User = info.User
	if cfg.User == "" {
		cfg.User = "root"
	}
	// bd does not report a password. The fleet server has none; other
	// deployments can set BDX_MYSQL_PASSWORD (never printed).
	cfg.Passwd = os.Getenv("BDX_MYSQL_PASSWORD")
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(host, strconv.Itoa(port))
	cfg.DBName = db
	cfg.Timeout = 5 * time.Second
	cfg.ReadTimeout = 30 * time.Second
	cfg.WriteTimeout = 30 * time.Second
	cfg.AllowNativePasswords = true
	if info.TLS {
		cfg.TLSConfig = "preferred"
	}

	sqlDB, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, fmt.Errorf("cannot open MySQL connection to %s: %w", cfg.Addr, err)
	}
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetConnMaxIdleTime(time.Minute)
	return &backend{mode: "server", database: db, info: info, sqlDB: sqlDB}, nil
}

func (b *backend) Close() {
	if b.sqlDB != nil {
		_ = b.sqlDB.Close()
	}
}

// Address is the human address of the data source: host:port in server mode,
// the data dir in embedded mode.
func (b *backend) Address() string {
	if b.mode == "embedded" {
		return b.dataDir
	}
	host := b.info.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := b.info.Port
	if port == 0 {
		port = 3307
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func (b *backend) qualified(table string) string {
	return quoteIdent(b.database) + "." + quoteIdent(table)
}

// Verify proves the transport works before anything is created or read.
func (b *backend) Verify() error {
	if _, err := b.Query("SELECT 1 AS ok"); err != nil {
		if b.mode == "server" {
			return fmt.Errorf("cannot connect to the Dolt server at %s (database %q): %w", b.Address(), b.database, err)
		}
		return fmt.Errorf("cannot run 'dolt sql' against %s: %w", b.dataDir, err)
	}
	return nil
}

func (b *backend) TableExists(table string) (bool, error) {
	q := fmt.Sprintf("SELECT COUNT(*) AS n FROM information_schema.tables WHERE table_schema = %s AND table_name = %s",
		quoteSQL(b.database), quoteSQL(table))
	rows, err := b.Query(q)
	if err != nil {
		return false, err
	}
	if len(rows) == 0 {
		return false, fmt.Errorf("information_schema query returned no rows")
	}
	return asInt(rows[0]["n"]) > 0, nil
}

func (b *backend) Query(q string) ([]map[string]any, error) {
	if b.sqlDB != nil {
		return b.queryServer(q)
	}
	return b.queryEmbedded(q)
}

func (b *backend) Exec(q string) error {
	if b.sqlDB != nil {
		_, err := b.sqlDB.Exec(q)
		if err != nil {
			return fmt.Errorf("SQL failed: %w", err)
		}
		return nil
	}
	cmd := exec.Command(b.doltBin, "--data-dir", b.dataDir, "sql", "-q", q)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("dolt sql failed: %s", oneLine(stderr.String(), stdout.String(), err.Error()))
	}
	return nil
}

func (b *backend) queryServer(q string) ([]map[string]any, error) {
	rows, err := b.sqlDB.Query(q)
	if err != nil {
		return nil, fmt.Errorf("SQL failed: %w", err)
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("cannot read result columns: %w", err)
	}
	var out []map[string]any
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("cannot read result row: %w", err)
		}
		row := make(map[string]any, len(cols))
		for i, c := range cols {
			row[strings.ToLower(c)] = normValue(vals[i])
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("result stream failed: %w", err)
	}
	return out, nil
}

func (b *backend) queryEmbedded(q string) ([]map[string]any, error) {
	cmd := exec.Command(b.doltBin, "--data-dir", b.dataDir, "sql", "-q", q, "-r", "json")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("dolt sql failed: %s", oneLine(stderr.String(), stdout.String(), err.Error()))
	}

	// Dolt prints {} for a zero-row result and {"rows":[...]} otherwise.
	var raw struct {
		Rows []map[string]any `json:"rows"`
	}
	dec := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("cannot parse 'dolt sql -r json' output: %w (output: %s)", err, snippet(stdout.String()))
	}
	out := make([]map[string]any, 0, len(raw.Rows))
	for _, r := range raw.Rows {
		row := make(map[string]any, len(r))
		for k, v := range r {
			row[strings.ToLower(k)] = normValue(v)
		}
		out = append(out, row)
	}
	return out, nil
}

// normValue makes server-mode and embedded-mode results look the same:
// numbers become json.Number, JSON documents become their JSON text, and
// binary/text become string.
func normValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case []byte:
		return string(x)
	case string:
		return x
	case bool:
		return x
	case int64:
		return json.Number(strconv.FormatInt(x, 10))
	case uint64:
		return json.Number(strconv.FormatUint(x, 10))
	case float64:
		return json.Number(strconv.FormatFloat(x, 'g', -1, 64))
	case time.Time:
		return x.UTC().Format(time.RFC3339)
	case map[string]any, []any:
		b, err := json.Marshal(x)
		if err != nil {
			return nil
		}
		return string(b)
	default:
		return fmt.Sprint(x)
	}
}

func asInt(v any) int {
	switch x := v.(type) {
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case int64:
		return int(x)
	case int:
		return x
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(x)
		return n
	default:
		return 0
	}
}

func asString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case []byte:
		return string(x)
	default:
		return fmt.Sprint(x)
	}
}

// quoteSQL renders a MySQL string literal. Backslashes and quotes are
// escaped; the result is safe for both the MySQL protocol and `dolt sql`.
func quoteSQL(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		switch r {
		case 0:
			b.WriteString(`\0`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case 0x1a:
			b.WriteString(`\Z`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func quoteIdent(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}

func oneLine(parts ...string) string {
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if i := strings.IndexByte(p, '\n'); i >= 0 {
			p = p[:i]
		}
		return strings.TrimSpace(p)
	}
	return "no error output"
}

func snippet(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
