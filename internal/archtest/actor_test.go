package archtest

import (
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const actorHistoryPath = "db/migrations/000015_quest_sharing.up.sql"

var historicalActorException = actorException{
	path:      actorHistoryPath,
	reference: actorHistoryPath + ":84–90",
	// Exact inner UPDATE, including the WHERE predicate and RETURNING list.
	fingerprint: "3e66e9d3e20dc531285b8c0c4782fef0812ea55c070b246a50e89580ef19728c",
	reason:      "One-time cancellation of pending completions whose marker was removed, before status_by existed; no human actor is inferred.",
}

type actorException struct{ path, reference, fingerprint, reason string }

func TestStateChangesNameTheirActor(t *testing.T) {
	t.Run("final schema", actorSchemaFixtures)
	t.Run("local assignments", actorWriteFixtures)
	t.Run("historical exception", actorExceptionFixtures)
	t.Run("repository", func(t *testing.T) {
		root, _ := moduleRoot(t)
		for _, issue := range actorScan(os.DirFS(root), []actorException{historicalActorException}) {
			t.Error(issue)
		}
	})
}

func trackedActorColumn(name string) bool {
	return name == "status" || name == "state" || strings.HasSuffix(name, "_status") || strings.HasSuffix(name, "_state")
}

func actorScan(tree fs.FS, exceptions []actorException) []string {
	var issues []string
	type exceptionKey struct{ path, fingerprint string }
	matches := make(map[exceptionKey]int)
	check := func(path string, s sqlTokens, schema sqlSchema) {
		issues = append(issues, sqlUpdates(path, s, func(u sqlUpdate) []string {
			line, _ := u.span()
			cols, ok := schema[u.table]
			if !ok {
				return []string{sqlIssue(path, line, "unresolved %s target %s", u.arm, u.table)}
			}
			tracked := false
			for col := range cols {
				if trackedActorColumn(col) {
					tracked = true
					break
				}
			}
			if !tracked {
				return nil
			}
			if !u.set.starts("set") {
				return []string{sqlIssue(path, line, "unsupported %s against tracked table %s", u.arm, u.table)}
			}
			values, ok := cols.sqlSet(u.set)
			if !ok {
				return []string{sqlIssue(path, u.set[0].line, "unsupported %s assignment against tracked table %s", u.arm, u.table)}
			}
			var missing []string
			for col := range values {
				actor := col + "_by"
				if trackedActorColumn(col) && sqlEmpty(values[actor], u.reference(), actor) {
					missing = append(missing, sqlIssue(path, u.set[0].line, "%s sets %s.%s without supplying %s", u.arm, u.table, col, actor))
				}
			}
			if len(missing) != 0 && u.arm == "UPDATE" {
				for _, e := range exceptions {
					if e.path == path && e.fingerprint == u.tokens.fingerprint() {
						key := exceptionKey{e.path, e.fingerprint}
						matches[key]++
						if matches[key] == 1 && strings.TrimSpace(e.reason) != "" {
							return nil
						}
						break
					}
				}
			}
			return missing
		})...)
	}

	schema, err := sqlForwardSchema(tree, check)
	if err != nil {
		return append(issues, err.Error())
	}
	for table, cols := range schema {
		for name, col := range cols {
			if _, ok := cols[name+"_by"]; trackedActorColumn(name) && !ok {
				issues = append(issues, sqlIssue(col.path, col.line, "%s.%s lacks %s_by", table, name, name))
			}
		}
	}
	queryCount := 0
	err = sqlQueries(tree, func(path string, s sqlTokens) {
		if len(s) != 0 {
			queryCount++
			check(path, s, schema)
		}
	})
	if err != nil {
		issues = append(issues, err.Error())
	} else if queryCount == 0 {
		issues = append(issues, "db/queries: no application SQL statements")
	}

	seen := make(map[exceptionKey]bool)
	for _, e := range exceptions {
		key := exceptionKey{e.path, e.fingerprint}
		if seen[key] {
			issues = append(issues, e.reference+": duplicate historical actor exception")
		}
		seen[key] = true
		if strings.TrimSpace(e.reason) == "" {
			issues = append(issues, e.reference+": historical actor exception needs a nonblank reason")
		}
		if n := matches[key]; n != 1 {
			issues = append(issues, fmt.Sprintf("%s: historical actor exception matched %d failing UPDATEs; want exactly one", e.reference, n))
		}
	}
	slices.Sort(issues)
	return issues
}

const actorFixtureBase = `CREATE TABLE jobs (id int PRIMARY KEY, status text, status_by uuid, streak_count int, note text);
CREATE TABLE rewards (id int PRIMARY KEY, status text, status_by uuid, UNIQUE (id));`

func actorFixture(t *testing.T, tree fstest.MapFS, exceptions []actorException, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := actorScan(tree, exceptions); !slices.Equal(got, want) {
		t.Errorf("diagnostics = %q; want %q", got, want)
	}
}

func actorSchemaFixtures(t *testing.T) {
	const later = "db/migrations/10_changes.up.sql:1: public.jobs.lifecycle_state lacks lifecycle_state_by"
	const base = "db/migrations/2_tables.up.sql:1: public.jobs.status lacks status_by"
	for _, tc := range []struct {
		name, before, after string
		want                []string
	}{
		{"created without actor", "CREATE TABLE jobs (status text, created_by uuid);", "", []string{base}},
		{"added without actor", actorFixtureBase, "ALTER TABLE jobs ADD lifecycle_state text;", []string{later}},
		{"actor added in numeric order", "CREATE TABLE jobs (status text);", "ALTER TABLE jobs ADD status_by uuid;", nil},
		{"actor dropped", actorFixtureBase, "ALTER TABLE jobs DROP status_by;", []string{base}},
		{"actor renamed", actorFixtureBase, "ALTER TABLE jobs RENAME status_by TO updated_by;", []string{base}},
		{"track renamed column", "CREATE TABLE jobs (phase text);", "ALTER TABLE jobs RENAME phase TO lifecycle_state;", []string{later}},
		{"table dropped", "CREATE TABLE jobs (status text);", "DROP TABLE jobs;", nil},
		{"table renamed", "CREATE TABLE jobs (status text);", "ALTER TABLE jobs RENAME TO tasks;", []string{"db/migrations/2_tables.up.sql:1: public.tasks.status lacks status_by"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			actorFixture(t, fstest.MapFS{
				"db/migrations/2_tables.up.sql":     {Data: []byte(tc.before)},
				"db/migrations/10_changes.up.sql":   {Data: []byte(tc.after)},
				"db/migrations/11_ignored.down.sql": {Data: []byte("UNSUPPORTED;")},
				"db/queries/read.sql":               {Data: []byte("SELECT 1;")},
			}, nil, tc.want...)
		})
	}
	t.Run("fail closed on unsupported DDL", func(t *testing.T) {
		actorFixture(t, fstest.MapFS{
			"db/migrations/2_tables.up.sql": {Data: []byte("CREATE TABLE jobs AS SELECT 'open' AS status;")},
			"db/queries/read.sql":           {Data: []byte("SELECT 1;")},
		}, nil, "db/migrations/2_tables.up.sql:1: unsupported migration statement or table DDL")
	})
	t.Run("empty migration source", func(t *testing.T) {
		actorFixture(t, fstest.MapFS{"db/migrations": {Mode: fs.ModeDir}}, nil, "db/migrations: no forward SQL statements")
	})
	t.Run("empty query source", func(t *testing.T) {
		actorFixture(t, fstest.MapFS{
			"db/migrations/2_tables.up.sql": {Data: []byte(actorFixtureBase)},
			"db/queries/read.sql":           {Data: []byte("-- only a comment")},
		}, nil, "db/queries: no application SQL statements")
	})
}

func actorWriteFixtures(t *testing.T) {
	const p = "db/queries/writes.sql:"
	const updateJobs = "UPDATE sets public.jobs.status without supplying status_by"
	const updateRewards = "UPDATE sets public.rewards.status without supplying status_by"
	const approve = `WITH approved AS (
  UPDATE ONLY public."jobs" AS q
  SET status = 'approved', status_by = sqlc.arg(status_by)::uuid
  WHERE q.status = 'pending' RETURNING q.id
), renumbered AS (
  UPDATE jobs q
  SET streak_count = CASE WHEN k.status = 'pending' THEN 1 ELSE 0 END
  FROM jobs k WHERE q.id = k.id AND q.status = 'approved' RETURNING q.id
) SELECT * FROM approved;`
	const renumbered = `WITH renumbered AS (
  UPDATE jobs q
  SET streak_count = CASE WHEN k.status = 'pending' THEN 1 ELSE 0 END
  FROM jobs k WHERE q.id = k.id AND q.status = 'approved' RETURNING q.id
) SELECT * FROM renumbered;`
	const rewardInsert = `INSERT INTO rewards (id, status) VALUES (1, 'pending')
ON CONFLICT (id) WHERE status = 'pending' DO NOTHING;`
	for _, tc := range []struct {
		name, query string
		want        []string
	}{
		{"direct reward actor", "UPDATE rewards\nSET status = 'approved', status_by = $3 WHERE id = $1;", nil},
		{"direct reward actor missing", "UPDATE rewards\nSET status = 'approved' WHERE id = $1;", []string{p + "2: " + updateRewards}},
		{"aliased CTE actor", approve, nil},
		{"aliased CTE actor missing", strings.Replace(approve, ", status_by = sqlc.arg(status_by)::uuid", "", 1), []string{p + "3: " + updateJobs}},
		{"cast null", strings.Replace(approve, "sqlc.arg(status_by)::uuid", "CAST(((NULL)) AS uuid)", 1), []string{p + "3: " + updateJobs}},
		{"cast chain null", strings.Replace(approve, "sqlc.arg(status_by)::uuid", "((NULL)::text)::uuid", 1), []string{p + "3: " + updateJobs}},
		{"default", strings.Replace(approve, "sqlc.arg(status_by)::uuid", "DEFAULT", 1), []string{p + "3: " + updateJobs}},
		{"self assignment", strings.Replace(approve, "sqlc.arg(status_by)::uuid", `q."status_by"::uuid`, 1), []string{p + "3: " + updateJobs}},
		{"separate CTE comment and expressions are not assignments", `WITH attribution AS (UPDATE rewards SET status_by = $1 RETURNING id)
UPDATE jobs j SET status = 'approved' /* status_by = $1 */, note = $$status_by = $1$$
FROM attribution a WHERE j.id = a.id AND j.status_by IS NOT NULL RETURNING j.status_by;`, []string{p + "2: " + updateJobs}},
		{"renumbered only reads status", renumbered, nil},
		{"renumbered actually writes status", strings.Replace(renumbered, "SET streak_count", "SET status = 'approved', streak_count", 1), []string{p + "3: " + updateJobs}},
		{"conflict predicate only reads status", rewardInsert, nil},
		{"conflict arm needs actor even with insert actor", `INSERT INTO rewards (id, status, status_by) VALUES (1, 'pending', $3)
ON CONFLICT (id) WHERE status = 'pending' DO UPDATE SET status = 'approved';`, []string{p + "2: ON CONFLICT DO UPDATE sets public.rewards.status without supplying status_by"}},
		{"conflict arm has own actor", strings.Replace(rewardInsert, "DO NOTHING", "DO UPDATE SET status = 'approved', status_by = $3", 1), nil},
		{"tuple is unsupported", "UPDATE jobs SET (status, note) = ('approved', 'note');", []string{p + "1: unsupported UPDATE assignment against tracked table public.jobs"}},
		{"merge is unsupported", "MERGE INTO jobs USING rewards ON jobs.id = rewards.id WHEN MATCHED THEN UPDATE SET status = 'approved';", []string{p + "1: unsupported MERGE against tracked table public.jobs"}},
		{"unresolved target", "UPDATE missing SET status = 'approved';", []string{p + "1: unresolved UPDATE target public.missing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			actorFixture(t, fstest.MapFS{
				"db/migrations/1_tables.up.sql": {Data: []byte(actorFixtureBase)},
				"db/queries/writes.sql":         {Data: []byte(tc.query)},
			}, nil, tc.want...)
		})
	}
	t.Run("wrong tracked field's actor", func(t *testing.T) {
		actorFixture(t, fstest.MapFS{
			"db/migrations/1_tables.up.sql": {Data: []byte(actorFixtureBase + " ALTER TABLE jobs ADD lifecycle_state text, ADD lifecycle_state_by uuid;")},
			"db/queries/writes.sql":         {Data: []byte("UPDATE jobs SET lifecycle_state = 'closed', status_by = $1;")},
		}, nil, p+"1: UPDATE sets public.jobs.lifecycle_state without supplying lifecycle_state_by")
	})
	t.Run("later DDL cannot hide earlier actorless UPDATE", func(t *testing.T) {
		actorFixture(t, fstest.MapFS{
			"db/migrations/1_tables.up.sql":  {Data: []byte(actorFixtureBase)},
			"db/migrations/2_changes.up.sql": {Data: []byte("ALTER TABLE jobs ADD lifecycle_state text, ADD lifecycle_state_by uuid;\nUPDATE jobs SET lifecycle_state = 'closed';\nALTER TABLE jobs DROP lifecycle_state;")},
			"db/queries/writes.sql":          {Data: []byte("SELECT 1;")},
		}, nil, "db/migrations/2_changes.up.sql:2: UPDATE sets public.jobs.lifecycle_state without supplying lifecycle_state_by")
	})
}

func actorExceptionFixtures(t *testing.T) {
	const write = `WITH cancelled AS (
UPDATE quest_completions c
SET status = 'cancelled'
WHERE c.status = 'pending' AND c.member_id IS NULL
RETURNING c.household_id, c.quest_id, c.done_at
) SELECT * FROM cancelled;`
	const violation = "UPDATE sets public.quest_completions.status without supplying status_by"
	ref := historicalActorException.reference
	blank := historicalActorException
	blank.reason = " \t "
	for _, tc := range []struct {
		name, source, elsewhere string
		exceptions              []actorException
		want                    []string
	}{
		{"exact", write, "", []actorException{historicalActorException}, nil},
		{"normalized", strings.Replace(write, "SET status", "set /* historical */ status", 1), "", []actorException{historicalActorException}, nil},
		{"blank reason", write, "", []actorException{blank}, []string{actorHistoryPath + ":3: " + violation, ref + ": historical actor exception needs a nonblank reason"}},
		{"removed", "", "", []actorException{historicalActorException}, []string{ref + ": historical actor exception matched 0 failing UPDATEs; want exactly one"}},
		{"predicate changed", strings.Replace(write, "IS NULL", "IS NOT NULL", 1), "", []actorException{historicalActorException}, []string{actorHistoryPath + ":3: " + violation, ref + ": historical actor exception matched 0 failing UPDATEs; want exactly one"}},
		{"duplicate identical site", write + "\n" + write, "", []actorException{historicalActorException}, []string{actorHistoryPath + ":9: " + violation, ref + ": historical actor exception matched 2 failing UPDATEs; want exactly one"}},
		{"duplicate exception entry", write, "", []actorException{historicalActorException, historicalActorException}, []string{ref + ": duplicate historical actor exception"}},
		{"same write in another file", write, write, []actorException{historicalActorException}, []string{"db/migrations/000016_other.up.sql:3: " + violation}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			actorFixture(t, fstest.MapFS{
				"db/migrations/000014_base.up.sql":  {Data: []byte("CREATE TABLE quest_completions (status text, member_id uuid, household_id uuid, quest_id uuid, done_at timestamptz);")},
				actorHistoryPath:                    {Data: []byte(tc.source)},
				"db/migrations/000016_other.up.sql": {Data: []byte(tc.elsewhere)},
				"db/migrations/000025_actor.up.sql": {Data: []byte("ALTER TABLE quest_completions ADD status_by uuid;")},
				"db/queries/read.sql":               {Data: []byte("SELECT 1;")},
			}, tc.exceptions, tc.want...)
		})
	}
}
