package archtest

import (
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

type destructiveMigrationApproval = migrationApproval

// Keep the full top-level SQL here for review. Matching uses its normalized
// token fingerprint, not its line number or a range of migration versions.
var destructiveMigrationApprovals = []destructiveMigrationApproval{
	{
		"db/migrations/000011_single_login_households.up.sql",
		`DELETE FROM household_members
WHERE (household_id, user_id) IN (
    SELECT household_id, user_id
    FROM (
        SELECT
            household_id,
            user_id,
            ROW_NUMBER() OVER (
                PARTITION BY household_id
                ORDER BY
                    CASE WHEN role = 'admin' THEN 0 ELSE 1 END,
                    joined_at ASC,
                    user_id ASC
            ) AS rk
        FROM household_members
    ) ranked
    WHERE rk > 1
);`,
		"Remove memberships already archived by the single-login conversion so each household keeps one login.",
	},
	{
		"db/migrations/000022_drop_google_redirect_state.up.sql",
		"DROP TABLE IF EXISTS google_sign_in_handoffs;",
		"Discard single-use sign-in hand-off codes after the redirect flow was replaced by SDK credential exchange.",
	},
	{
		"db/migrations/000022_drop_google_redirect_state.up.sql",
		"DROP TABLE IF EXISTS oauth_states;",
		"Discard short-lived OAuth state and PKCE verifiers after both redirect flows were removed.",
	},
	{
		"db/migrations/000026_drop_unused_tables.up.sql",
		"DROP TABLE IF EXISTS household_invites, chores, household_members_retired;",
		"Remove unused invite and retired-membership tables and the old chores table after conversion to household quests.",
	},
}

func TestNewUpMigrationsAreNotDestructive(t *testing.T) {
	root, _ := moduleRoot(t)
	issues, err := destructiveMigrationScan(os.DirFS(root), destructiveMigrationApprovals)
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range issues {
		t.Error(issue)
	}
}

type migrationApproval struct {
	path, statement, reason string
}

type migrationApprovalKey struct{ path, fingerprint string }

func migrationApprovalIndex(approvals []migrationApproval) (map[migrationApprovalKey]int, map[migrationApprovalKey]bool, []int, []string) {
	var issues []string
	entries := make(map[migrationApprovalKey]int, len(approvals))
	duplicates := make(map[migrationApprovalKey]bool)
	matches := make([]int, len(approvals))
	for i, approval := range approvals {
		matches[i] = -1 // An invalid entry isn't eligible for stale checking.
		lexer := sqlLexer{path: approval.path, rest: approval.statement, line: 1}
		tokens, err := lexer.lex()
		if err != nil {
			issues = append(issues, fmt.Sprintf("invalid approval: %v", err))
			continue
		}
		parts := tokens.split(';')
		if len(parts[0]) == 0 || len(parts) > 2 || len(parts) == 2 && len(parts[1]) != 0 {
			issues = append(issues, fmt.Sprintf("%s: approval must name one statement", approval.path))
			continue
		}
		key := migrationApprovalKey{approval.path, parts[0].fingerprint()}
		if _, exists := entries[key]; exists {
			duplicates[key] = true
			issues = append(issues, fmt.Sprintf("%s: duplicate approval for %s", approval.path, approval.statement))
			continue
		}
		entries[key] = i
		matches[i] = 0
		if !approval.hasReason() {
			issues = append(issues, fmt.Sprintf("%s: blank reason for approval of %s", approval.path, approval.statement))
		}
	}
	return entries, duplicates, matches, issues
}

func (a migrationApproval) hasReason() bool { return strings.TrimSpace(a.reason) != "" }

func staleMigrationApprovals(approvals []migrationApproval, matches []int) []string {
	var issues []string
	for i, approval := range approvals {
		if matches[i] == 0 {
			issues = append(issues, fmt.Sprintf("%s: stale approval for %s", approval.path, approval.statement))
		}
	}
	return issues
}

func destructiveMigrationScan(tree fs.FS, approvals []destructiveMigrationApproval) ([]string, error) {
	entries, _, matches, issues := migrationApprovalIndex(approvals)
	err := sqlMigrations(tree, func(path string, stmt sqlTokens) error {
		findings, unsupported := destructiveMigrationStatements(path, stmt)
		issues = append(issues, unsupported...)
		if len(findings) == 0 {
			return nil
		}
		i, approved := entries[migrationApprovalKey{path, stmt.fingerprint()}]
		if approved {
			matches[i]++
			if matches[i] > 1 {
				issues = append(issues, sqlIssue(path, stmt[0].line, "approval matches more than one statement"))
			}
		}
		if !approved || matches[i] > 1 || !approvals[i].hasReason() {
			issues = append(issues, findings...)
		}
		return nil
	})
	if err != nil {
		return issues, err
	}
	return append(issues, staleMigrationApprovals(approvals, matches)...), nil
}

func destructiveMigrationStatements(path string, stmt sqlTokens) (findings, unsupported []string) {
	flag := func(line int, form string) {
		findings = append(findings, sqlIssue(path, line, "%s; to request an exception, add the exact migration path and statement with a reason to destructiveMigrationApprovals", form))
	}
	switch {
	case stmt.starts("delete", "from"):
		flag(stmt[0].line, "DELETE FROM")
	case stmt.starts("do"):
		flag(stmt[0].line, "DO block has an opaque body and needs explicit approval")
	case stmt.starts("truncate"):
		flag(stmt[0].line, "TRUNCATE")
	case stmt.starts("drop", "table"):
		flag(stmt[0].line, "DROP TABLE")
	case stmt.starts("drop", "schema"):
		flag(stmt[0].line, "DROP SCHEMA")
	case stmt.starts("drop", "materialized", "view"):
		flag(stmt[0].line, "DROP MATERIALIZED VIEW")
	case stmt.starts("alter", "table"):
		_, actions := stmt[2:].skip("if", "exists").skip("only").table()
		if actions.at(0, '*') {
			actions = actions[1:]
		}
		for _, action := range actions.split(',') {
			if action.starts("drop") && !action.starts("drop", "constraint") {
				flag(action[0].line, "ALTER TABLE DROP COLUMN")
			}
		}
	case stmt.starts("with"):
		// Collect findings through the callback, leaving parser issues separate
		// so an approval cannot suppress an unsupported WITH.
		parserIssues := sqlCTEs(path, stmt, func(part sqlTokens) []string {
			// The walker passes recursive CTE SEARCH/CYCLE clauses through
			// as the main statement; their actual main statement is unparsed.
			if part.starts("search") || part.starts("cycle") {
				unsupported = append(unsupported, sqlIssue(path, part[0].line, "unsupported WITH statement (SEARCH/CYCLE clause)"))
				return nil
			}
			partFindings, partUnsupported := destructiveMigrationStatements(path, part)
			findings = append(findings, partFindings...)
			unsupported = append(unsupported, partUnsupported...)
			return nil
		})
		unsupported = append(unsupported, parserIssues...)
	}
	return findings, unsupported
}

func TestDestructiveMigrationDo(t *testing.T) {
	const original = "\nDO $$ BEGIN NULL; END $$;"
	approval := destructiveMigrationApproval{destructiveFixturePath, original, "Reviewed the procedural body."}
	for _, tc := range []struct {
		name, sql string
		approvals []destructiveMigrationApproval
		want      []string
	}{
		{"unapproved", original, nil, []string{":2: DO block has an opaque body and needs explicit approval"}},
		{"approved", original, []destructiveMigrationApproval{approval}, nil},
		{"edited body", "\nDO $$ BEGIN PERFORM 1; END $$;", []destructiveMigrationApproval{approval}, []string{":2: DO block has an opaque body", "stale approval"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := scanDestructiveFixture(t, destructiveFixture(tc.sql), tc.approvals)
			assertMigrationIssues(t, issues, tc.want...)
			if tc.name == "unapproved" {
				assertMigrationFinding(t, issues, destructiveFixturePath+tc.want[0])
			}
		})
	}
}

const destructiveFixturePath = "db/migrations/000036_fixture.up.sql"

func destructiveFixture(sql string) fstest.MapFS {
	return fstest.MapFS{destructiveFixturePath: {Data: []byte(sql)}}
}

func scanDestructiveFixture(t *testing.T, tree fs.FS, approvals []destructiveMigrationApproval) []string {
	t.Helper()
	issues, err := destructiveMigrationScan(tree, approvals)
	if err != nil {
		t.Fatal(err)
	}
	return issues
}

func assertMigrationIssues(t *testing.T, issues []string, want ...string) {
	t.Helper()
	if len(issues) != len(want) {
		t.Fatalf("issues = %v; want %v", issues, want)
	}
	for i, fragment := range want {
		if !strings.Contains(issues[i], fragment) {
			t.Errorf("issue %d = %q; want it to contain %q", i, issues[i], fragment)
		}
	}
}

func TestDestructiveMigrationApproval(t *testing.T) {
	const statement = "WITH picked AS (SELECT id FROM things) DELETE FROM things WHERE id IN (SELECT id FROM picked);"
	const migration = "-- Formatting and unquoted case do not change the approval.\nwith PICKED as ( select ID from things )\ndelete /* retained reason */ from THINGS where id in ( select id from picked );"
	assertMigrationIssues(t, scanDestructiveFixture(t, destructiveFixture(migration), []destructiveMigrationApproval{
		{destructiveFixturePath, statement, "Remove rows selected by the retirement policy."},
	}))
}

func TestDestructiveMigrationInvalidApprovals(t *testing.T) {
	const original = "DELETE FROM things WHERE id = 1;"
	const moved = "db/migrations/000037_moved.up.sql"
	approval := destructiveMigrationApproval{destructiveFixturePath, original, "Remove the retired row."}
	for _, tc := range []struct {
		name, path, sql string
		approvals       []destructiveMigrationApproval
		want            []string
	}{
		{"blank", destructiveFixturePath, original, []destructiveMigrationApproval{{destructiveFixturePath, original, " \t\n"}}, []string{"blank reason", ":1: DELETE FROM"}},
		{"duplicate", destructiveFixturePath, original, []destructiveMigrationApproval{approval, {destructiveFixturePath, "delete from THINGS where id=1;", "Another reason."}}, []string{"duplicate approval"}},
		{"stale", destructiveFixturePath, "SELECT 1;", []destructiveMigrationApproval{approval}, []string{"stale approval"}},
		{"changed", destructiveFixturePath, "DELETE FROM things WHERE id = 2;", []destructiveMigrationApproval{approval}, []string{destructiveFixturePath + ":1: DELETE FROM", "stale approval"}},
		{"moved", moved, original, []destructiveMigrationApproval{approval}, []string{moved + ":1: DELETE FROM", destructiveFixturePath + ": stale approval"}},
		{"repeated", destructiveFixturePath, original + "\n" + original, []destructiveMigrationApproval{approval}, []string{":2: approval matches more than one statement", ":2: DELETE FROM"}},
		{"multiple statements in approval", destructiveFixturePath, original, []destructiveMigrationApproval{{destructiveFixturePath, original + " SELECT 1;", "Too broad."}}, []string{"approval must name one statement", ":1: DELETE FROM"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := fstest.MapFS{tc.path: {Data: []byte(tc.sql)}}
			assertMigrationIssues(t, scanDestructiveFixture(t, tree, tc.approvals), tc.want...)
		})
	}
}

func TestDestructiveMigrationScanErrors(t *testing.T) {
	for _, tc := range []struct{ name, path, sql, diagnostic string }{
		{"invalid version", "db/migrations/bad_fixture.up.sql", "SELECT 1;", ":1: unrecognized migration version"},
		{"escape quote", destructiveFixturePath, "SELECT 1;\nSELECT E'hello';", ":2: unsupported SQL escape or Unicode quote"},
		{"unicode quote", destructiveFixturePath, `SELECT U&"hello";`, ":1: unsupported SQL escape or Unicode quote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := fstest.MapFS{tc.path: {Data: []byte(tc.sql)}}
			_, err := destructiveMigrationScan(tree, nil)
			if err == nil || !strings.Contains(err.Error(), tc.path+tc.diagnostic) {
				t.Fatalf("scan error = %v; want %s", err, tc.path+tc.diagnostic)
			}
		})
	}
}

func TestDestructiveMigrationSafeSQL(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"drop constraint", "ALTER TABLE things DROP CONSTRAINT old_check;"},
		{"drop default", "ALTER TABLE things ALTER COLUMN active DROP DEFAULT;"},
		{"drop not null", "ALTER TABLE things ALTER COLUMN active DROP NOT NULL;"},
		{"foreign keys", "CREATE TABLE things (a int REFERENCES parents ON DELETE CASCADE, b int REFERENCES parents ON DELETE SET NULL);"},
		{"comments", "-- DROP TABLE things;\n/* TRUNCATE things; /* nested */ DELETE FROM things; */ SELECT 1;"},
		{"string literals", "INSERT INTO messages (body) VALUES ('DROP SCHEMA private;'), ($message$DELETE FROM things;$message$);"},
		{"stored function body", "CREATE FUNCTION retire() RETURNS void LANGUAGE sql AS $$ DELETE FROM things; $$;"},
		{"read-only WITH", "WITH a AS (SELECT 'DELETE FROM things'), b AS (SELECT * FROM a) SELECT * FROM b;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertMigrationIssues(t, scanDestructiveFixture(t, destructiveFixture(tc.sql), nil))
		})
	}
	t.Run("down only", func(t *testing.T) {
		tree := fstest.MapFS{"db/migrations/000036_fixture.down.sql": {Data: []byte("DROP TABLE things;")}}
		assertMigrationIssues(t, scanDestructiveFixture(t, tree, nil))
	})
}

func TestDestructiveMigrationForms(t *testing.T) {
	for _, tc := range []struct {
		name, sql, form string
		line            int
	}{
		{"delete", "-- remove rows\nDELETE\nFROM things;", "DELETE FROM", 2},
		{"truncate", "\nTRUNCATE things;", "TRUNCATE", 2},
		{"drop table", "\nDROP TABLE IF EXISTS things;", "DROP TABLE", 2},
		{"drop schema", "\nDROP SCHEMA private CASCADE;", "DROP SCHEMA", 2},
		{"drop materialized view", "\nDROP MATERIALIZED VIEW things;", "DROP MATERIALIZED VIEW", 2},
		{"drop column", "ALTER TABLE things\nDROP COLUMN old;", "ALTER TABLE DROP COLUMN", 2},
		{"implicit drop column", `ALTER TABLE IF EXISTS ONLY public."Things"` + "\nDROP IF EXISTS old;", "ALTER TABLE DROP COLUMN", 2},
		{"later alter action", "ALTER TABLE public.things * ADD COLUMN x numeric(4, 2),\n DROP CONSTRAINT old_check,\n DROP COLUMN old;", "ALTER TABLE DROP COLUMN", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := scanDestructiveFixture(t, destructiveFixture(tc.sql), nil)
			want := fmt.Sprintf("%s:%d: %s", destructiveFixturePath, tc.line, tc.form)
			assertMigrationFinding(t, issues, want)
		})
	}
}

func assertMigrationFinding(t *testing.T, issues []string, want string) {
	t.Helper()
	if len(issues) != 1 || !strings.HasPrefix(issues[0], want) || !strings.Contains(issues[0], "request an exception") || !strings.Contains(issues[0], "destructiveMigrationApprovals") {
		t.Fatalf("issues = %v; want %s with approval guidance", issues, want)
	}
}

func TestDestructiveMigrationUnsupportedWithCannotBeApproved(t *testing.T) {
	const statement = "WITH a AS (\nDELETE FROM things RETURNING id),\n b AS () SELECT * FROM a;"
	issues := scanDestructiveFixture(t, destructiveFixture(statement), []destructiveMigrationApproval{
		{destructiveFixturePath, statement, "Review of the DELETE does not approve a parser failure."},
	})
	assertMigrationIssues(t, issues, destructiveFixturePath+":1: unsupported WITH statement")
}

func TestDestructiveMigrationWith(t *testing.T) {
	for _, tc := range []struct {
		name, sql, diagnostic string
		line                  int
		approvable            bool
	}{
		{"later arm", "WITH a AS (SELECT 1),\n b AS (\n DELETE FROM things RETURNING id\n) SELECT * FROM b;", "DELETE FROM", 3, true},
		{"main statement", "WITH a AS (SELECT 1)\nDELETE FROM things;", "DELETE FROM", 2, true},
		{"nested WITH", "WITH a AS (WITH b AS (SELECT 1)\nDELETE FROM things RETURNING id) SELECT * FROM a;", "DELETE FROM", 2, true},
		{"unsupported", "\nWITH a MATERIALIZED (SELECT 1) SELECT * FROM a;", "unsupported WITH statement", 2, false},
		{"recursive search", "WITH RECURSIVE a(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM a WHERE n<5)\nSEARCH DEPTH FIRST BY n SET ord DELETE FROM things;", "unsupported WITH statement", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := scanDestructiveFixture(t, destructiveFixture(tc.sql), nil)
			want := fmt.Sprintf("%s:%d: %s", destructiveFixturePath, tc.line, tc.diagnostic)
			if tc.approvable {
				assertMigrationFinding(t, issues, want)
			} else if len(issues) != 1 || !strings.HasPrefix(issues[0], want) {
				t.Fatalf("issues = %v; want %s", issues, want)
			}
		})
	}
}
