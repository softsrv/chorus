package archtest

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// Each exception is scoped to a full statement in one migration. These are
// historical decisions, not precedent for shipping an incompatible change.
var overlapMigrationApprovals = []migrationApproval{
	{
		"db/migrations/000011_single_login_households.up.sql",
		`CREATE UNIQUE INDEX IF NOT EXISTS household_members_one_login ON household_members (household_id);`,
		"Grandfathered single-login conversion: the prior multi-login writer could add a second membership.",
	},
	{
		"db/migrations/000013_combos.up.sql",
		`ALTER TABLE household_quests ADD CONSTRAINT household_quests_household_id_id_key UNIQUE (household_id, id);`,
		"The existing primary key on id already guarantees uniqueness of the composite foreign-key target.",
	},
	{
		"db/migrations/000014_quest_completions_pending.up.sql",
		`ALTER TABLE quest_completions ALTER COLUMN status DROP DEFAULT;`,
		"Grandfathered: the prior writer did not supply the new required status column.",
	},
	{
		"db/migrations/000014_quest_completions_pending.up.sql",
		`ALTER TABLE quest_completions ALTER COLUMN approved_at DROP DEFAULT;`,
		"Grandfathered: the next statement drops NOT NULL, but old inserts omitting approved_at no longer get the old timestamp default.",
	},
	{
		"db/migrations/000014_quest_completions_pending.up.sql",
		`ALTER TABLE quest_completions ADD CONSTRAINT quest_completions_approved_at_check
		CHECK ((status = 'approved') = (approved_at IS NOT NULL));`,
		"Grandfathered with the pending-completion redesign; this ties a previously required timestamp to a new status.",
	},
	{
		"db/migrations/000014_quest_completions_pending.up.sql",
		`ALTER TABLE quest_completions ADD CONSTRAINT quest_completions_household_id_member_id_fkey
		FOREIGN KEY (household_id, member_id) REFERENCES family_members (household_id, id)
		ON DELETE SET NULL (member_id);`,
		"The same member keys pass; the replacement changes delete behavior from cascade to retaining completions with a NULL member.",
	},
	{
		"db/migrations/000015_quest_sharing.up.sql",
		`ALTER TABLE quest_completions ADD CONSTRAINT quest_completions_household_id_id_key UNIQUE (household_id, id);`,
		"The existing primary key on id already guarantees uniqueness of the composite foreign-key target.",
	},
	{
		"db/migrations/000015_quest_sharing.up.sql",
		`ALTER TABLE combo_award_completions ALTER COLUMN member_id SET NOT NULL;`,
		"Grandfathered: the prior writer did not supply the new member_id and there is no default.",
	},
	{
		"db/migrations/000015_quest_sharing.up.sql",
		`ALTER TABLE combo_award_completions DROP CONSTRAINT uq_combo_award_completions_combo_completion,
		ADD CONSTRAINT uq_combo_award_completions_combo_completion_member UNIQUE (combo_id, quest_completion_id, member_id);`,
		"Adding member_id to the unique key does not introduce new collisions; the separate NOT NULL change remains grandfathered.",
	},
	{
		"db/migrations/000019_admin_points_adjustments.up.sql",
		`ALTER TABLE points_awards
		ADD CONSTRAINT points_awards_kind_check CHECK (kind IN ('quest', 'combo', 'streak', 'admin')),
		ADD CONSTRAINT points_awards_points_check CHECK ((kind = 'admin' AND points <> 0) OR (kind <> 'admin' AND points >= 0));`,
		"Adds admin awards without changing the kinds or amounts accepted from the prior quest, combo, and streak writers.",
	},
	{
		"db/migrations/000020_reward_redemptions.up.sql",
		`ALTER TABLE points_awards
		ADD CONSTRAINT points_awards_kind_check CHECK (kind IN ('quest', 'combo', 'streak', 'admin', 'reward')),
		ADD CONSTRAINT points_awards_points_check CHECK ((kind = 'admin' AND points <> 0)
		    OR (kind = 'reward' AND points < 0) OR (kind NOT IN ('admin', 'reward') AND points >= 0));`,
		"Adds reward debits without changing accepted amounts for prior award kinds, including admin.",
	},
	{
		"db/migrations/000021_quest_claim_expiry.up.sql",
		`ALTER TABLE household_quests ADD CONSTRAINT household_quests_claim_expiry_with_holder
		CHECK ((claimed_by IS NULL) = (claim_expires_at IS NULL));`,
		"The preceding BEFORE trigger supplies or clears the deadline when old clients write the holder without supplying a deadline.",
	},
	{
		"db/migrations/000028_google_calendar_failure_metadata.up.sql",
		`ALTER TABLE google_calendar_connections
		ADD CONSTRAINT google_calendar_connections_broken_metadata_check CHECK (
		    (broken AND broken_cause IS NOT NULL AND broken_owner IS NOT NULL
		     AND broken_cause IN ('legacy_unknown', 'refresh_token_unreadable', 'refresh_grant_rejected')
		     AND broken_owner = 'connection_owner')
		    OR (NOT broken AND broken_cause IS NULL AND broken_owner IS NULL));`,
		"Historical no-overlap deploy: the prior writer could set broken without supplying cause and owner.",
	},
	{
		"db/migrations/000029_google_calendar_member_refusals.up.sql",
		`ALTER TABLE google_calendar_connections
		DROP CONSTRAINT google_calendar_connections_broken_metadata_check,
		ADD CONSTRAINT google_calendar_connections_broken_metadata_check CHECK (
		    (broken AND broken_cause IS NOT NULL AND broken_owner IS NOT NULL
		     AND broken_cause IN ('legacy_unknown', 'refresh_token_unreadable', 'refresh_grant_rejected',
		                          'token_unauthorized', 'calendar_list_refused')
		     AND broken_owner = 'connection_owner')
		    OR (NOT broken AND broken_cause IS NULL AND broken_owner IS NULL));`,
		"Widens the set of accepted causes without changing the combinations the prior revision can write.",
	},
	{
		"db/migrations/000033_quest_for_member.up.sql",
		`ALTER TABLE household_quests
		ADD CONSTRAINT household_quests_for_member_fkey FOREIGN KEY (household_id, for_member_id)
		    REFERENCES family_members (household_id, id) ON DELETE CASCADE,
		ADD CONSTRAINT household_quests_for_member_not_shareable_check CHECK (for_member_id IS NULL OR NOT shareable);`,
		"Old inserts omit for_member_id; its NULL default satisfies the CHECK and exempts the row from the composite FK. Overlapping updates to newly targeted quests were not verified.",
	},
	{
		"db/migrations/000034_word_of_the_day.up.sql",
		`ALTER TABLE household_quests ADD COLUMN word_of_the_day BOOLEAN NOT NULL DEFAULT false,
		ADD CONSTRAINT household_quests_word_of_the_day_check CHECK (NOT word_of_the_day
		    OR (for_member_id IS NOT NULL AND NOT shareable AND repeat_days = 1 AND event_start_date IS NULL));`,
		"Old inserts receive word_of_the_day = false and satisfy the CHECK. Overlapping updates to newly created Word of the Day quests were not verified.",
	},
	{
		"db/migrations/000034_word_of_the_day.up.sql",
		`CREATE UNIQUE INDEX household_quests_word_of_the_day_idx
		ON household_quests (household_id, for_member_id) WHERE word_of_the_day;`,
		"Old inserts receive word_of_the_day = false and are excluded from the index; overlapping updates to newly indexed quests were not verified.",
	},
}

func TestNewUpMigrationsAreOverlapSafe(t *testing.T) {
	root, _ := moduleRoot(t)
	issues, err := overlapMigrationScan(os.DirFS(root), overlapMigrationApprovals)
	for _, issue := range issues {
		t.Error(issue)
	}
	if err != nil {
		t.Fatal(err)
	}
}

type overlapFinding struct {
	key    migrationApprovalKey
	issues []string
}

func overlapMigrationScan(tree fs.FS, approvals []migrationApproval) ([]string, error) {
	entries, duplicates, matches, issues := migrationApprovalIndex(approvals)
	var findings []overlapFinding
	occurrences := make([]int, len(approvals))
	var start sqlSchema
	var lastPath string
	_, err := sqlForwardSchema(tree, func(path string, stmt sqlTokens, current sqlSchema) {
		if path != lastPath {
			start = make(sqlSchema, len(current))
			for table, cols := range current {
				start[table] = maps.Clone(cols)
			}
			lastPath = path
		}
		key := migrationApprovalKey{path, stmt.fingerprint()}
		i, listed := entries[key]
		if listed {
			occurrences[i]++
			if occurrences[i] > 1 {
				issues = append(issues, sqlIssue(path, stmt[0].line, "approval matches more than one statement"))
			}
		}
		if problems := overlapStatement(path, stmt, start, current); len(problems) != 0 {
			if listed {
				matches[i]++
			}
			findings = append(findings, overlapFinding{key, problems})
		}
	})
	for _, f := range findings {
		i, ok := entries[f.key]
		if !ok || duplicates[f.key] || occurrences[i] != 1 || !approvals[i].hasReason() {
			issues = append(issues, f.issues...)
		}
	}
	if err == nil {
		issues = append(issues, staleMigrationApprovals(approvals, matches)...)
	}
	return issues, err
}

func overlapStatement(path string, stmt sqlTokens, start, current sqlSchema) []string {
	var issues []string
	flag := func(line int, why string) {
		issues = append(issues, sqlIssue(path, line, "%s; expand before contracting or add the exact migration path and full statement with a reason to overlapMigrationApprovals", why))
	}
	switch {
	case stmt.starts("alter", "table"):
		table, _ := stmt[2:].skip("if", "exists").skip("only").table()
		if current[table] == nil {
			flag(stmt[0].line, "unknown ALTER TABLE target")
		} else if old, ok := start[table]; ok {
			// Replay on a copy so action-order state never mutates the scanner's
			// live inventory. sqlForwardSchema independently handles replay errors.
			shadow := sqlSchema{table: maps.Clone(current[table])}
			shadow.walkAlterTable(path, stmt[2:], func(action sqlTokens, cols sqlColumns) {
				if len(action) == 0 {
					flag(stmt[0].line, "empty ALTER TABLE action")
					return
				}
				if why := overlapAlterAction(path, action, old, cols); why != "" {
					flag(action[0].line, why)
				}
				// Even an approved rename must not make subsequent tightening
				// look as though it targets a newly introduced table or column.
				if action.starts("rename", "to") && action.ident(2) != "" {
					start[sqlTable{table.schema, action.ident(2)}] = maps.Clone(old)
				} else if action.starts("rename") {
					tail := action[1:].skip("column")
					if col, prior := old[tail.ident(0)]; prior && tail.ident(2) != "" {
						old[tail.ident(2)] = col
					}
				}
			})
		}
	case stmt.starts("create", "unique", "index"):
		if why := overlapUniqueIndex(stmt[3:], start, current); why != "" {
			flag(stmt[0].line, why)
		}
	case stmt.starts("drop", "table"):
		// The destructive guard owns DROP TABLE and its approvals.
	case stmt.starts("create", "table"), stmt.starts("create", "index"),
		stmt.starts("create", "function"), stmt.starts("create", "or", "replace", "function"), stmt.starts("create", "trigger"),
		stmt.starts("insert"), stmt.starts("update"), stmt.starts("delete"), stmt.starts("with"):
		// New tables and non-unique indexes do not tighten old writes. Data
		// changes, function bodies and trigger behavior are review items.
	default:
		flag(stmt[0].line, "unrecognized overlap migration statement")
	}
	return issues
}

func overlapAlterAction(path string, action sqlTokens, old, cols sqlColumns) string {
	switch {
	case action.starts("add"):
		def := action[1:]
		if def.starts("not", "null") {
			return "unrecognized ADD NOT NULL constraint form"
		}
		if sqlConstraint(def) {
			return overlapConstraint(def, old, cols)
		}
		def = def.skip("column")
		if def.starts("if", "not", "exists") {
			def = def[3:]
			if _, exists := cols[def.ident(0)]; exists {
				return ""
			}
		}
		return overlapAddedColumn(path, def, old)
	case action.starts("drop", "constraint"):
		return ""
	case action.starts("drop"):
		// The destructive guard owns DROP COLUMN. The scanner verifies shape.
		return ""
	case action.starts("rename"):
		return "ALTER TABLE RENAME can break the running revision"
	case action.starts("alter"):
		tail := action[1:].skip("column")
		col, exists := cols[tail.ident(0)]
		if !exists {
			return "unrecognized ALTER COLUMN target"
		}
		_, prior := old[tail.ident(0)]
		return overlapAlterColumn(tail[1:], col, prior)
	default:
		return "unrecognized ALTER TABLE action"
	}
}

func overlapAlterColumn(action sqlTokens, col sqlColumn, prior bool) string {
	switch {
	case action.starts("set", "not", "null"):
		return "ALTER COLUMN SET NOT NULL on an existing table"
	case action.starts("drop", "default"):
		if col.notNull {
			return "ALTER COLUMN DROP DEFAULT on a NOT NULL column"
		}
	case action.starts("set", "default"):
		if col.notNull && sqlLiteralNull(action[2:]) {
			return "ALTER COLUMN SET DEFAULT NULL on a NOT NULL column (equivalent to DROP DEFAULT)"
		}
	case action.starts("type"), action.starts("set", "data", "type"):
		if prior {
			return "ALTER COLUMN TYPE on a migration-start column"
		}
	case action.starts("drop", "not", "null"):
		// Relaxing nullability does not tighten old writes.
	default:
		return "unrecognized ALTER COLUMN action"
	}
	return ""
}

func overlapAddedColumn(path string, def sqlTokens, old sqlColumns) string {
	parsed := sqlColumns{}
	if !parsed.add(path, def) {
		return "unrecognized ADD COLUMN definition"
	}
	col := parsed[def.ident(0)]
	_, tail := sqlType(def[1:])
	for i := range tail {
		clause := tail[i:]
		switch {
		case clause.starts("check") && clause.at(1, '(') && overlapMentions(clause[1].body, old):
			return "inline ADD COLUMN CHECK references a migration-start column"
		case clause.starts("unique", "nulls", "not", "distinct"):
			return "ADD UNIQUE NULLS NOT DISTINCT can reject old writes"
		case clause.starts("primary", "key") && !col.generatedDefault:
			return overlapPrimaryKeyDefaultIssue
		}
	}
	if col.notNull && !col.hasDefault {
		return "ADD COLUMN NOT NULL without a DEFAULT on an existing table"
	}
	return ""
}

const overlapPrimaryKeyDefaultIssue = "ADD PRIMARY KEY on an existing table requires a sequence-backed, identity or generated default"

func overlapConstraint(def sqlTokens, old, cols sqlColumns) string {
	if def.starts("constraint") && def.ident(1) != "" {
		def = def[2:]
	}
	var list sqlTokens
	switch {
	case def.starts("check") && def.at(1, '(') && len(def[1].body) != 0:
		// A new-column-only CHECK still needs review of old writes' defaults.
		if overlapMentions(def[1].body, old) {
			return "ADD CHECK references a migration-start column"
		}
		return ""
	case def.starts("foreign", "key"), def.starts("primary", "key"):
		list = def[2:]
	case def.starts("unique"):
		list = def[1:]
		if list.starts("nulls", "not", "distinct") {
			return "ADD UNIQUE NULLS NOT DISTINCT can reject old writes"
		}
		list = list.skip("nulls", "distinct")
	case def.starts("exclude"):
		list = def[1:]
		if list.starts("using") && list.ident(1) != "" {
			list = list[2:]
		}
		if !list.at(0, '(') || len(list[0].body) == 0 {
			return "unrecognized ADD EXCLUDE keys"
		}
		for _, key := range list[0].body.split(',') {
			// Accept simple column keys only. Expression or decorated keys
			// merit review rather than guessing their dependencies.
			if key.ident(0) == "" || !key[1:].starts("with") {
				return "ambiguous ADD EXCLUDE key"
			}
			if _, known := cols[key.ident(0)]; !known {
				return "unknown ADD EXCLUDE key column"
			}
			if _, prior := old[key.ident(0)]; prior {
				return "ADD EXCLUDE references a migration-start column"
			}
		}
		return ""
	default:
		return "unrecognized ADD constraint form"
	}
	if !list.at(0, '(') {
		return "unrecognized ADD constraint column list"
	}
	for _, key := range list[0].body.split(',') {
		name := key.ident(0)
		col, known := cols[name]
		if len(key) != 1 || !known {
			return "ambiguous ADD constraint key column"
		}
		if _, prior := old[name]; prior {
			return "ADD constraint references a migration-start column"
		}
		if def.starts("primary", "key") && !col.generatedDefault {
			return overlapPrimaryKeyDefaultIssue
		}
	}
	return ""
}

func overlapMentions(tokens sqlTokens, cols sqlColumns) bool {
	for i, tok := range tokens {
		if _, found := cols[tokens.ident(i)]; found || overlapMentions(tok.body, cols) {
			return true
		}
	}
	return false
}

func overlapUniqueIndex(s sqlTokens, start, current sqlSchema) string {
	s = s.skip("concurrently").skip("if", "not", "exists")
	if !s.starts("on") && s.ident(0) != "" {
		s = s[1:]
	}
	if !s.starts("on") {
		return "ambiguous CREATE UNIQUE INDEX target"
	}
	table, tail := s[1:].skip("only").table()
	cols := current[table]
	if cols == nil {
		return "unknown CREATE UNIQUE INDEX table"
	}
	if tail.starts("using") && tail.ident(1) != "" {
		tail = tail[2:]
	}
	if !tail.at(0, '(') {
		return "ambiguous CREATE UNIQUE INDEX keys"
	}
	old := start[table]
	for _, key := range tail[0].body.split(',') {
		name := key.ident(0)
		if name == "" || len(key) != 1 {
			return "ambiguous CREATE UNIQUE INDEX key (only simple column keys are recognized)"
		}
		if _, known := cols[name]; !known {
			return "unknown CREATE UNIQUE INDEX key column"
		}
		if _, prior := old[name]; prior {
			return "CREATE UNIQUE INDEX key references a migration-start column"
		}
	}
	tail = tail[1:]
	if tail.starts("include") && tail.at(1, '(') {
		tail = tail[2:]
	}
	if tail.starts("nulls", "not", "distinct") {
		if old != nil {
			return "CREATE UNIQUE INDEX NULLS NOT DISTINCT can reject old writes"
		}
		tail = tail[3:]
	}
	tail = tail.skip("nulls", "distinct")
	if tail.starts("with") && tail.at(1, '(') {
		tail = tail[2:]
	}
	if tail.starts("tablespace") && tail.ident(1) != "" {
		tail = tail[2:]
	}
	if len(tail) != 0 && (!tail.starts("where") || len(tail) <= 1) {
		return "unrecognized CREATE UNIQUE INDEX clauses"
	}
	return ""
}

const overlapFixturePath = "db/migrations/000002_overlap.up.sql"

func overlapFixture(sql string) fstest.MapFS {
	return fstest.MapFS{
		"db/migrations/000001_base.up.sql": {Data: []byte("CREATE TABLE things (id int PRIMARY KEY, broken boolean, label text NOT NULL DEFAULT '');")},
		overlapFixturePath:                 {Data: []byte(sql)},
	}
}

func TestOverlapMigrationStructuralChanges(t *testing.T) {
	for _, tc := range []struct{ name, sql, why string }{
		{"historical check", "ALTER TABLE things ADD CONSTRAINT c CHECK (broken = false);", "ADD CHECK"},
		{"not valid check", "ALTER TABLE things ADD CHECK ((NOT broken)) NOT VALID;", "ADD CHECK"},
		{"inline check", "ALTER TABLE things ADD COLUMN extra int CHECK (extra > id);", "inline ADD COLUMN CHECK"},
		{"foreign key", "ALTER TABLE things ADD FOREIGN KEY (id) REFERENCES things (id);", "ADD constraint"},
		{"unique", "ALTER TABLE things ADD UNIQUE (broken);", "ADD constraint"},
		{"unique nulls not distinct", "ALTER TABLE things ADD extra int, ADD UNIQUE NULLS NOT DISTINCT (extra);", "ADD UNIQUE NULLS NOT DISTINCT"},
		{"primary key", "ALTER TABLE things ADD PRIMARY KEY (id);", "ADD constraint"},
		{"exclude", "ALTER TABLE things ADD EXCLUDE USING gist (id WITH =);", "ADD EXCLUDE"},
		{"set not null", "ALTER TABLE things ALTER broken SET NOT NULL;", "ALTER COLUMN SET NOT NULL"},
		{"new column set not null", "ALTER TABLE things ADD extra int;\nALTER TABLE things ALTER extra SET NOT NULL;", "ALTER COLUMN SET NOT NULL"},
		{"drop default", "ALTER TABLE things ALTER label DROP DEFAULT;", "ALTER COLUMN DROP DEFAULT"},
		{"set default null", "ALTER TABLE things ALTER label SET DEFAULT NULL;", "ALTER COLUMN SET DEFAULT NULL"},
		{"set default typed null", "ALTER TABLE things ALTER label SET DEFAULT (NULL::text);", "ALTER COLUMN SET DEFAULT NULL"},
		{"new column drop default", "ALTER TABLE things ADD extra int NOT NULL DEFAULT 0,\nALTER extra DROP DEFAULT;", "ALTER COLUMN DROP DEFAULT"},
		{"required column", "ALTER TABLE things ADD COLUMN extra int NOT NULL;", "ADD COLUMN NOT NULL"},
		{"required column with null default", "ALTER TABLE things ADD COLUMN extra int NOT NULL DEFAULT NULL;", "ADD COLUMN NOT NULL"},
		{"required column with typed null default", "ALTER TABLE things ADD COLUMN extra int DEFAULT CAST(NULL AS int) NOT NULL;", "ADD COLUMN NOT NULL"},
		{"required column with null default and collation", `ALTER TABLE things ADD COLUMN extra text NOT NULL DEFAULT NULL COLLATE "C";`, "ADD COLUMN NOT NULL"},
		{"inline unique nulls not distinct", "ALTER TABLE things ADD COLUMN extra int UNIQUE NULLS NOT DISTINCT;", "ADD UNIQUE NULLS NOT DISTINCT"},
		{"named inline unique nulls not distinct", "ALTER TABLE things ADD COLUMN extra int CONSTRAINT extra_key UNIQUE NULLS NOT DISTINCT;", "ADD UNIQUE NULLS NOT DISTINCT"},
		{"type", "ALTER TABLE things ALTER label TYPE varchar(20);", "ALTER COLUMN TYPE"},
		{"set data type", "ALTER TABLE things ALTER id SET DATA TYPE bigint;", "ALTER COLUMN TYPE"},
		{"rename column", "ALTER TABLE things RENAME COLUMN label TO title;", "ALTER TABLE RENAME"},
		{"rename table", "ALTER TABLE things RENAME TO items;", "ALTER TABLE RENAME"},
		{"unique index", "CREATE UNIQUE INDEX ix ON public.things (id);", "CREATE UNIQUE INDEX key"},
		{"partial unique index", `CREATE UNIQUE INDEX IF NOT EXISTS ix ON "things" ("label") WHERE broken;`, "CREATE UNIQUE INDEX key"},
		{"ambiguous key", "CREATE UNIQUE INDEX ix ON things (lower(label));", "ambiguous CREATE UNIQUE INDEX key"},
		{"unknown key", "CREATE UNIQUE INDEX ix ON things (unknown);", "unknown CREATE UNIQUE INDEX key column"},
		{"nullable key with nulls not distinct", "ALTER TABLE things ADD extra int;\nCREATE UNIQUE INDEX ix ON things (extra) INCLUDE (id) NULLS NOT DISTINCT;", "CREATE UNIQUE INDEX NULLS NOT DISTINCT"},
		{"ambiguous target", "CREATE UNIQUE INDEX ix ON other.things (id);", "unknown CREATE UNIQUE INDEX table"},
		{"unknown constraint action", "ALTER TABLE things ADD CONSTRAINT c UNIQUE USING INDEX ix;", "unrecognized ADD constraint column list"},
		{"unknown alter target", "ALTER TABLE IF EXISTS private.things ADD CHECK (NOT broken);", "unknown ALTER TABLE target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues, err := overlapMigrationScan(overlapFixture(tc.sql), nil)
			if err != nil {
				t.Fatal(err)
			}
			assertMigrationIssues(t, issues, fmt.Sprintf("%s:%d: %s", overlapFixturePath, 1+strings.Count(tc.sql, "\n"), tc.why))
			if !strings.Contains(issues[0], "exact migration path and full statement with a reason to overlapMigrationApprovals") {
				t.Errorf("missing approval guidance: %s", issues[0])
			}
		})
	}
}

func overlapPrimaryKeyFixture(sql string) fstest.MapFS {
	tree := overlapFixture(sql)
	tree["db/migrations/000001_base.up.sql"].Data = []byte("CREATE TABLE things (id int NOT NULL UNIQUE, sequence_seed serial);")
	return tree
}

func TestOverlapMigrationNewColumnPrimaryKey(t *testing.T) {
	for _, tc := range []struct {
		name, def string
		allowed   bool
	}{
		{"no default", "int", false},
		{"null default", "int DEFAULT NULL", false},
		{"constant default", "int DEFAULT 0", false},
		{"unrecognized default", "int DEFAULT abs(-1)", false},
		{"sequence expression", "int DEFAULT nextval('things_sequence_seed_seq') * 0", false},
		{"direct sequence default", "int DEFAULT pg_catalog.nextval('things_sequence_seed_seq'::regclass)", true},
		{"serial", "serial", true},
		{"identity always", "int GENERATED ALWAYS AS IDENTITY", true},
		{"identity by default", "int GENERATED BY DEFAULT AS IDENTITY", true},
		{"generated expression", "int GENERATED ALWAYS AS (id) STORED", true},
	} {
		for _, key := range []struct{ name, clause string }{
			{"inline", " CONSTRAINT things_pk PRIMARY KEY"},
			{"table", ", ADD CONSTRAINT things_pk PRIMARY KEY (extra)"},
		} {
			t.Run(tc.name+"/"+key.name, func(t *testing.T) {
				tree := overlapPrimaryKeyFixture("ALTER TABLE things ADD COLUMN extra " + tc.def + key.clause + ";")
				issues, err := overlapMigrationScan(tree, nil)
				if err != nil {
					t.Fatal(err)
				}
				if tc.allowed {
					assertMigrationIssues(t, issues)
				} else {
					assertMigrationIssues(t, issues, overlapFixturePath+":1: "+overlapPrimaryKeyDefaultIssue)
				}
			})
		}
	}
}

// Subsequent constraints must see both upgrades and removals of generated defaults.
func TestOverlapMigrationDefaultReplay(t *testing.T) {
	const sequence = "nextval('things_sequence_seed_seq')"
	for _, tc := range []struct{ name, initial, alter, why string }{
		{"change to sequence", "0", "SET DEFAULT " + sequence, ""},
		{"replace sequence", sequence, "SET DEFAULT 0", overlapPrimaryKeyDefaultIssue},
		{"drop sequence", sequence, "DROP DEFAULT", overlapPrimaryKeyDefaultIssue},
		{"replace sequence with null", sequence, "SET DEFAULT NULL", overlapPrimaryKeyDefaultIssue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := overlapPrimaryKeyFixture("ALTER TABLE things ADD extra int DEFAULT " + tc.initial +
				"; ALTER TABLE things ALTER extra " + tc.alter + "; ALTER TABLE things ADD PRIMARY KEY (extra);")
			issues, err := overlapMigrationScan(tree, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.why == "" {
				assertMigrationIssues(t, issues)
			} else {
				assertMigrationIssues(t, issues, overlapFixturePath+":1: "+tc.why)
			}
		})
	}
}

func TestOverlapMigrationSerialDefaults(t *testing.T) {
	for _, kind := range []string{"smallserial", "serial", "bigserial", "serial2", "serial4", "serial8"} {
		t.Run(kind, func(t *testing.T) {
			tree := overlapFixture("ALTER TABLE things ADD extra " + kind + ";\nALTER TABLE things ALTER counter DROP DEFAULT;")
			tree["db/migrations/000001_base.up.sql"].Data = []byte("CREATE TABLE things (counter " + kind + ");")
			issues, err := overlapMigrationScan(tree, nil)
			if err != nil {
				t.Fatal(err)
			}
			assertMigrationIssues(t, issues, overlapFixturePath+":2: ALTER COLUMN DROP DEFAULT")
		})
	}
}

func TestOverlapMigrationExpansion(t *testing.T) {
	issues, err := overlapMigrationScan(overlapFixture(`
ALTER TABLE things ADD extra int NOT NULL DEFAULT 0,
    ADD CHECK (extra >= 0 AND 'label' <> 'broken');
ALTER TABLE things ADD optional int, ADD FOREIGN KEY (optional) REFERENCES things (id);
ALTER TABLE things ADD COLUMN unique_optional int UNIQUE;
ALTER TABLE things ALTER label SET DEFAULT 'x';
ALTER TABLE things ALTER label SET DEFAULT 'NULL';
ALTER TABLE things ALTER unique_optional SET DEFAULT NULL;
ALTER TABLE things ALTER optional TYPE bigint, ALTER optional DROP DEFAULT,
    ALTER label DROP NOT NULL, ALTER extra SET DEFAULT 0, DROP CONSTRAINT IF EXISTS old_check;
CREATE UNIQUE INDEX ix ON things (optional) WHERE broken;
CREATE TABLE fresh (id int);
ALTER TABLE fresh ALTER id SET NOT NULL;
CREATE UNIQUE INDEX fresh_id ON fresh (id);
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	assertMigrationIssues(t, issues)
}

func TestOverlapMigrationApprovedRenamePreservesColumnHistory(t *testing.T) {
	const renameTable = "ALTER TABLE things RENAME TO items;"
	const renameColumn = "ALTER TABLE items RENAME COLUMN broken TO disabled;"
	issues, err := overlapMigrationScan(overlapFixture(renameTable+"\n"+renameColumn+`
CREATE UNIQUE INDEX ix ON items (disabled);
ALTER TABLE items ADD CHECK (NOT disabled);`), []migrationApproval{
		{overlapFixturePath, renameTable, "Reviewed table rename."},
		{overlapFixturePath, renameColumn, "Reviewed column rename."},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertMigrationIssues(t, issues, ":3: CREATE UNIQUE INDEX key", ":4: ADD CHECK")
}

func TestOverlapMigrationUnsupported(t *testing.T) {
	for _, tc := range []struct{ sql, diagnostic string }{
		{"ALTER TABLE things VALIDATE CONSTRAINT c;", "unsupported migration statement or table DDL"},
		{"ALTER TABLE things ALTER COLUMN id SET STATISTICS 50;", "unsupported migration statement or table DDL"},
		{"CREATE VIEW v AS SELECT * FROM things;", "unsupported migration statement or table DDL"},
		{"INSERT INTO things (label) VALUES (E'bad');", "unsupported SQL escape or Unicode quote"},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			_, err := overlapMigrationScan(overlapFixture(tc.sql), []migrationApproval{{overlapFixturePath, tc.sql, "An approval cannot clear scanner errors."}})
			if err == nil || !strings.Contains(err.Error(), overlapFixturePath+":1: "+tc.diagnostic) {
				t.Fatalf("scan error = %v; want %s", err, tc.diagnostic)
			}
		})
	}
}

func TestOverlapMigrationApprovals(t *testing.T) {
	const sql = "ALTER TABLE things ADD CHECK (NOT broken);"
	const finding = ":1: ADD CHECK"
	a := migrationApproval{overlapFixturePath, sql, "Reviewed the old revision's writes."}
	moved := migrationApproval{"db/migrations/000003_other.up.sql", sql, a.reason}
	blank := migrationApproval{overlapFixturePath, sql, " \t "}
	partial := migrationApproval{overlapFixturePath, "ADD CHECK (NOT broken);", a.reason}
	multiple := migrationApproval{overlapFixturePath, sql + " UPDATE things SET broken = false;", a.reason}
	for _, tc := range []struct {
		name, sql string
		approvals []migrationApproval
		want      []string
	}{
		{"exact", "-- comment\nalter TABLE THINGS add check (not BROKEN);", []migrationApproval{a}, nil},
		{"blank", sql, []migrationApproval{blank}, []string{"blank reason", finding}},
		{"duplicate", sql, []migrationApproval{a, a}, []string{"duplicate approval", finding}},
		{"moved", sql, []migrationApproval{moved}, []string{finding, "stale approval"}},
		{"changed", "ALTER TABLE things ADD CHECK (broken);", []migrationApproval{a}, []string{finding, "stale approval"}},
		{"partial", sql, []migrationApproval{partial}, []string{finding, "stale approval"}},
		{"multiple", sql, []migrationApproval{multiple}, []string{"must name one statement", finding}},
		{"repeated", sql + "\n" + sql, []migrationApproval{a}, []string{":2: approval matches more than one statement", finding, ":2: ADD CHECK"}},
		{"stale", "ALTER TABLE things ADD extra int;", []migrationApproval{a}, []string{"stale approval"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues, err := overlapMigrationScan(overlapFixture(tc.sql), tc.approvals)
			if err != nil {
				t.Fatal(err)
			}
			assertMigrationIssues(t, issues, tc.want...)
		})
	}
}
