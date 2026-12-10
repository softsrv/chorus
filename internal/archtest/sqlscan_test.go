package archtest

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
)

// This is a source guard, not a full PostgreSQL parser. Grouping at lex time
// keeps commas and keywords in expressions from masquerading as SQL clauses.
type sqlToken struct {
	kind          byte // word (w), quoted identifier (i), string (s), group ('('), or punctuation
	text          string
	line, endLine int
	body          sqlTokens
}

type sqlTokens []sqlToken

func (s sqlTokens) starts(words ...string) bool {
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

func (s sqlTokens) at(i int, kind byte) bool { return i < len(s) && s[i].kind == kind }

func (s sqlTokens) ident(i int) string {
	if s.at(i, 'w') || s.at(i, 'i') {
		return s[i].text
	}
	return ""
}

func (s sqlTokens) keyword(words ...string) int {
	for i := range s {
		if s[i:].starts(words...) {
			return i
		}
	}
	return len(s)
}

func (s sqlTokens) split(kind byte) []sqlTokens {
	var parts []sqlTokens
	start := 0
	for i, tok := range s {
		if tok.kind == kind {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

func (s sqlTokens) skip(words ...string) sqlTokens {
	if s.starts(words...) {
		return s[len(words):]
	}
	return s
}

// Names are comparable without confusing a quoted dot with a qualifier.
type sqlTable struct{ schema, name string }

func (s sqlTokens) table() (sqlTable, sqlTokens) {
	name := s.ident(0)
	if name == "" {
		return sqlTable{}, s
	}
	if s.at(1, '.') && s.ident(2) != "" {
		return sqlTable{name, s.ident(2)}, s[3:]
	}
	return sqlTable{"public", name}, s[1:]
}

func (n sqlTable) String() string { return n.schema + "." + n.name }

func sqlWordStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 128
}

func sqlWordPart(c byte) bool { return sqlWordStart(c) || c >= '0' && c <= '9' }

type sqlLexer struct {
	path, rest string
	line       int
}

func (l *sqlLexer) take(n int) string {
	text := l.rest[:n]
	l.line += strings.Count(text, "\n")
	l.rest = l.rest[n:]
	return text
}

func (l *sqlLexer) errorAt(line int, reason string) error {
	return fmt.Errorf("%s:%d: %s", l.path, line, reason)
}

func (l *sqlLexer) blockComment(line int) error {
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

func (l *sqlLexer) quoted(quote byte, line int) (string, error) {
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

func sqlDollarTag(s string) string {
	i := 1
	if i < len(s) && sqlWordStart(s[i]) {
		for i < len(s) && sqlWordPart(s[i]) {
			i++
		}
	}
	if i < len(s) && s[i] == '$' {
		return s[:i+1]
	}
	return ""
}

func (l *sqlLexer) lex() (sqlTokens, error) {
	stack := []sqlTokens{nil}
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
		tok := sqlToken{kind: c, line: l.line}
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
			parent[len(parent)-1].endLine = l.line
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
		case c == '$' && sqlDollarTag(l.rest) != "":
			tag := sqlDollarTag(l.rest)
			l.take(len(tag))
			end := strings.Index(l.rest, tag)
			if end < 0 {
				return nil, l.errorAt(tok.line, "unclosed SQL dollar quote")
			}
			tok.kind, tok.text = 's', l.take(end)
			l.take(len(tag))
		case sqlWordStart(c):
			i := 1
			for i < len(l.rest) && (sqlWordPart(l.rest[i]) || l.rest[i] == '$') {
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
		tok.endLine = l.line
		stack[idx] = append(stack[idx], tok)
	}
	if len(stack) != 1 {
		return nil, l.errorAt(l.line, "unclosed SQL parenthesis")
	}
	return stack[0], nil
}

func sqlRead(tree fs.FS, path string) ([]sqlTokens, error) {
	data, err := fs.ReadFile(tree, path)
	if err != nil {
		return nil, err
	}
	lexer := sqlLexer{path: path, rest: string(data), line: 1}
	tokens, err := lexer.lex()
	if err != nil {
		return nil, err
	}
	return tokens.split(';'), nil
}

type sqlColumn struct {
	path                              string
	line                              int
	kind                              string
	notNull, hasDefault, falseDefault bool
	generatedDefault                  bool // serial, GENERATED, or a direct nextval call
}

type sqlColumns map[string]sqlColumn

type sqlSchema map[sqlTable]sqlColumns

func sqlIssue(path string, line int, format string, args ...any) string {
	return fmt.Sprintf("%s:%d: %s", path, line, fmt.Sprintf(format, args...))
}

// sqlForwardSchema visits each forward statement with the schema as it stood
// immediately before that statement, then returns the final inventory.
func sqlForwardSchema(tree fs.FS, before func(string, sqlTokens, sqlSchema)) (sqlSchema, error) {
	schema := sqlSchema{}
	count := 0
	err := sqlMigrations(tree, func(path string, s sqlTokens) error {
		count++
		if before != nil {
			before(path, s, schema)
		}
		if !schema.apply(path, s) {
			return fmt.Errorf("%s", sqlIssue(path, s[0].line, "unsupported migration statement or table DDL"))
		}
		return nil
	})
	if err == nil && before != nil && count == 0 {
		err = fmt.Errorf("db/migrations: no forward SQL statements")
	}
	return schema, err
}

func sqlMigrations(tree fs.FS, visit func(string, sqlTokens) error) error {
	migrations, err := fs.ReadDir(tree, "db/migrations")
	if err != nil {
		return err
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
			return fmt.Errorf("%s", sqlIssue("db/migrations/"+entry.Name(), 1, "unrecognized migration version"))
		}
		ordered = append(ordered, migration{entry.Name(), num})
	}
	slices.SortFunc(ordered, func(a, b migration) int { return cmp.Compare(a.version, b.version) })
	for i, m := range ordered {
		path := "db/migrations/" + m.name
		if i > 0 && ordered[i-1].version == m.version {
			return fmt.Errorf("%s", sqlIssue(path, 1, "duplicate migration version"))
		}
		statements, err := sqlRead(tree, path)
		if err != nil {
			return err
		}
		for _, s := range statements {
			if len(s) > 0 {
				if err := visit(path, s); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func sqlQueries(tree fs.FS, visit func(string, sqlTokens)) error {
	return fs.WalkDir(tree, "db/queries", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".sql") {
			return nil
		}
		statements, err := sqlRead(tree, path)
		if err != nil {
			return err
		}
		for _, s := range statements {
			visit(path, s)
		}
		return nil
	})
}

func (schema sqlSchema) apply(path string, s sqlTokens) bool {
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
		// DML does not change the schema inventory.
		return true
	default:
		return false
	}
}

func (schema sqlSchema) createTable(path string, s sqlTokens) bool {
	conditional := s.starts("if", "not", "exists")
	name, body := s.skip("if", "not", "exists").table()
	if name.name == "" || len(body) != 1 || !body.at(0, '(') {
		return false
	}
	if schema[name] != nil {
		return conditional
	}
	cols := sqlColumns{}
	var constraints []sqlTokens
	for _, def := range body[0].body.split(',') {
		if sqlConstraint(def) {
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

func sqlConstraint(s sqlTokens) bool {
	return s.starts("constraint") || s.starts("primary", "key") || s.starts("foreign", "key") ||
		s.starts("check") || s.starts("unique") || s.starts("exclude")
}

func (cols sqlColumns) applyConstraint(s sqlTokens) bool {
	if s.starts("constraint") {
		if s.ident(1) == "" {
			return false
		}
		s = s[2:]
	}
	if !sqlConstraint(s) || s.starts("constraint") {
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
func sqlType(s sqlTokens) (string, sqlTokens) {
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

func (cols sqlColumns) add(path string, s sqlTokens) bool {
	name := s.ident(0)
	if name == "" || s.starts("like") || len(s) < 2 {
		return false
	}
	kind, tail := sqlType(s[1:])
	if kind == "" {
		return false
	}
	col := sqlColumn{path: path, line: s[0].line, kind: kind}
	// PostgreSQL's unqualified serial pseudo-types imply NOT NULL and a sequence default.
	if !s.at(2, '.') {
		switch kind {
		case "smallserial", "serial2":
			col.kind = "smallint"
		case "serial", "serial4":
			col.kind = "integer"
		case "bigserial", "serial8":
			col.kind = "bigint"
		}
		if col.kind != kind {
			col.notNull, col.hasDefault, col.generatedDefault = true, true, true
		}
	}
	for i := range tail {
		suffix := tail[i:]
		switch {
		case suffix.starts("not", "null"), suffix.starts("primary", "key"):
			col.notNull = true
		case suffix.starts("generated", "always", "as", "identity"), suffix.starts("generated", "by", "default", "as", "identity"):
			col.notNull, col.hasDefault, col.generatedDefault = true, true, true
		case suffix.starts("generated", "always", "as") && suffix.at(3, '('):
			col.hasDefault, col.generatedDefault = true, true
		case suffix.starts("default") && (i == 0 || !tail[i-1:].starts("set") && !tail[i-1:].starts("by")):
			expr := suffix[1:]
			end := 0
			for end < len(expr) && !sqlColumnClause(expr[end:]) {
				end++
			}
			col.setDefault(expr[:end])
		}
	}
	cols[name] = col
	return true
}

func sqlColumnClause(s sqlTokens) bool {
	return sqlConstraint(s) || s.starts("not", "null") || s.starts("references") || s.starts("generated") ||
		s.starts("collate") || s.starts("compression")
}

func sqlLiteralNull(s sqlTokens) bool {
	s = sqlUncast(s)
	return len(s) == 1 && s.starts("null")
}

func (col *sqlColumn) setDefault(s sqlTokens) {
	col.hasDefault = len(s) != 0 && !sqlLiteralNull(s)
	col.falseDefault = failureLiteralFalse(s)
	// Recognize a direct nextval call on a named sequence, not an arbitrary
	// expression that happens to use nextval (e.g. nextval(...) * 0).
	call := sqlUnwrap(s)
	if call.starts("pg_catalog") && call.at(1, '.') {
		call = call[2:]
	}
	col.generatedDefault = false
	if len(call) == 2 && call.starts("nextval") && call.at(1, '(') {
		arg := sqlUncast(call[1].body)
		col.generatedDefault = len(arg) == 1 && arg.at(0, 's')
	}
}

func (schema sqlSchema) alterTable(path string, s sqlTokens) bool {
	return schema.walkAlterTable(path, s, nil)
}

// walkAlterTable optionally visits each action before applying it. The visitor
// sees earlier actions in this statement, not just the pre-statement inventory.
func (schema sqlSchema) walkAlterTable(path string, s sqlTokens, before func(sqlTokens, sqlColumns)) bool {
	conditional := s.starts("if", "exists")
	name, rest := s.skip("if", "exists").skip("only").table()
	cols := schema[name]
	if cols == nil {
		return name.name != "" && conditional
	}
	for _, part := range rest.split(',') {
		if before != nil {
			before(part, cols)
		}
		switch {
		case part.starts("add"):
			def := part[1:]
			if sqlConstraint(def) {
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
			schema[sqlTable{name.schema, newName}] = cols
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

func (cols sqlColumns) alterColumn(path string, s sqlTokens) bool {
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
		col.setDefault(nil)
	case len(action) > 2 && action.starts("set", "default"):
		col.setDefault(action[2:])
	case action.starts("type"), action.starts("set", "data", "type"):
		kind, tail := sqlType(action.skip("set", "data")[1:])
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

func sqlCTEs(path string, s sqlTokens, visit func(sqlTokens) []string) []string {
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
		issues = append(issues, visit(tail[0].body)...)
		tail = tail[1:]
		if len(tail) > 0 && !tail.at(0, ',') {
			return append(issues, visit(tail)...)
		}
		if len(tail) > 0 {
			tail = tail[1:]
		}
	}
	return append(issues, sqlIssue(path, line, "unsupported WITH statement"))
}

type sqlAssignments map[string]sqlTokens

func (cols sqlColumns) sqlSet(s sqlTokens) (sqlAssignments, bool) {
	s = s[1:]
	end := len(s)
	for i := range s {
		if s[i:].starts("where") || s[i:].starts("returning") || s[i:].starts("from") && (i == 0 || !s[i-1:].starts("distinct", "from")) {
			end = i
			break
		}
	}
	values := sqlAssignments{}
	for _, assignment := range s[:end].split(',') {
		name := assignment.ident(0)
		_, valid := cols[name]
		if !valid || !assignment.at(1, '=') || len(assignment) < 3 || values[name] != nil {
			return nil, false
		}
		values[name] = assignment[2:]
	}
	return values, true
}

func failureLiteralFalse(s sqlTokens) bool {
	s = sqlUnwrap(s)
	return len(s) == 1 && s.starts("false")
}

// Strip grouping and casts only for inspecting obviously empty expressions.
// Do not strip casts for a healthy flag reset; they can change its meaning.
func sqlUnwrap(s sqlTokens) sqlTokens {
	for len(s) == 1 && s.at(0, '(') {
		s = s[0].body
	}
	return s
}

func sqlUncast(s sqlTokens) sqlTokens {
	for {
		s = sqlUnwrap(s)
		if len(s) == 2 && s.starts("cast") && s.at(1, '(') {
			body := s[1].body
			s = body[:body.keyword("as")]
			continue
		}
		cast := false
		for i := 1; i+1 < len(s); i++ {
			if s.at(i, ':') && s.at(i+1, ':') {
				if kind, tail := sqlType(s[i+2:]); kind == "" || len(tail) != 0 {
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

func sqlEmpty(s sqlTokens, table sqlTable, col string) bool {
	s = sqlUncast(s)
	return len(s) == 0 || len(s) == 1 && (s.starts("null") || s.starts("default") || s.at(0, 's') && strings.TrimSpace(s[0].text) == "" || s.ident(0) == col) ||
		len(s) == 3 && s.ident(0) == table.name && s.at(1, '.') && s.ident(2) == col ||
		len(s) == 5 && s.ident(0) == table.schema && s.at(1, '.') && s.ident(2) == table.name && s.at(3, '.') && s.ident(4) == col
}

func (tail sqlTokens) writeAlias() (string, sqlTokens) {
	var alias string
	if tail.at(0, '*') {
		tail = tail[1:]
	}
	if tail.starts("as") && tail.ident(1) != "" {
		alias, tail = tail.ident(1), tail[2:]
	} else if tail.ident(0) != "" && !tail.starts("set") && !tail.starts("default") && !tail.starts("values") && !tail.starts("select") && !tail.starts("with") {
		alias, tail = tail.ident(0), tail[1:]
	}
	return alias, tail
}

// writeTarget returns the base table separately from the alias and write clauses.
func (s sqlTokens) writeTarget() (sqlTable, sqlTokens, bool) {
	var target sqlTokens
	switch {
	case s.starts("update"):
		target = s[1:].skip("only")
	case s.starts("insert", "into"), s.starts("merge", "into"):
		target = s[2:].skip("only")
	case s.starts("copy"):
		target = s[1:]
	default:
		return sqlTable{}, nil, false
	}
	name, tail := target.table()
	return name, tail, true
}

// conflictSet takes the tokens following ON CONFLICT, ignoring the arbiter
// columns and predicate. Only DO UPDATE SET introduces a local assignment list.
func (s sqlTokens) conflictSet() sqlTokens {
	i := s.keyword("do")
	if s[i:].starts("do", "update", "set") {
		return s[i+2:]
	}
	return nil
}

// fingerprint ignores trivia and unquoted keyword/identifier case, but keeps
// token boundaries, quoted identifiers, literal contents and group structure.
func (s sqlTokens) fingerprint() string {
	var b strings.Builder
	s.encode(&b)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(b.String())))
}

func (s sqlTokens) encode(b *strings.Builder) {
	for _, token := range s {
		b.WriteByte(token.kind)
		b.WriteString(strconv.Quote(token.text))
		if token.kind == '(' {
			token.body.encode(b)
			b.WriteByte(')')
		}
	}
}

// sqlUpdate represents one write arm. Token sequences are local to the arm;
// unrelated CTEs and the initial INSERT cannot supply its assignments.
type sqlUpdate struct {
	table       sqlTable
	alias       string
	arm         string
	tokens, set sqlTokens
}

func (u sqlUpdate) span() (int, int) {
	return u.tokens[0].line, u.tokens[len(u.tokens)-1].endLine
}

func (u sqlUpdate) reference() sqlTable {
	if u.alias != "" {
		return sqlTable{u.table.schema, u.alias}
	}
	return u.table
}

// sqlUpdates recognizes direct and conflict UPDATEs and surfaces unsupported
// MERGE forms for the consumer to check against the target inventory.
func sqlUpdates(path string, s sqlTokens, visit func(sqlUpdate) []string) []string {
	switch {
	case len(s) == 0:
		return nil
	case s.starts("with"):
		return sqlCTEs(path, s, func(part sqlTokens) []string { return sqlUpdates(path, part, visit) })
	case s.starts("copy") && s.at(1, '('):
		return sqlUpdates(path, s[1].body, visit)
	}
	name, tail, ok := s.writeTarget()
	if !ok {
		return nil
	}
	alias, tail := tail.writeAlias()
	switch {
	case s.starts("update"):
		return visit(sqlUpdate{name, alias, "UPDATE", s, tail})
	case s.starts("merge"):
		return visit(sqlUpdate{name, alias, "MERGE", s, nil})
	case s.starts("insert"):
		if i := tail.keyword("on", "conflict"); i < len(tail) {
			clause := tail[i+2:]
			if set := clause.conflictSet(); len(set) != 0 {
				return visit(sqlUpdate{name, alias, "ON CONFLICT DO UPDATE", clause[clause.keyword("do"):], set})
			}
		}
	}
	return nil
}
