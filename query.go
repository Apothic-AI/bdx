package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// The query language is deliberately small. It supports:
//
//   path = value | path != value | path < value | path <= value
//   path > value | path >= value
//   path CONTAINS value
//   path IS NULL | path IS NOT NULL | path IS PRESENT | path IS NOT PRESENT
//   NOT expr, expr AND expr, expr OR expr, ( expr )
//
// A path is [schema.]property followed by .field, [index] (0-based) or [*]
// (array wildcard). The first segment is a schema name when it matches an
// installed schema; otherwise the default schema is used.
//
// Wildcards are implemented with JSON_CONTAINS(metadata, candidate, path)
// rather than JSON_EXTRACT(... '[*] ...') because Dolt 2.6 errors when a
// wildcard extraction is applied to an empty array.

type qSegKind int

const (
	segField qSegKind = iota
	segIndex
	segWildcard
)

type qSeg struct {
	kind  qSegKind
	name  string
	index int
}

type queryPath struct {
	raw  string
	segs []qSeg
}

type qNode interface {
	sqlExpr(*schemaCtx) (string, error)
}

type qAnd struct{ kids []qNode }
type qOr struct{ kids []qNode }
type qNot struct{ kid qNode }
type qCmp struct {
	path  *queryPath
	op    string
	value any
}
type qContains struct {
	path  *queryPath
	value any
}
type qIs struct {
	path    *queryPath
	present bool
}

func joinExpr(op string, kids []qNode, ctx *schemaCtx) (string, error) {
	if len(kids) == 0 {
		return "", fmt.Errorf("empty boolean expression")
	}
	if len(kids) == 1 {
		return kids[0].sqlExpr(ctx)
	}
	parts := make([]string, 0, len(kids))
	for _, k := range kids {
		s, err := k.sqlExpr(ctx)
		if err != nil {
			return "", err
		}
		parts = append(parts, "("+s+")")
	}
	return strings.Join(parts, " "+op+" "), nil
}

func (n *qAnd) sqlExpr(ctx *schemaCtx) (string, error) { return joinExpr("AND", n.kids, ctx) }
func (n *qOr) sqlExpr(ctx *schemaCtx) (string, error)  { return joinExpr("OR", n.kids, ctx) }

func (n *qNot) sqlExpr(ctx *schemaCtx) (string, error) {
	s, err := n.kid.sqlExpr(ctx)
	if err != nil {
		return "", err
	}
	return "NOT (" + s + ")", nil
}

// resolvePath decides which schema a path addresses and validates that its
// first property exists. It returns the schema and the path segments inside
// that schema's data object.
func resolvePath(ctx *schemaCtx, p *queryPath) (*storedSchema, []qSeg, error) {
	if len(p.segs) == 0 {
		return nil, nil, fmt.Errorf("empty path")
	}
	var s *storedSchema
	segs := p.segs
	if p.segs[0].kind == segField {
		if candidate, ok := ctx.byName[p.segs[0].name]; ok {
			s = candidate
			segs = p.segs[1:]
			if len(segs) == 0 {
				return nil, nil, fmt.Errorf("query path %q names a schema but no property", p.raw)
			}
		}
	}
	if s == nil {
		switch {
		case ctx.byName[defaultSchema] != nil:
			s = ctx.byName[defaultSchema]
		case len(ctx.list) == 1:
			s = ctx.list[0]
		default:
			return nil, nil, fmt.Errorf("query path %q is unqualified and no schema named %q is installed; qualify it as <schema>.<property> (available: %s)",
				p.raw, defaultSchema, ctx.namesList())
		}
	}
	if segs[0].kind != segField {
		return nil, nil, fmt.Errorf("query path %q must start with a property name", p.raw)
	}
	if len(s.Properties) > 0 {
		if _, ok := s.Properties[segs[0].name]; !ok {
			return nil, nil, fmt.Errorf("schema %q has no property %q (properties: %s)", s.Name, segs[0].name, strings.Join(s.PropertyNames, ", "))
		}
	}
	return s, segs, nil
}

func jsonPathExpr(schemaName string, segs []qSeg) string {
	var b strings.Builder
	b.WriteString("$")
	b.WriteString("." + jsonPathKey("bdx"))
	b.WriteString("." + jsonPathKey(schemaName))
	for _, seg := range segs {
		switch seg.kind {
		case segField:
			b.WriteString("." + jsonPathKey(seg.name))
		case segIndex:
			fmt.Fprintf(&b, "[%d]", seg.index)
		case segWildcard:
			b.WriteString("[*]")
		}
	}
	return b.String()
}

func jsonPathKey(k string) string {
	b, _ := json.Marshal(k)
	return string(b)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

func splitWildcard(segs []qSeg) (prefix, suffix []qSeg, has bool, err error) {
	for i, seg := range segs {
		if seg.kind != segWildcard {
			continue
		}
		if has {
			return nil, nil, false, fmt.Errorf("only one [*] wildcard is supported per path")
		}
		has = true
		prefix = segs[:i]
		suffix = segs[i+1:]
	}
	if !has {
		return nil, nil, false, nil
	}
	for _, seg := range suffix {
		if seg.kind != segField {
			return nil, nil, false, fmt.Errorf("after [*] only field names are supported (for example messages[*].author), not indexes or further wildcards")
		}
	}
	return prefix, suffix, true, nil
}

func wildcardCandidate(suffix []qSeg, value any) any {
	cur := value
	for i := len(suffix) - 1; i >= 0; i-- {
		cur = map[string]any{suffix[i].name: cur}
	}
	return cur
}

func (n *qCmp) sqlExpr(ctx *schemaCtx) (string, error) {
	s, segs, err := resolvePath(ctx, n.path)
	if err != nil {
		return "", err
	}
	prefix, suffix, hasWildcard, err := splitWildcard(segs)
	if err != nil {
		return "", err
	}
	if hasWildcard {
		if n.op != "=" && n.op != "!=" {
			return "", fmt.Errorf("operator %q is not supported on an array wildcard path; [*] supports only = and !=", n.op)
		}
		prefixPath := jsonPathExpr(s.Name, prefix)
		candidate := mustJSON(wildcardCandidate(suffix, n.value))
		expr := fmt.Sprintf("JSON_CONTAINS(metadata, %s, %s)", quoteSQL(candidate), quoteSQL(prefixPath))
		if n.op == "!=" {
			expr = "NOT (" + expr + ")"
		}
		return expr, nil
	}
	lhs := fmt.Sprintf("JSON_EXTRACT(metadata, %s)", quoteSQL(jsonPathExpr(s.Name, segs)))
	rhs := fmt.Sprintf("JSON_EXTRACT(%s, '$')", quoteSQL(mustJSON(n.value)))
	switch n.op {
	case "=":
		return lhs + " = " + rhs, nil
	case "!=":
		return "NOT (" + lhs + " = " + rhs + ")", nil
	case "<", "<=", ">", ">=":
		return lhs + " " + n.op + " " + rhs, nil
	default:
		return "", fmt.Errorf("unsupported operator %q", n.op)
	}
}

func (n *qContains) sqlExpr(ctx *schemaCtx) (string, error) {
	s, segs, err := resolvePath(ctx, n.path)
	if err != nil {
		return "", err
	}
	if _, _, hasWildcard, err := splitWildcard(segs); err != nil {
		return "", err
	} else if hasWildcard {
		return "", fmt.Errorf("CONTAINS is not supported on an array wildcard path; use path[*].field = value instead")
	}
	lhs := fmt.Sprintf("JSON_EXTRACT(metadata, %s)", quoteSQL(jsonPathExpr(s.Name, segs)))
	rhs := fmt.Sprintf("JSON_EXTRACT(%s, '$')", quoteSQL(mustJSON(n.value)))
	return fmt.Sprintf("JSON_CONTAINS(%s, %s)", lhs, rhs), nil
}

func (n *qIs) sqlExpr(ctx *schemaCtx) (string, error) {
	s, segs, err := resolvePath(ctx, n.path)
	if err != nil {
		return "", err
	}
	if _, _, hasWildcard, err := splitWildcard(segs); err != nil {
		return "", err
	} else if hasWildcard {
		return "", fmt.Errorf("IS NULL / IS PRESENT is not supported on an array wildcard path; compare a field inside the array, or use CONTAINS with an object")
	}
	lhs := fmt.Sprintf("JSON_EXTRACT(metadata, %s)", quoteSQL(jsonPathExpr(s.Name, segs)))
	if n.present {
		return lhs + " IS NOT NULL", nil
	}
	return lhs + " IS NULL", nil
}

// --- parser ---

type queryParser struct {
	src string
	pos int
}

func parseQuery(src string) (qNode, error) {
	p := &queryParser{src: src}
	p.skipSpace()
	if p.eof() {
		return nil, fmt.Errorf("empty query expression")
	}
	n, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if !p.eof() {
		return nil, p.errorf("unexpected text %q", p.src[p.pos:])
	}
	return n, nil
}

func (p *queryParser) eof() bool { return p.pos >= len(p.src) }

func (p *queryParser) skipSpace() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t' || p.src[p.pos] == '\n' || p.src[p.pos] == '\r') {
		p.pos++
	}
}

func (p *queryParser) errorf(format string, args ...any) error {
	return fmt.Errorf("query syntax error at column %d: %s", p.pos+1, fmt.Sprintf(format, args...))
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentChar(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9') || c == '-'
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (p *queryParser) peekKeyword(kw string) bool {
	if len(p.src)-p.pos < len(kw) {
		return false
	}
	if !strings.EqualFold(p.src[p.pos:p.pos+len(kw)], kw) {
		return false
	}
	next := p.pos + len(kw)
	if next < len(p.src) && isIdentChar(p.src[next]) {
		return false
	}
	return true
}

func (p *queryParser) acceptKeyword(kw string) bool {
	if p.peekKeyword(kw) {
		p.pos += len(kw)
		return true
	}
	return false
}

func (p *queryParser) parseOr() (qNode, error) {
	first, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	kids := []qNode{first}
	for {
		p.skipSpace()
		if !p.acceptKeyword("OR") {
			break
		}
		next, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		kids = append(kids, next)
	}
	if len(kids) == 1 {
		return kids[0], nil
	}
	return &qOr{kids: kids}, nil
}

func (p *queryParser) parseAnd() (qNode, error) {
	first, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	kids := []qNode{first}
	for {
		p.skipSpace()
		if !p.acceptKeyword("AND") {
			break
		}
		next, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		kids = append(kids, next)
	}
	if len(kids) == 1 {
		return kids[0], nil
	}
	return &qAnd{kids: kids}, nil
}

func (p *queryParser) parseUnary() (qNode, error) {
	p.skipSpace()
	if p.acceptKeyword("NOT") {
		kid, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &qNot{kid: kid}, nil
	}
	if !p.eof() && p.src[p.pos] == '(' {
		p.pos++
		kid, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		p.skipSpace()
		if p.eof() || p.src[p.pos] != ')' {
			return nil, p.errorf("expected ')'")
		}
		p.pos++
		return kid, nil
	}
	return p.parseComparison()
}

func (p *queryParser) parseComparison() (qNode, error) {
	path, err := p.parsePath()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.acceptKeyword("CONTAINS") {
		v, err := p.parseJSONValue()
		if err != nil {
			return nil, err
		}
		return &qContains{path: path, value: v}, nil
	}
	if p.acceptKeyword("IS") {
		neg := p.acceptKeyword("NOT")
		p.skipSpace()
		switch {
		case p.acceptKeyword("NULL"):
			return &qIs{path: path, present: neg}, nil
		case p.acceptKeyword("PRESENT"):
			return &qIs{path: path, present: !neg}, nil
		default:
			return nil, p.errorf("expected NULL or PRESENT after IS")
		}
	}
	p.skipSpace()
	op := ""
	for _, candidate := range []string{"!=", "<=", ">=", "=", "<", ">"} {
		if strings.HasPrefix(p.src[p.pos:], candidate) {
			op = candidate
			p.pos += len(candidate)
			break
		}
	}
	if op == "" {
		word := p.peekWord()
		if word != "" {
			return nil, p.errorf("unsupported operator %q; supported: = != < <= > >=, CONTAINS, IS NULL, IS NOT NULL, IS PRESENT, IS NOT PRESENT, AND, OR, NOT, parentheses", word)
		}
		return nil, p.errorf("expected an operator (= != < <= > >=), CONTAINS or IS")
	}
	v, err := p.parseJSONValue()
	if err != nil {
		return nil, err
	}
	return &qCmp{path: path, op: op, value: v}, nil
}

func (p *queryParser) peekWord() string {
	i := p.pos
	for i < len(p.src) && isIdentChar(p.src[i]) {
		i++
	}
	return p.src[p.pos:i]
}

func (p *queryParser) parsePath() (*queryPath, error) {
	start := p.pos
	name, err := p.parseName("property name")
	if err != nil {
		return nil, err
	}
	segs := []qSeg{{kind: segField, name: name}}
loop:
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case '.':
			p.pos++
			if p.pos < len(p.src) && isDigit(p.src[p.pos]) {
				n, err := p.parseDigits("array index")
				if err != nil {
					return nil, err
				}
				segs = append(segs, qSeg{kind: segIndex, index: n})
				continue
			}
			next, err := p.parseName("field name")
			if err != nil {
				return nil, err
			}
			segs = append(segs, qSeg{kind: segField, name: next})
		case '[':
			p.pos++
			p.skipSpace()
			if p.pos < len(p.src) && p.src[p.pos] == '*' {
				p.pos++
				segs = append(segs, qSeg{kind: segWildcard})
			} else {
				n, err := p.parseDigits("array index")
				if err != nil {
					return nil, err
				}
				segs = append(segs, qSeg{kind: segIndex, index: n})
			}
			p.skipSpace()
			if p.eof() || p.src[p.pos] != ']' {
				return nil, p.errorf("expected ']' in array path")
			}
			p.pos++
		default:
			break loop
		}
	}
	return &queryPath{raw: p.src[start:p.pos], segs: segs}, nil
}

func (p *queryParser) parseName(what string) (string, error) {
	if p.eof() || !isIdentStart(p.src[p.pos]) {
		return "", p.errorf("expected a %s", what)
	}
	start := p.pos
	for p.pos < len(p.src) && isIdentChar(p.src[p.pos]) {
		p.pos++
	}
	return p.src[start:p.pos], nil
}

func (p *queryParser) parseDigits(what string) (int, error) {
	start := p.pos
	for p.pos < len(p.src) && isDigit(p.src[p.pos]) {
		p.pos++
	}
	if start == p.pos {
		return 0, p.errorf("expected a %s", what)
	}
	n, err := strconv.Atoi(p.src[start:p.pos])
	if err != nil {
		return 0, p.errorf("invalid %s %q", what, p.src[start:p.pos])
	}
	return n, nil
}

func (p *queryParser) parseJSONValue() (any, error) {
	p.skipSpace()
	if p.eof() {
		return nil, p.errorf("expected a JSON value (number, string, true, false, null, array or object)")
	}
	dec := json.NewDecoder(strings.NewReader(p.src[p.pos:]))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, p.errorf("expected a JSON value (number, string, true, false, null, array or object): %v", err)
	}
	p.pos += int(dec.InputOffset())
	return v, nil
}

// buildQuerySQL turns an expression into one SELECT over beads' issues table.
func buildQuerySQL(b *backend, ctx *schemaCtx, expr string) (string, error) {
	node, err := parseQuery(expr)
	if err != nil {
		return "", err
	}
	where, err := node.sqlExpr(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("SELECT id AS id, CAST(metadata AS CHAR) AS metadata_json FROM %s WHERE %s ORDER BY id",
		b.qualified("issues"), where), nil
}
