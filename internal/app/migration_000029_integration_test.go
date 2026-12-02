//go:build integration

package app_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestIntegration_GoogleCalendarMemberRefusalsMigration proves migration
// 000029 on a scratch schema migrated to 000028: rows that exist before it,
// legacy_unknown ones included, are unchanged by it; the CHECK then accepts
// the two member-refusal causes and nothing else (no free text, no setter
// owner, never half a pair), and a healthy row never keeps a cause; and the
// down rewrites a row with a new cause to legacy_unknown and restores the
// schema it had before.
func TestIntegration_GoogleCalendarMemberRefusalsMigration(t *testing.T) {
	admin := testDB(t)
	pairs := loadMigrationPairs(t)
	idx := slices.IndexFunc(pairs, func(p migrationPair) bool { return p.version == 29 })
	if idx < 0 || pairs[idx].name != "000029_google_calendar_member_refusals" {
		t.Fatal("expected the Calendar member refusals migration at version 29")
	}
	p := pairs[idx]
	schema := scratchSchemaPrefix + "calendar_refusals"
	pool := scratchSchema(t, admin, schema)
	applyUps(t, pool, pairs[:idx])
	beforeSchema := snapshotSchema(t, pool, schema)

	const (
		healthyID = "00000000-0000-0000-0000-000000000021"
		legacyID  = "00000000-0000-0000-0000-000000000022"
		grantID   = "00000000-0000-0000-0000-000000000023"
	)
	execMigration(t, pool, "seed 000028 Calendar rows", `
		INSERT INTO users (id, email, display_name) VALUES
			('00000000-0000-0000-0000-000000000031', 'healthy29@example.test', 'Healthy'),
			('00000000-0000-0000-0000-000000000032', 'legacy29@example.test', 'Legacy'),
			('00000000-0000-0000-0000-000000000033', 'grant29@example.test', 'Grant');
		INSERT INTO google_calendar_connections
			(id, user_id, access_token_enc, refresh_token_enc, token_expiry, access_level, broken, broken_cause, broken_owner)
		VALUES
			('`+healthyID+`', '00000000-0000-0000-0000-000000000031', decode('a1', 'hex'), decode('b2', 'hex'),
			 '2030-01-01T00:00:00Z', 'read_only', false, NULL, NULL),
			('`+legacyID+`', '00000000-0000-0000-0000-000000000032', decode('c3', 'hex'), decode('d4', 'hex'),
			 NULL, 'read_write', true, 'legacy_unknown', 'connection_owner'),
			('`+grantID+`', '00000000-0000-0000-0000-000000000033', decode('e5', 'hex'), decode('f6', 'hex'),
			 NULL, 'read_write', true, 'refresh_grant_rejected', 'connection_owner');`)

	ctx := t.Context()
	rows := func(t *testing.T) string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(c) ORDER BY id)::text FROM google_calendar_connections c`).Scan(&out); err != nil {
			t.Fatalf("snapshot Calendar rows: %v", err)
		}
		return out
	}
	metadata := func(t *testing.T, id string) (cause, owner *string, broken bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT broken_cause, broken_owner, broken FROM google_calendar_connections WHERE id = $1`, id).
			Scan(&cause, &owner, &broken); err != nil {
			t.Fatalf("read Calendar metadata: %v", err)
		}
		return cause, owner, broken
	}
	str := func(s *string) string {
		if s == nil {
			return "<null>"
		}
		return *s
	}
	preRows := rows(t)

	execMigration(t, pool, "up "+p.name, p.up)
	if got := rows(t); got != preRows {
		t.Fatal("migration 000029 changed rows that existed before it")
	}
	if c, o, b := metadata(t, legacyID); str(c) != "legacy_unknown" || str(o) != "connection_owner" || !b {
		t.Errorf("legacy row reads %s/%s broken=%v, want legacy_unknown/connection_owner broken=true", str(c), str(o), b)
	}

	const check = "google_calendar_connections_broken_metadata_check"
	for _, tc := range []struct {
		name         string
		id           string
		broken       bool
		cause, owner any
	}{
		{"free text cause", healthyID, true, "invalid_grant from Google: token revoked", "connection_owner"},
		{"setter cause", healthyID, true, "calendar_not_found", "connection_owner"},
		{"setter owner", healthyID, true, "token_unauthorized", "family_calendar_setter"},
		{"only a cause", healthyID, true, "calendar_list_refused", nil},
		{"only an owner", healthyID, true, nil, "connection_owner"},
		{"blank cause", healthyID, true, "", "connection_owner"},
		{"widening a broken row to free text", grantID, true, "forbidden", "connection_owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each Exec is its own transaction, so a rejected write leaves
			// the following reads and cases unaffected.
			_, err := pool.Exec(ctx, `UPDATE google_calendar_connections
				SET broken = $2, broken_cause = $3, broken_owner = $4 WHERE id = $1`, tc.id, tc.broken, tc.cause, tc.owner)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != check {
				t.Fatalf("want rejection by %s, got %v", check, err)
			}
			if got := rows(t); got != preRows {
				t.Error("a rejected write changed Calendar rows")
			}
		})
	}

	for _, cause := range []string{"token_unauthorized", "calendar_list_refused"} {
		t.Run("accepts "+cause, func(t *testing.T) {
			if _, err := pool.Exec(ctx, `UPDATE google_calendar_connections
				SET broken = true, broken_cause = $2, broken_owner = 'connection_owner' WHERE id = $1`, healthyID, cause); err != nil {
				t.Fatalf("a broken connection with cause %s was refused: %v", cause, err)
			}
			if c, o, b := metadata(t, healthyID); str(c) != cause || str(o) != "connection_owner" || !b {
				t.Errorf("row reads %s/%s broken=%v, want %s/connection_owner broken=true", str(c), str(o), b, cause)
			}
			// A healthy row never keeps a cause: the trigger clears one set
			// with broken = false.
			if _, err := pool.Exec(ctx, `UPDATE google_calendar_connections
				SET broken = false, broken_cause = $2, broken_owner = 'connection_owner' WHERE id = $1`, healthyID, cause); err != nil {
				t.Fatalf("healthy update: %v", err)
			}
			if c, o, b := metadata(t, healthyID); c != nil || o != nil || b {
				t.Errorf("healthy row kept %s/%s broken=%v, want no cause and no owner", str(c), str(o), b)
			}
		})
	}

	// Leave one row per new cause, then roll back: both stay broken and read as
	// legacy_unknown; a row with a cause that predates 000029 is unchanged.
	execMigration(t, pool, "seed rows with the new causes", `
		UPDATE google_calendar_connections SET broken = true, broken_cause = 'token_unauthorized', broken_owner = 'connection_owner'
			WHERE id = '`+healthyID+`';`)
	execMigration(t, pool, "seed a calendar_list_refused row", `
		INSERT INTO users (id, email, display_name) VALUES ('00000000-0000-0000-0000-000000000034', 'list29@example.test', 'List');
		INSERT INTO google_calendar_connections
			(id, user_id, access_token_enc, refresh_token_enc, access_level, broken, broken_cause, broken_owner)
		VALUES ('00000000-0000-0000-0000-000000000024', '00000000-0000-0000-0000-000000000034',
			decode('17', 'hex'), decode('28', 'hex'), 'read_write', true, 'calendar_list_refused', 'connection_owner');`)
	execMigration(t, pool, "down "+p.name, p.down)
	for _, id := range []string{healthyID, "00000000-0000-0000-0000-000000000024"} {
		if c, o, b := metadata(t, id); str(c) != "legacy_unknown" || str(o) != "connection_owner" || !b {
			t.Errorf("row %s after down reads %s/%s broken=%v, want legacy_unknown/connection_owner broken=true", id, str(c), str(o), b)
		}
	}
	if c, _, _ := metadata(t, grantID); str(c) != "refresh_grant_rejected" {
		t.Errorf("down changed a row with a cause that predates 000029: %s", str(c))
	}
	// The restore is checked on the schema, not on the rows we just added.
	if _, err := pool.Exec(ctx, `DELETE FROM google_calendar_connections WHERE id = '00000000-0000-0000-0000-000000000024'`); err != nil {
		t.Fatalf("remove extra row: %v", err)
	}
	if got := snapshotSchema(t, pool, schema); !slices.Equal(beforeSchema, got) {
		t.Errorf("down did not restore the schema it had before up:%s", diffSnapshots(beforeSchema, got))
	}
}
