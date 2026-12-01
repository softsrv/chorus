package archtest

import (
	"io/fs"
	"os"
	"slices"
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

func (c sqlColumn) healthyOmission() bool {
	return c.boolean() && c.falseDefault || !c.notNull && !c.hasDefault
}

func (c sqlColumn) boolean() bool { return c.kind == "bool" || c.kind == "boolean" }

func (c sqlColumn) tracked(name string) bool {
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

func failureScan(tree fs.FS) []string {
	schema, err := sqlForwardSchema(tree, nil)
	if err != nil {
		return []string{err.Error()}
	}
	var issues []string
	for table, cols := range schema {
		for flag, col := range cols {
			if !col.tracked(flag) {
				continue
			}
			for _, companion := range failureCompanions(flag) {
				if _, ok := cols[companion]; !ok {
					issues = append(issues, sqlIssue(col.path, col.line, "%s.%s lacks %s", table, flag, companion))
				}
			}
		}
	}
	err = sqlQueries(tree, func(path string, s sqlTokens) {
		issues = append(issues, schema.checkQuery(path, s)...)
	})
	if err != nil {
		issues = append(issues, err.Error())
	}
	slices.Sort(issues)
	return issues
}

func failureCompanions(flag string) [2]string { return [2]string{flag + "_cause", flag + "_owner"} }

func (schema sqlSchema) checkQuery(path string, s sqlTokens) []string {
	if len(s) == 0 {
		return nil
	}
	if s.starts("with") {
		return sqlCTEs(path, s, func(part sqlTokens) []string { return schema.checkQuery(path, part) })
	}
	if s.starts("copy") && s.at(1, '(') { // COPY (query) can contain a data-modifying CTE.
		return schema.checkQuery(path, s[1].body)
	}
	name, tail, ok := s.writeTarget()
	if !ok {
		if s.starts("select") || s.starts("values") || s.starts("table") || s.starts("delete", "from") {
			return nil
		}
		return []string{sqlIssue(path, s[0].line, "unsupported application SQL statement")}
	}
	cols, exists := schema[name]
	if !exists {
		return []string{sqlIssue(path, s[0].line, "unresolved SQL write target %s", name)}
	}
	if !cols.hasFlags() {
		return nil
	}
	alias, tail := tail.writeAlias()
	if alias != "" {
		name = sqlTable{name.schema, alias}
	}
	switch {
	case s.starts("update") && tail.starts("set"):
		return cols.checkSet(path, name, tail, "UPDATE", nil)
	case s.starts("insert") && tail.at(0, '('):
		return cols.checkInsert(path, s[0].line, name, tail)
	default:
		return []string{sqlIssue(path, s[0].line, "unsupported write form against a tracked table (%s)", s[0].text)}
	}
}

func (cols sqlColumns) hasFlags() bool {
	for name, col := range cols {
		if col.tracked(name) {
			return true
		}
	}
	return false
}

func (cols sqlColumns) checkSet(path string, table sqlTable, s sqlTokens, arm string, rows []sqlAssignments) []string {
	line := s[0].line
	values, ok := cols.sqlSet(s)
	if !ok {
		return []string{sqlIssue(path, line, "unsupported %s assignment (expected column = expression)", arm)}
	}
	return cols.checkAssignments(path, line, table, arm, values, false, rows)
}

func (cols sqlColumns) checkInsert(path string, line int, table sqlTable, s sqlTokens) []string {
	unsupported := func() []string {
		return []string{sqlIssue(path, line, "unsupported INSERT against a tracked table (expected explicit columns and VALUES)")}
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
	var rows []sqlAssignments
	for {
		if !s.at(0, '(') {
			return append(issues, unsupported()...)
		}
		parts := s[0].body.split(',')
		if len(parts) != len(names) || slices.ContainsFunc(parts, func(p sqlTokens) bool { return len(p) == 0 }) {
			return append(issues, unsupported()...)
		}
		values := sqlAssignments{}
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
		case len(clause.conflictSet()) != 0:
			return append(issues, cols.checkSet(path, table, clause.conflictSet(), "ON CONFLICT DO UPDATE", rows)...)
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

func (cols sqlColumns) checkAssignments(path string, line int, table sqlTable, arm string, values sqlAssignments, insert bool, rows []sqlAssignments) []string {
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
			issues = append(issues, sqlIssue(path, line, "%s omits %s without a proven healthy default", arm, flag))
		} else if col.boolean() && failureLiteralFalse(expr) {
			continue
		}
		for _, companion := range failureCompanions(flag) {
			value := values[companion]
			if sqlEmpty(value, table, companion) || slices.ContainsFunc(rows, func(row sqlAssignments) bool {
				ref := sqlUncast(value)
				return len(ref) == 3 && ref.ident(0) == "excluded" && ref.at(1, '.') && sqlEmpty(row[ref.ident(2)], table, companion)
			}) {
				issues = append(issues, sqlIssue(path, line, "%s may set %s without supplying %s", arm, flag, companion))
			}
		}
	}
	return issues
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
