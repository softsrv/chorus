//go:build integration

package app_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestIntegration_HouseholdCalendarRefusalsMigration proves migration 000030
// on a scratch schema migrated to 000029: a selection that exists before it is
// unchanged by it; the database then refuses a cause outside
// (calendar_forbidden, calendar_not_found), an owner other than
// family_calendar_setter, a row with only some of the three columns set and a
// credential that is not 32 bytes; the selection is removed by its household
// and by its setter's connection (ON DELETE CASCADE, migration 000007), which
// is what removes a refusal with them; and the down restores the schema it
// had before.
func TestIntegration_HouseholdCalendarRefusalsMigration(t *testing.T) {
	admin := testDB(t)
	pairs := loadMigrationPairs(t)
	idx := slices.IndexFunc(pairs, func(p migrationPair) bool { return p.version == 30 })
	if idx < 0 || pairs[idx].name != "000030_household_calendar_refusals" {
		t.Fatal("expected the household calendar refusals migration at version 30")
	}
	p := pairs[idx]
	pool := scratchSchema(t, admin, scratchSchemaPrefix+"calendar_selection_refusals")
	applyUps(t, pool, pairs[:idx])
	beforeSchema := snapshotSchema(t, pool, scratchSchemaPrefix+"calendar_selection_refusals")

	const (
		userID = "00000000-0000-0000-0000-000000000041"
		hhID   = "00000000-0000-0000-0000-000000000051"
		hh2ID  = "00000000-0000-0000-0000-000000000052"
	)
	execMigration(t, pool, "seed a selection", `
		INSERT INTO users (id, email, display_name) VALUES ('`+userID+`', 'sel30@example.test', 'Setter');
		INSERT INTO households (id, name) VALUES ('`+hhID+`', 'One'), ('`+hh2ID+`', 'Two');
		INSERT INTO household_members (household_id, user_id, role) VALUES ('`+hhID+`', '`+userID+`', 'admin'), ('`+hh2ID+`', '`+userID+`', 'admin');
		INSERT INTO google_calendar_connections (id, user_id, access_token_enc, refresh_token_enc, access_level)
			VALUES ('00000000-0000-0000-0000-000000000061', '`+userID+`', decode('a1', 'hex'), decode('b2', 'hex'), 'read_write');
		INSERT INTO household_calendars (id, household_id, set_by, calendar_id, calendar_name) VALUES
			('00000000-0000-0000-0000-000000000071', '`+hhID+`', '`+userID+`', 'cal-a', 'A'),
			('00000000-0000-0000-0000-000000000072', '`+hh2ID+`', '`+userID+`', 'cal-b', 'B');`)

	ctx := t.Context()
	rows := func(t *testing.T) string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(c) ORDER BY id)::text FROM household_calendars c`).Scan(&out); err != nil {
			t.Fatalf("snapshot selections: %v", err)
		}
		return out
	}
	preRows := rows(t)
	execMigration(t, pool, "up "+p.name, p.up)
	var withNulls string
	if err := pool.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(c) - 'refusal_cause' - 'refusal_owner' - 'refusal_credential' ORDER BY id)::text FROM household_calendars c`).Scan(&withNulls); err != nil {
		t.Fatalf("snapshot selections after up: %v", err)
	}
	if withNulls != preRows {
		t.Fatal("migration 000030 changed a selection that existed before it")
	}
	var refused int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM household_calendars WHERE refusal_cause IS NOT NULL OR refusal_owner IS NOT NULL OR refusal_credential IS NOT NULL`).Scan(&refused); err != nil || refused != 0 {
		t.Fatalf("selections with a refusal after up = %d (%v), want none", refused, err)
	}
	preRows = rows(t)

	// No lock-taking function: recording and clearing are plain guarded
	// UPDATEs in the queries, so nothing in the schema can wait on a selection
	// lock without a deadline.
	var fns int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = current_schema() AND p.proname LIKE '%household_calendar_refusal%'`).Scan(&fns); err != nil || fns != 0 {
		t.Fatalf("household calendar refusal functions after up = %d (%v), want none", fns, err)
	}

	fp := make([]byte, 32)
	for _, tc := range []struct {
		name       string
		constraint string
		cause      any
		owner      any
		cred       any
	}{
		{"free text cause", "household_calendars_refusal_cause_check", "Google said no", "family_calendar_setter", fp},
		{"member cause", "household_calendars_refusal_cause_check", "token_unauthorized", "family_calendar_setter", fp},
		{"blank cause", "household_calendars_refusal_cause_check", "", "family_calendar_setter", fp},
		{"member owner", "household_calendars_refusal_owner_check", "calendar_not_found", "connection_owner", fp},
		{"only a cause", "household_calendars_refusal_together_check", "calendar_forbidden", nil, nil},
		{"only an owner", "household_calendars_refusal_together_check", nil, "family_calendar_setter", nil},
		{"only a credential", "household_calendars_refusal_together_check", nil, nil, fp},
		{"cause and owner without a credential", "household_calendars_refusal_together_check", "calendar_forbidden", "family_calendar_setter", nil},
		{"short credential", "household_calendars_refusal_credential_check", "calendar_forbidden", "family_calendar_setter", fp[:31]},
		{"long credential", "household_calendars_refusal_credential_check", "calendar_forbidden", "family_calendar_setter", append(slices.Clone(fp), 0)},
		{"empty credential", "household_calendars_refusal_credential_check", "calendar_forbidden", "family_calendar_setter", []byte{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := pool.Exec(ctx, `UPDATE household_calendars SET refusal_cause = $1, refusal_owner = $2, refusal_credential = $3 WHERE id = '00000000-0000-0000-0000-000000000071'`,
				tc.cause, tc.owner, tc.cred)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != tc.constraint {
				t.Fatalf("want rejection by %s, got %v", tc.constraint, err)
			}
			if got := rows(t); got != preRows {
				t.Error("a rejected write changed a selection")
			}
		})
	}

	for _, cause := range []string{"calendar_forbidden", "calendar_not_found"} {
		if _, err := pool.Exec(ctx, `UPDATE household_calendars SET refusal_cause = $1, refusal_owner = 'family_calendar_setter', refusal_credential = $2 WHERE id = '00000000-0000-0000-0000-000000000071'`, cause, fp); err != nil {
			t.Errorf("a refusal %s was refused: %v", cause, err)
		}
	}

	// Cascades: a refusal on each selection goes with its household, and with
	// the setter's connection; nothing else needs to delete it.
	if _, err := pool.Exec(ctx, `UPDATE household_calendars SET refusal_cause = 'calendar_not_found', refusal_owner = 'family_calendar_setter', refusal_credential = $1`, fp); err != nil {
		t.Fatalf("seed refusals: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM households WHERE id = $1`, hh2ID); err != nil {
		t.Fatalf("delete household: %v", err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM household_calendars`).Scan(&left); err != nil || left != 1 {
		t.Fatalf("selections after deleting a household = %d (%v), want the other one", left, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM google_calendar_connections WHERE user_id = $1`, userID); err != nil {
		t.Fatalf("delete connection: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM household_calendars`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("selections after the setter's connection was deleted = %d (%v), want none", left, err)
	}

	execMigration(t, pool, "down "+p.name, p.down)
	if got := snapshotSchema(t, pool, scratchSchemaPrefix+"calendar_selection_refusals"); !slices.Equal(beforeSchema, got) {
		t.Errorf("down did not restore the schema it had before up:%s", diffSnapshots(beforeSchema, got))
	}
}
