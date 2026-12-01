package archtest

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func TestFailuresRecordCauseAndOwner(t *testing.T) {
	t.Run("final schema", failureSchemaFixtures)
	t.Run("query writes", failureWriteFixtures)
	t.Run("repository", func(t *testing.T) {
		root, _ := moduleRoot(t)
		for _, issue := range failureScan(os.DirFS(root)) {
			t.Error(issue)
		}
	})
}

// This is a source guard, not a full PostgreSQL parser. Grouping at lex time
// keeps commas and keywords in expressions from masquerading as SQL clauses.
type failureToken struct {
	kind byte // word (w), quoted identifier (i), string (s), group ('('), or punctuation
	text string
	line int
	body failureSQL
}

type failureSQL []failureToken

func (s failureSQL) starts(words ...string) bool {
	if len(s) < len(words) {
		return false
	}
	for i, word := range words {
		if s[i].kind != 'w' || s[i].text != word {
			return false
		}
	}
	return true
}

func (s failureSQL) at(i int, kind byte) bool { return i < len(s) && s[i].kind == kind }

func (s failureSQL) ident(i int) string {
	if s.at(i, 'w') || s.at(i, 'i') {
		return s[i].text
	}
	return ""
}

func (s failureSQL) keyword(words ...string) int {
	for i := range s {
		if s[i:].starts(words...) {
			return i
		}
	}
	return len(s)
}

func (s failureSQL) split(kind byte) []failureSQL {
	var parts []failureSQL
	start := 0
	for i, tok := range s {
		if tok.kind == kind {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

func (s failureSQL) skip(words ...string) failureSQL {
	if s.starts(words...) {
		return s[len(words):]
	}
	return s
}

// Names are comparable without confusing a quoted dot with a qualifier.
type failureTable struct{ schema, name string }

func (s failureSQL) table() (failureTable, failureSQL) {
	name := s.ident(0)
	if name == "" {
		return failureTable{}, s
	}
	if s.at(1, '.') && s.ident(2) != "" {
		return failureTable{name, s.ident(2)}, s[3:]
	}
	return failureTable{"public", name}, s[1:]
}

func (n failureTable) String() string { return n.schema + "." + n.name }

func failureWordStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 128
}

func failureWordPart(c byte) bool { return failureWordStart(c) || c >= '0' && c <= '9' }

type failureLexer struct {
	path, rest string
	line       int
}

func (l *failureLexer) take(n int) string {
	text := l.rest[:n]
	l.line += strings.Count(text, "\n")
	l.rest = l.rest[n:]
	return text
}

func (l *failureLexer) errorAt(line int, reason string) error {
	return fmt.Errorf("%s:%d: %s", l.path, line, reason)
}

func (l *failureLexer) blockComment(line int) error {
	l.take(2)
	for depth := 1; depth > 0; {
		i := strings.IndexAny(l.rest, "*/")
		if i < 0 {
			return l.errorAt(line, "unclosed SQL comment")
		}
		l.take(i)
		switch {
		case strings.HasPrefix(l.rest, "/*"):
			depth++
			l.take(2)
		case strings.HasPrefix(l.rest, "*/"):
			depth--
			l.take(2)
		default:
			l.take(1)
		}
	}
	return nil
}

func (l *failureLexer) quoted(quote byte, line int) (string, error) {
	l.take(1)
	var text strings.Builder
	for {
		i := strings.IndexByte(l.rest, quote)
		if i < 0 {
			return "", l.errorAt(line, "unclosed SQL quote")
		}
		text.WriteString(l.take(i))
		l.take(1)
		if len(l.rest) == 0 || l.rest[0] != quote {
			return text.String(), nil
		}
		text.WriteString(l.take(1))
	}
}

func failureDollarTag(s string) string {
	i := 1
	if i < len(s) && failureWordStart(s[i]) {
		for i < len(s) && failureWordPart(s[i]) {
			i++
		}
	}
	if i < len(s) && s[i] == '$' {
		return s[:i+1]
	}
	return ""
}

func (l *failureLexer) lex() (failureSQL, error) {
	stack := []failureSQL{nil}
	for len(l.rest) > 0 {
		c := l.rest[0]
		if strings.ContainsRune(" \t\r\n\v\f", rune(c)) {
			l.take(1)
			continue
		}
		if strings.HasPrefix(l.rest, "--") {
			end := strings.IndexAny(l.rest, "\r\n")
			if end < 0 {
				end = len(l.rest)
			}
			l.take(end)
			continue
		}
		idx := len(stack) - 1
		tok := failureToken{kind: c, line: l.line}
		switch {
		case strings.HasPrefix(l.rest, "/*"):
			if err := l.blockComment(tok.line); err != nil {
				return nil, err
			}
			continue
		case c == '(':
			l.take(1)
			stack[idx] = append(stack[idx], tok)
			stack = append(stack, nil)
			continue
		case c == ')':
			if idx == 0 {
				return nil, l.errorAt(tok.line, "unmatched SQL parenthesis")
			}
			l.take(1)
			parent := stack[idx-1]
			parent[len(parent)-1].body = stack[idx]
			stack = stack[:idx]
			continue
		case c == '\'' || c == '"':
			var err error
			tok.kind = 's'
			if c == '"' {
				tok.kind = 'i'
			}
			tok.text, err = l.quoted(c, tok.line)
			if err != nil {
				return nil, err
			}
		case c == '$' && failureDollarTag(l.rest) != "":
			tag := failureDollarTag(l.rest)
			l.take(len(tag))
			end := strings.Index(l.rest, tag)
			if end < 0 {
				return nil, l.errorAt(tok.line, "unclosed SQL dollar quote")
			}
			tok.kind, tok.text = 's', l.take(end)
			l.take(len(tag))
		case failureWordStart(c):
			i := 1
			for i < len(l.rest) && (failureWordPart(l.rest[i]) || l.rest[i] == '$') {
				i++
			}
			tok.kind, tok.text = 'w', strings.ToLower(l.take(i))
			// Do not mis-tokenize escape or Unicode literals as ordinary quotes.
			if (tok.text == "e" && strings.HasPrefix(l.rest, "'")) || (tok.text == "u" && (strings.HasPrefix(l.rest, "&'") || strings.HasPrefix(l.rest, `&"`))) {
				return nil, l.errorAt(tok.line, "unsupported SQL escape or Unicode quote")
			}
		default:
			l.take(1)
		}
		stack[idx] = append(stack[idx], tok)
	}
	if len(stack) != 1 {
		return nil, l.errorAt(l.line, "unclosed SQL parenthesis")
	}
	return stack[0], nil
}

func failureRead(tree fs.FS, path string) ([]failureSQL, error) {
	data, err := fs.ReadFile(tree, path)
	if err != nil {
		return nil, err
	}
	lexer := failureLexer{path: path, rest: string(data), line: 1}
	tokens, err := lexer.lex()
	if err != nil {
		return nil, err
	}
	return tokens.split(';'), nil
}

type failureColumn struct {
	path                              string
	line                              int
	kind                              string
	notNull, hasDefault, falseDefault bool
}

func (c failureColumn) healthyOmission() bool {
	return c.boolean() && c.falseDefault || !c.notNull && !c.hasDefault
}

func (c failureColumn) boolean() bool { return c.kind == "bool" || c.kind == "boolean" }

func (c failureColumn) tracked(name string) bool {
	switch c.kind {
	case "smallint", "integer", "bigint", "int", "int2", "int4", "int8", "smallserial", "serial", "bigserial", "serial2", "serial4", "serial8":
		return false
	}
	switch name {
	case "broken", "failed", "failure", "stopped", "errored":
		return true
	}
	for _, suffix := range []string{"_broken", "_failed", "_stopped", "_errored"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

type failureColumns map[string]failureColumn

type failureSchema map[failureTable]failureColumns

func failureIssue(path string, line int, format string, args ...any) string {
	return fmt.Sprintf("%s:%d: %s", path, line, fmt.Sprintf(format, args...))
}

func failureScan(tree fs.FS) []string {
	schema := failureSchema{}
	migrations, err := fs.ReadDir(tree, "db/migrations")
	if err != nil {
		return []string{err.Error()}
	}
	type migration struct {
		name    string
		version uint64
	}
	var ordered []migration
	for _, entry := range migrations {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		version, _, ok := strings.Cut(entry.Name(), "_")
		num, err := strconv.ParseUint(version, 10, 64)
		if err != nil || !ok {
			return []string{failureIssue("db/migrations/"+entry.Name(), 1, "unrecognized migration version")}
		}
		ordered = append(ordered, migration{entry.Name(), num})
	}
	slices.SortFunc(ordered, func(a, b migration) int { return cmp.Compare(a.version, b.version) })
	for i, m := range ordered {
		path := "db/migrations/" + m.name
		if i > 0 && ordered[i-1].version == m.version {
			return []string{failureIssue(path, 1, "duplicate migration version")}
		}
		statements, err := failureRead(tree, path)
		if err != nil {
			return []string{err.Error()}
		}
		for _, s := range statements {
			if len(s) > 0 && !schema.apply(path, s) {
				return []string{failureIssue(path, s[0].line, "unsupported migration statement or table DDL")}
			}
		}
	}
	var issues []string
	for table, cols := range schema {
		for flag, col := range cols {
			if !col.tracked(flag) {
				continue
			}
			for _, companion := range failureCompanions(flag) {
				if _, ok := cols[companion]; !ok {
					issues = append(issues, failureIssue(col.path, col.line, "%s.%s lacks %s", table, flag, companion))
				}
			}
		}
	}
	err = fs.WalkDir(tree, "db/queries", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".sql") {
			return nil
		}
		statements, err := failureRead(tree, path)
		if err != nil {
			return err
		}
		for _, s := range statements {
			issues = append(issues, schema.checkQuery(path, s)...)
		}
		return nil
	})
	if err != nil {
		issues = append(issues, err.Error())
	}
	slices.Sort(issues)
	return issues
}

func failureCompanions(flag string) [2]string { return [2]string{flag + "_cause", flag + "_owner"} }

func (schema failureSchema) apply(path string, s failureSQL) bool {
	switch {
	case s.starts("create", "table"):
		return schema.createTable(path, s[2:])
	case s.starts("alter", "table"):
		return schema.alterTable(path, s[2:])
	case s.starts("drop", "table"):
		for _, part := range s[2:].skip("if", "exists").split(',') {
			name, tail := part.table()
			if name.name == "" || len(tail.skip("cascade").skip("restrict")) != 0 {
				return false
			}
			delete(schema, name)
		}
		return true
	case s.starts("create", "function"), s.starts("create", "or", "replace", "function"),
		s.starts("create", "trigger"), s.starts("create", "index"), s.starts("create", "unique", "index"):
		// Function bodies are opaque tokens. Trigger events and index
		// expressions don't define tables or columns.
		return true
	case s.starts("insert"), s.starts("update"), s.starts("delete"), s.starts("with"):
		// Historical migration DML is outside the application-write rule.
		return true
	default:
		return false
	}
}

func (schema failureSchema) createTable(path string, s failureSQL) bool {
	conditional := s.starts("if", "not", "exists")
	name, body := s.skip("if", "not", "exists").table()
	if name.name == "" || len(body) != 1 || !body.at(0, '(') {
		return false
	}
	if schema[name] != nil {
		return conditional
	}
	cols := failureColumns{}
	var constraints []failureSQL
	for _, def := range body[0].body.split(',') {
		if failureConstraint(def) {
			constraints = append(constraints, def)
		} else if !cols.add(path, def) {
			return false
		}
	}
	for _, def := range constraints {
		if !cols.applyConstraint(def) {
			return false
		}
	}
	schema[name] = cols
	return true
}

func failureConstraint(s failureSQL) bool {
	return s.starts("constraint") || s.starts("primary", "key") || s.starts("foreign", "key") ||
		s.starts("check") || s.starts("unique") || s.starts("exclude")
}

func (cols failureColumns) applyConstraint(s failureSQL) bool {
	if s.starts("constraint") {
		if s.ident(1) == "" {
			return false
		}
		s = s[2:]
	}
	if !failureConstraint(s) || s.starts("constraint") {
		return false
	}
	if s.starts("primary", "key") {
		if !s.at(2, '(') {
			return false
		}
		for _, key := range s[2].body.split(',') {
			name := key.ident(0)
			col, ok := cols[name]
			if !ok || len(key) != 1 {
				return false
			}
			col.notNull = true
			cols[name] = col
		}
	}
	return true
}

// A type name can be quoted or pg_catalog-qualified. A typmod or an array
// suffix is not a scalar counter or boolean, even if its base type is one.
func failureType(s failureSQL) (string, failureSQL) {
	kind := s.ident(0)
	if kind == "" {
		return "", s
	}
	if s.starts("like") || s.starts("inherits") {
		return "", s
	}
	if s.at(1, '.') && s.ident(2) != "" {
		if kind == "pg_catalog" {
			kind = s.ident(2)
		} else {
			kind += "." + s.ident(2)
		}
		s = s[2:]
	}
	s = s[1:]
	for _, compound := range []struct{ first, next string }{
		{"character", "varying"}, {"char", "varying"}, {"bit", "varying"}, {"double", "precision"},
	} {
		if kind == compound.first && s.starts(compound.next) {
			kind += " " + compound.next
			s = s[1:]
			break
		}
	}
	if s.at(0, '(') {
		kind += "(…)"
		s = s[1:]
	}
	if kind == "time" || kind == "timestamp" || kind == "time(…)" || kind == "timestamp(…)" {
		if s.starts("with", "time", "zone") || s.starts("without", "time", "zone") {
			kind += " " + s[0].text + " time zone"
			s = s[3:]
		}
	}
	for s.at(0, '[') {
		i := 1
		for i < len(s) && !s.at(i, ']') {
			i++
		}
		if i == len(s) {
			return "", s
		}
		kind += "[]"
		s = s[i+1:]
	}
	if s.starts("array") {
		kind += "[]"
		s = s[1:]
	}
	return kind, s
}

func (cols failureColumns) add(path string, s failureSQL) bool {
	name := s.ident(0)
	if name == "" || s.starts("like") || len(s) < 2 {
		return false
	}
	kind, tail := failureType(s[1:])
	if kind == "" {
		return false
	}
	col := failureColumn{path: path, line: s[0].line, kind: kind}
	for i := range tail {
		suffix := tail[i:]
		switch {
		case suffix.starts("not", "null"), suffix.starts("primary", "key"):
			col.notNull = true
		case suffix.starts("generated"):
			// Generated expressions can set a flag without an explicit write.
			col.hasDefault = true
		case suffix.starts("default") && (i == 0 || !tail[i-1:].starts("set", "default")):
			col.hasDefault = true
			expr := suffix[1:]
			end := 0
			for end < len(expr) && !failureColumnClause(expr[end:]) {
				end++
			}
			col.falseDefault = failureLiteralFalse(expr[:end])
		}
	}
	cols[name] = col
	return true
}

func failureColumnClause(s failureSQL) bool {
	return failureConstraint(s) || s.starts("not", "null") || s.starts("references") || s.starts("generated")
}

func (schema failureSchema) alterTable(path string, s failureSQL) bool {
	conditional := s.starts("if", "exists")
	name, rest := s.skip("if", "exists").skip("only").table()
	cols := schema[name]
	if cols == nil {
		return name.name != "" && conditional
	}
	for _, part := range rest.split(',') {
		switch {
		case part.starts("add"):
			def := part[1:]
			if failureConstraint(def) {
				if !cols.applyConstraint(def) {
					return false
				}
				continue
			}
			def = def.skip("column")
			if def.starts("if", "not", "exists") {
				def = def[3:]
				if _, exists := cols[def.ident(0)]; exists {
					continue
				}
			}
			if !cols.add(path, def) {
				return false
			}
		case part.starts("drop", "constraint"):
			tail := part[2:].skip("if", "exists")
			if tail.ident(0) == "" || len(tail[1:].skip("cascade").skip("restrict")) != 0 {
				return false
			}
		case part.starts("drop"):
			tail := part[1:].skip("column").skip("if", "exists")
			if tail.ident(0) == "" || len(tail[1:].skip("cascade").skip("restrict")) != 0 {
				return false
			}
			delete(cols, tail.ident(0))
		case part.starts("rename", "to"):
			newName := part.ident(2)
			if newName == "" || len(part) != 3 {
				return false
			}
			delete(schema, name)
			schema[failureTable{name.schema, newName}] = cols
		case part.starts("rename"):
			tail := part[1:].skip("column")
			col, ok := cols[tail.ident(0)]
			if !ok || len(tail) != 3 || !tail[1:].starts("to") || tail.ident(2) == "" {
				return false
			}
			delete(cols, tail.ident(0))
			col.path, col.line = path, tail[2].line
			cols[tail.ident(2)] = col
		case part.starts("alter"):
			if !cols.alterColumn(path, part[1:].skip("column")) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (cols failureColumns) alterColumn(path string, s failureSQL) bool {
	name := s.ident(0)
	col, ok := cols[name]
	if !ok {
		return false
	}
	action := s[1:]
	switch {
	case len(action) == 3 && action.starts("set", "not", "null"):
		col.notNull = true
	case len(action) == 3 && action.starts("drop", "not", "null"):
		col.notNull = false
	case len(action) == 2 && action.starts("drop", "default"):
		col.hasDefault, col.falseDefault = false, false
	case len(action) > 2 && action.starts("set", "default"):
		col.hasDefault, col.falseDefault = true, failureLiteralFalse(action[2:])
	case action.starts("type"), action.starts("set", "data", "type"):
		kind, tail := failureType(action.skip("set", "data")[1:])
		if kind == "" || len(tail) != 0 && !tail.starts("using") {
			return false
		}
		if col.kind != kind {
			col.falseDefault = false // an old default converted to another type isn't proven healthy
		}
		col.kind, col.path, col.line = kind, path, s[0].line
	default:
		return false
	}
	cols[name] = col
	return true
}

func (schema failureSchema) checkQuery(path string, s failureSQL) []string {
	if len(s) == 0 {
		return nil
	}
	if s.starts("with") {
		return schema.checkCTEs(path, s)
	}
	var target failureSQL
	switch {
	case s.starts("select"), s.starts("values"), s.starts("table"), s.starts("delete", "from"):
		return nil
	case s.starts("update"):
		target = s[1:].skip("only")
	case s.starts("insert", "into"), s.starts("merge", "into"):
		target = s[2:].skip("only")
	case s.starts("copy"):
		if s.at(1, '(') { // COPY (query) can contain a data-modifying CTE.
			return schema.checkQuery(path, s[1].body)
		}
		target = s[1:]
	default:
		return []string{failureIssue(path, s[0].line, "unsupported application SQL statement")}
	}
	name, tail := target.table()
	cols, exists := schema[name]
	if !exists {
		return []string{failureIssue(path, s[0].line, "unresolved SQL write target %s", name)}
	}
	if !cols.hasFlags() {
		return nil
	}
	var alias string
	if tail.at(0, '*') {
		tail = tail[1:]
	}
	if tail.starts("as") && tail.ident(1) != "" {
		alias, tail = tail.ident(1), tail[2:]
	} else if tail.ident(0) != "" && !tail.starts("set") && !tail.starts("default") && !tail.starts("values") && !tail.starts("select") && !tail.starts("with") {
		alias, tail = tail.ident(0), tail[1:]
	}
	if alias != "" {
		name = failureTable{name.schema, alias}
	}
	switch {
	case s.starts("update") && tail.starts("set"):
		return cols.checkSet(path, name, tail, "UPDATE", nil)
	case s.starts("insert") && tail.at(0, '('):
		return cols.checkInsert(path, s[0].line, name, tail)
	default:
		return []string{failureIssue(path, s[0].line, "unsupported write form against a tracked table (%s)", s[0].text)}
	}
}

func (schema failureSchema) checkCTEs(path string, s failureSQL) []string {
	line := s[0].line
	tail := s[1:].skip("recursive")
	var issues []string
	for tail.ident(0) != "" {
		tail = tail[1:]
		if tail.at(0, '(') { // optional output column list
			tail = tail[1:]
		}
		if !tail.starts("as") {
			break
		}
		tail = tail[1:].skip("not", "materialized").skip("materialized")
		if !tail.at(0, '(') || len(tail[0].body) == 0 {
			break
		}
		issues = append(issues, schema.checkQuery(path, tail[0].body)...)
		tail = tail[1:]
		if len(tail) > 0 && !tail.at(0, ',') {
			return append(issues, schema.checkQuery(path, tail)...)
		}
		if len(tail) > 0 {
			tail = tail[1:]
		}
	}
	return append(issues, failureIssue(path, line, "unsupported WITH statement"))
}

func (cols failureColumns) hasFlags() bool {
	for name, col := range cols {
		if col.tracked(name) {
			return true
		}
	}
	return false
}

type failureAssignments map[string]failureSQL

func (cols failureColumns) checkSet(path string, table failureTable, s failureSQL, arm string, rows []failureAssignments) []string {
	line := s[0].line
	s = s[1:]
	end := len(s)
	for i := range s {
		if s[i:].starts("where") || s[i:].starts("returning") || s[i:].starts("from") && (i == 0 || !s[i-1:].starts("distinct", "from")) {
			end = i
			break
		}
	}
	values := failureAssignments{}
	for _, assignment := range s[:end].split(',') {
		name := assignment.ident(0)
		_, valid := cols[name]
		if !valid || !assignment.at(1, '=') || len(assignment) < 3 || values[name] != nil {
			return []string{failureIssue(path, line, "unsupported %s assignment (expected column = expression)", arm)}
		}
		values[name] = assignment[2:]
	}
	return cols.checkAssignments(path, line, table, arm, values, false, rows)
}

func (cols failureColumns) checkInsert(path string, line int, table failureTable, s failureSQL) []string {
	unsupported := func() []string {
		return []string{failureIssue(path, line, "unsupported INSERT against a tracked table (expected explicit columns and VALUES)")}
	}
	var names []string
	for _, field := range s[0].body.split(',') {
		name := field.ident(0)
		if _, ok := cols[name]; !ok || len(field) != 1 || slices.Contains(names, name) {
			return unsupported()
		}
		names = append(names, name)
	}
	if !s[1:].starts("values") {
		return unsupported()
	}
	s = s[2:]
	var issues []string
	var rows []failureAssignments
	for {
		if !s.at(0, '(') {
			return append(issues, unsupported()...)
		}
		parts := s[0].body.split(',')
		if len(parts) != len(names) || slices.ContainsFunc(parts, func(p failureSQL) bool { return len(p) == 0 }) {
			return append(issues, unsupported()...)
		}
		values := failureAssignments{}
		for i, name := range names {
			values[name] = parts[i]
		}
		rowLine := line
		if len(rows) > 0 {
			rowLine = s[0].line
		}
		issues = append(issues, cols.checkAssignments(path, rowLine, table, "INSERT", values, true, nil)...)
		rows = append(rows, values)
		s = s[1:]
		if !s.at(0, ',') {
			break
		}
		s = s[1:]
	}
	if s.starts("on", "conflict") {
		clause := s[2:]
		i := clause.keyword("do")
		switch {
		case clause[i:].starts("do", "update", "set"):
			return append(issues, cols.checkSet(path, table, clause[i+2:], "ON CONFLICT DO UPDATE", rows)...)
		case clause[i:].starts("do", "nothing"):
			s = clause[i+2:]
		default:
			return append(issues, unsupported()...)
		}
	}
	if len(s) != 0 && !s.starts("returning") {
		return append(issues, unsupported()...)
	}
	return issues
}

func (cols failureColumns) checkAssignments(path string, line int, table failureTable, arm string, values failureAssignments, insert bool, rows []failureAssignments) []string {
	var issues []string
	for flag, col := range cols {
		if !col.tracked(flag) {
			continue
		}
		expr, supplied := values[flag]
		if !supplied {
			if !insert || col.healthyOmission() {
				continue
			}
			issues = append(issues, failureIssue(path, line, "%s omits %s without a proven healthy default", arm, flag))
		} else if col.boolean() && failureLiteralFalse(expr) {
			continue
		}
		for _, companion := range failureCompanions(flag) {
			value := values[companion]
			if failureEmpty(value, table, companion) || slices.ContainsFunc(rows, func(row failureAssignments) bool {
				ref := failureUncast(value)
				return len(ref) == 3 && ref.ident(0) == "excluded" && ref.at(1, '.') && failureEmpty(row[ref.ident(2)], table, companion)
			}) {
				issues = append(issues, failureIssue(path, line, "%s may set %s without supplying %s", arm, flag, companion))
			}
		}
	}
	return issues
}

func failureLiteralFalse(s failureSQL) bool {
	s = failureUnwrap(s)
	return len(s) == 1 && s.starts("false")
}

// Strip grouping and casts only for inspecting obviously empty expressions.
// Do not strip casts for a healthy flag reset; they can change its meaning.
func failureUnwrap(s failureSQL) failureSQL {
	for len(s) == 1 && s.at(0, '(') {
		s = s[0].body
	}
	return s
}

func failureUncast(s failureSQL) failureSQL {
	for {
		s = failureUnwrap(s)
		if len(s) == 2 && s.starts("cast") && s.at(1, '(') {
			body := s[1].body
			s = body[:body.keyword("as")]
			continue
		}
		cast := false
		for i := 1; i+1 < len(s); i++ {
			if s.at(i, ':') && s.at(i+1, ':') {
				if kind, tail := failureType(s[i+2:]); kind == "" || len(tail) != 0 {
					continue
				}
				s = s[:i]
				cast = true
				break
			}
		}
		if !cast {
			break
		}
	}
	return s
}

func failureEmpty(s failureSQL, table failureTable, col string) bool {
	s = failureUncast(s)
	return len(s) == 0 || len(s) == 1 && (s.starts("null") || s.starts("default") || s.at(0, 's') && strings.TrimSpace(s[0].text) == "" || s.ident(0) == col) ||
		len(s) == 3 && s.ident(0) == table.name && s.at(1, '.') && s.ident(2) == col ||
		len(s) == 5 && s.ident(0) == table.schema && s.at(1, '.') && s.ident(2) == table.name && s.at(3, '.') && s.ident(4) == col
}

func failureFixture(t *testing.T, migrations map[string]string, query string, want ...string) {
	t.Helper()
	tree := fstest.MapFS{"db/queries/jobs.sql": {Data: []byte(query)}}
	for name, sql := range migrations {
		tree["db/migrations/"+name] = &fstest.MapFile{Data: []byte(sql)}
	}
	got := failureScan(tree)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("diagnostics = %q; want %q", got, want)
	}
}

const failureJobs = `CREATE TABLE jobs (
    id int PRIMARY KEY,
    broken boolean NOT NULL DEFAULT false,
    broken_cause text,
    broken_owner text
);`

func failureSchemaFixtures(t *testing.T) {
	const base = "db/migrations/2_jobs.up.sql:3: public.jobs.broken lacks "
	const later = "db/migrations/10_changes.up.sql:"
	const omitted = "db/queries/jobs.sql:1: INSERT omits broken without a proven healthy default"
	const insert = "INSERT INTO jobs (id) VALUES (1);"
	for _, tc := range []struct {
		name, before, after, query string
		want                       []string
	}{
		{"missing cause", strings.ReplaceAll(failureJobs, "    broken_cause text,\n", ""), "", "", []string{base + "broken_cause"}},
		{"missing owner", strings.ReplaceAll(failureJobs, ",\n    broken_owner text", ""), "", "", []string{base + "broken_owner"}},
		{"companion dropped later", failureJobs, "ALTER TABLE jobs DROP COLUMN broken_owner;", "", []string{base + "broken_owner"}},
		{"companion added later", strings.ReplaceAll(failureJobs, ",\n    broken_owner text", ""), "ALTER TABLE jobs ADD COLUMN broken_owner text;", insert, nil},
		{"companion renamed", failureJobs, "ALTER TABLE jobs RENAME COLUMN broken_owner TO legacy_owner;", "", []string{base + "broken_owner"}},
		{"flag renamed", "CREATE TABLE jobs (flag bool);", "ALTER TABLE jobs RENAME flag TO broken;", "", []string{later + "1: public.jobs.broken lacks broken_cause", later + "1: public.jobs.broken lacks broken_owner"}},
		{"table renamed", failureJobs, "ALTER TABLE jobs RENAME TO tasks;", "UPDATE tasks SET broken = true, broken_cause = 'offline', broken_owner = 'operator';", nil},
		{"retype into flag", "CREATE TABLE jobs (send_failed integer);", "ALTER TABLE jobs ALTER COLUMN send_failed SET DATA TYPE boolean USING send_failed > 0;", "", []string{later + "1: public.jobs.send_failed lacks send_failed_cause", later + "1: public.jobs.send_failed lacks send_failed_owner"}},
		{"retype out of flag", "CREATE TABLE jobs (send_failed boolean);", "ALTER TABLE jobs ALTER send_failed TYPE pg_catalog.int4 USING send_failed::int;", "", nil},
		{"integer counters", "CREATE TABLE jobs (failed smallint, broken int, errored int8, stopped bigint, failure serial2);", "", "UPDATE jobs SET failed = failed + 1;", nil},
		{"successive drops", "CREATE TABLE a (broken bool); CREATE TABLE b (failed bool);", "DROP TABLE IF EXISTS b;\nDROP TABLE IF EXISTS a;", "", nil},
		{"combined drops", "CREATE TABLE a (broken bool); CREATE TABLE b (failed bool);", "DROP TABLE IF EXISTS a, b;", "", nil},
		{"quoted names", `CREATE TABLE public."Job.Queue" ("push_failed" bool, "push_failed_cause" text);`, "", "", []string{"db/migrations/2_jobs.up.sql:1: public.Job.Queue.push_failed lacks push_failed_owner"}},
		{"function statements stay opaque", failureJobs, `CREATE FUNCTION trigger_fn() RETURNS trigger AS $body$
BEGIN; ALTER TABLE jobs DROP COLUMN broken_cause; END;
$body$ LANGUAGE plpgsql;
ALTER TABLE jobs DROP COLUMN broken_owner;`, "", []string{base + "broken_owner"}},
		{"trigger events stay opaque", failureJobs, `CREATE TRIGGER jobs_check BEFORE INSERT OR UPDATE OF broken, broken_owner ON jobs FOR EACH ROW
WHEN (NOT NEW.broken) EXECUTE FUNCTION trigger_fn();
ALTER TABLE jobs DROP COLUMN broken_cause;`, "", []string{base + "broken_cause"}},
		{"mixed constraint operations", failureJobs + "\nALTER TABLE jobs ADD CONSTRAINT old CHECK (broken IS NOT NULL);", `ALTER TABLE jobs DROP CONSTRAINT old, ADD CONSTRAINT new_check CHECK (broken_owner IN ('a,b', 'c')),
DROP COLUMN broken_owner;`, "", []string{base + "broken_owner"}},
		{"not null set", strings.ReplaceAll(failureJobs, " NOT NULL DEFAULT false", ""), "ALTER TABLE jobs ALTER COLUMN broken SET NOT NULL;", insert, []string{omitted, "db/queries/jobs.sql:1: INSERT may set broken without supplying broken_cause", "db/queries/jobs.sql:1: INSERT may set broken without supplying broken_owner"}},
		{"not null dropped", failureJobs, "ALTER TABLE jobs ALTER COLUMN broken DROP DEFAULT, ALTER COLUMN broken DROP NOT NULL;", insert, nil},
		{"healthy default dropped", failureJobs, "ALTER TABLE jobs ALTER COLUMN broken DROP DEFAULT;", insert, []string{omitted, "db/queries/jobs.sql:1: INSERT may set broken without supplying broken_cause", "db/queries/jobs.sql:1: INSERT may set broken without supplying broken_owner"}},
		{"unknown DDL", failureJobs, "ALTER TABLE jobs INHERIT other;", "", []string{later + "1: unsupported migration statement or table DDL"}},
		{"unknown CREATE TABLE shape", "CREATE TABLE jobs AS SELECT true AS broken;", "", "", []string{"db/migrations/2_jobs.up.sql:1: unsupported migration statement or table DDL"}},
		{"broken tokenization", failureJobs, "-- comment\nALTER TABLE jobs ADD COLUMN \"missing", "", []string{later + "2: unclosed SQL quote"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failureFixture(t, map[string]string{"2_jobs.up.sql": tc.before, "10_changes.up.sql": tc.after,
				"11_ignored.down.sql": "ALTER TABLE jobs DROP COLUMN broken_cause;"}, tc.query, tc.want...)
		})
	}
	t.Run("missing source directory", func(t *testing.T) {
		if got := failureScan(fstest.MapFS{}); len(got) != 1 || !strings.Contains(got[0], "db/migrations") {
			t.Errorf("expected migration read diagnostic, got %q", got)
		}
	})
}

func failureWriteFixtures(t *testing.T) {
	migration := map[string]string{"1_jobs.up.sql": failureJobs}
	const p = "db/queries/jobs.sql:"
	const update = p + "2: UPDATE may set broken without supplying "
	const insert = p + "2: INSERT may set broken without supplying "
	const conflict = p + "3: ON CONFLICT DO UPDATE may set broken without supplying "
	for _, tc := range []struct {
		name, query string
		want        []string
	}{
		{"update needs cause", "UPDATE jobs\nSET broken = true, broken_owner = 'operator';", []string{update + "broken_cause"}},
		{"update needs owner", "UPDATE jobs\nSET broken = $1, broken_cause = 'timeout';", []string{update + "broken_owner"}},
		{"insert needs cause", "-- name: Store :exec\nINSERT INTO jobs (id, broken, broken_owner) VALUES (1, true, 'operator');", []string{insert + "broken_cause"}},
		{"insert needs owner", "-- name: Store :exec\nINSERT INTO jobs (id, broken, broken_cause) VALUES (1, true, 'timeout');", []string{insert + "broken_owner"}},
		{"conflict needs cause", "INSERT INTO jobs (id, broken, broken_cause, broken_owner)\nVALUES (1, true, 'timeout', 'operator')\nON CONFLICT (id) DO UPDATE SET broken = true, broken_owner = 'operator';", []string{conflict + "broken_cause"}},
		{"conflict needs owner", "INSERT INTO jobs (id)\nVALUES (1)\nON CONFLICT (id) DO UPDATE SET broken = true, broken_cause = 'timeout';", []string{conflict + "broken_owner"}},
		{"empty values", "UPDATE jobs\nSET broken = true, broken_cause = ((NULL))::character varying, broken_owner = '  ';", []string{update + "broken_cause", update + "broken_owner"}},
		{"defaults and self-assignment", `UPDATE public."jobs" AS j
SET broken = true, broken_cause = DEFAULT, broken_owner = CAST(j."broken_owner" AS text);`, []string{update + "broken_cause", update + "broken_owner"}},
		{"comment where returning and string bait", `UPDATE jobs
SET broken = true /* broken_owner = 'operator' */, broken_cause = 'broken_owner = ''operator'''
WHERE broken_owner = 'operator' RETURNING broken_owner;`, []string{update + "broken_owner"}},
		{"multirow insert checks every row", `INSERT INTO jobs (id, broken, broken_cause, broken_owner) VALUES
(1, true, 'timeout', 'operator'),
(2, true, 'crash', $$ $$);`, []string{p + "3: INSERT may set broken without supplying broken_owner"}},
		{"conflict cannot reuse excluded null", `INSERT INTO jobs (id, broken, broken_cause, broken_owner)
VALUES (1, false, NULL, NULL)
ON CONFLICT (id) DO UPDATE SET broken = true, broken_cause = 'timeout', broken_owner = excluded.broken_owner;`, []string{conflict + "broken_owner"}},
		{"cte and alias", `WITH move AS MATERIALIZED (UPDATE "jobs" j
SET "broken" = true, "broken_cause" = 'timeout' RETURNING j.id) SELECT * FROM move;`, []string{update + "broken_owner"}},
		{"main write following cte", "WITH ids AS (SELECT 1) UPDATE ONLY jobs j\nSET broken = true, broken_owner = 'operator';", []string{update + "broken_cause"}},
		{"merge", "MERGE INTO jobs j USING src ON j.id = src.id WHEN MATCHED THEN UPDATE SET broken = true;", []string{p + "1: unsupported write form against a tracked table (merge)"}},
		{"copy", "COPY public.jobs (id, broken) FROM STDIN;", []string{p + "1: unsupported write form against a tracked table (copy)"}},
		{"implicit insert", "INSERT INTO jobs VALUES (1, true, NULL, NULL);", []string{p + "1: unsupported write form against a tracked table (insert)"}},
		{"insert select", "INSERT INTO jobs (id, broken) SELECT id, true FROM src;", []string{p + "1: unsupported INSERT against a tracked table (expected explicit columns and VALUES)"}},
		{"tuple assignment", "UPDATE jobs\nSET (broken, broken_cause) = (true, 'timeout');", []string{p + "2: unsupported UPDATE assignment (expected column = expression)"}},
		{"correct update", "UPDATE jobs SET broken = $1, broken_cause = coalesce(sqlc.arg(cause), 'timeout'), broken_owner = 'operator';", nil},
		{"correct upsert", `INSERT INTO jobs AS j (id, broken, broken_owner, broken_cause) VALUES (1, true, 'operator', 'timeout')
ON CONFLICT (id) DO UPDATE SET broken_cause = excluded.broken_cause, broken_owner = EXCLUDED.broken_owner, broken = true;`, nil},
		{"healthy default and reset", `/* UPDATE jobs /* nested comment */ SET broken=true; */
INSERT INTO jobs (id) VALUES (1) ON CONFLICT (id) DO NOTHING;
UPDATE jobs SET broken = (false), broken_owner = NULL, broken_cause = NULL;
UPDATE jobs SET id = 2 WHERE id = 1;
SELECT 'UPDATE jobs SET broken = true;';`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { failureFixture(t, migration, tc.query, tc.want...) })
	}
	t.Run("uncertain default", func(t *testing.T) {
		failureFixture(t, map[string]string{"1_jobs.up.sql": strings.ReplaceAll(failureJobs, "DEFAULT false", "DEFAULT false OR true")},
			"\nINSERT INTO jobs (id, broken_cause, broken_owner) VALUES (1, 'timeout', 'operator');", p+"2: INSERT omits broken without a proven healthy default")
	})
}
