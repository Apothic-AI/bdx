package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// doltInfo mirrors the stable JSON emitted by `bd dolt show --json`. Parsing
// the JSON (rather than the human output) is deliberate: embedded mode is only
// visible as a field in the JSON.
type doltInfo struct {
	Backend       string `json:"backend"`
	ConnectionOK  bool   `json:"connection_ok"`
	Database      string `json:"database"`
	DataDir       string `json:"data_dir"`
	Embedded      bool   `json:"embedded"`
	Host          string `json:"host"`
	Port          int    `json:"port"`
	SchemaVersion int    `json:"schema_version"`
	SharedServer  bool   `json:"shared_server"`
	TLS           bool   `json:"tls"`
	User          string `json:"user"`
}

// runBD runs the beads CLI. bd is the only writer of bead metadata and also the
// mode-agnostic reader used for single-bead reads.
func runBD(args ...string) (stdout, stderr string, err error) {
	if _, lookErr := exec.LookPath("bd"); lookErr != nil {
		return "", "", fmt.Errorf("bd executable not found in PATH: %w", lookErr)
	}
	cmd := exec.Command("bd", args...)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func bdDoltShow() (*doltInfo, error) {
	out, errOut, err := runBD("dolt", "show", "--json")
	if err != nil {
		return nil, fmt.Errorf("bd dolt show --json failed: %s", oneLine(errOut, out, err.Error()))
	}
	var info doltInfo
	dec := json.NewDecoder(strings.NewReader(out))
	dec.UseNumber()
	if err := dec.Decode(&info); err != nil {
		return nil, fmt.Errorf("cannot parse 'bd dolt show --json' output: %w", err)
	}
	if info.Backend != "" && info.Backend != "dolt" {
		return nil, fmt.Errorf("unsupported beads backend %q (bdx needs the Dolt backend)", info.Backend)
	}
	if info.Database == "" {
		return nil, fmt.Errorf("bd dolt show --json did not report a database name")
	}
	return &info, nil
}

// bdShowBead returns the bead object and its full metadata map. The read half
// of every read-modify-write goes through bd, so the data written back is
// exactly the data bd itself sees.
func bdShowBead(id string) (map[string]any, error) {
	out, errOut, err := runBD("show", "--json", id)
	if err != nil {
		msg := oneLine(errOut, out, err.Error())
		return nil, fmt.Errorf("bead %s not found: %s", id, msg)
	}
	var arr []map[string]any
	dec := json.NewDecoder(strings.NewReader(out))
	dec.UseNumber()
	if err := dec.Decode(&arr); err != nil {
		return nil, fmt.Errorf("cannot parse 'bd show --json' output for %s: %w", id, err)
	}
	if len(arr) == 0 {
		return nil, fmt.Errorf("bead %s not found", id)
	}
	return arr[0], nil
}

func metadataOf(bead map[string]any) (map[string]any, error) {
	v, ok := bead["metadata"]
	if !ok || v == nil {
		return map[string]any{}, nil
	}
	md, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("bead metadata is not a JSON object; refusing to modify it")
	}
	return md, nil
}

// bdxMap reads the `bdx` top-level metadata key: a map of schema name to that
// schema's data object. Every other top-level metadata key is left alone.
func bdxMap(md map[string]any) (map[string]any, error) {
	v, ok := md["bdx"]
	if !ok || v == nil {
		return map[string]any{}, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("metadata key \"bdx\" is not a JSON object; refusing to overwrite it")
	}
	return m, nil
}

// bdxSchemaData returns the data object for one named schema, creating it when
// absent. The returned map is the live nested map and is written back by
// bdWriteBdx.
func bdxSchemaData(m map[string]any, name string) (map[string]any, error) {
	v, ok := m[name]
	if !ok || v == nil {
		data := map[string]any{}
		m[name] = data
		return data, nil
	}
	data, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("bdx data for schema %q is not a JSON object; refusing to overwrite it", name)
	}
	return data, nil
}

// bdWriteBdx writes the whole `bdx` map back through bd. Sibling schemas and
// other top-level metadata keys are preserved because the full map is written.
func bdWriteBdx(beadID string, md map[string]any, m map[string]any) error {
	md["bdx"] = m
	data, err := json.Marshal(md)
	if err != nil {
		return fmt.Errorf("cannot encode metadata: %w", err)
	}
	dir, err := os.MkdirTemp("", "bdx-meta-")
	if err != nil {
		return fmt.Errorf("cannot create temp directory: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "metadata.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("cannot write temp metadata file: %w", err)
	}
	out, errOut, err := runBD("update", beadID, "--metadata", "@"+path)
	if err != nil {
		return fmt.Errorf("bd update %s --metadata failed: %s", beadID, oneLine(errOut, out, err.Error()))
	}
	return nil
}
