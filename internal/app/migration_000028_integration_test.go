//go:build integration

package app_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestIntegration_GoogleCalendarFailureCauseMigrationKeepsRows proves that
// connections that exist before 000028 survive it: in a scratch schema
// migrated to version 27, one healthy and one broken = true row are seeded,
// the real 000028 up is applied, and both rows are still there with their
// broken flags and tokens unchanged and NULL failure_cause and failure_actor.
func TestIntegration_GoogleCalendarFailureCauseMigrationKeepsRows(t *testing.T) {
	admin := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pairs := loadMigrationPairs(t)

	idx := -1
	for i, p := range pairs {
		if p.version == 28 {
			idx = i
			break
		}
	}
	if idx == -1 {
		t.Fatal("migration 000028 not found in migration pairs")
	}
	if pairs[idx].name != "000028_google_calendar_failure_cause" {
		t.Fatalf("version 28 is %s, want 000028_google_calendar_failure_cause", pairs[idx].name)
	}

	pool := scratchSchema(t, admin, scratchSchemaPrefix+"v000028_rows")
	applyUps(t, pool, pairs[:idx])

	type seed struct {
		id, userID uuid.UUID
		email      string
		access     []byte
		refresh    []byte
		broken     bool
		expiry     time.Time
	}
	seeds := []seed{
		{id: uuid.New(), userID: uuid.New(), email: "mig28-healthy@example.com", access: []byte("healthy-access-ct"), refresh: []byte("healthy-refresh-ct"), broken: false, expiry: time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)},
		{id: uuid.New(), userID: uuid.New(), email: "mig28-broken@example.com", access: []byte("broken-access-ct"), refresh: []byte("broken-refresh-ct"), broken: true, expiry: time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)},
	}
	for _, s := range seeds {
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, email, password_hash, display_name, email_verified)
			VALUES ($1, $2, 'hash', 'Mig28 User', true)`, s.userID, s.email); err != nil {
			t.Fatalf("seed user %s: %v", s.email, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO google_calendar_connections
				(id, user_id, access_token_enc, refresh_token_enc, token_expiry, access_level, broken)
			VALUES ($1, $2, $3, $4, $5, 'read_write', $6)`,
			s.id, s.userID, s.access, s.refresh, s.expiry, s.broken); err != nil {
			t.Fatalf("seed connection %s: %v", s.email, err)
		}
	}

	// The columns must not exist before 000028, so the check below can fail.
	var cols int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'google_calendar_connections'
		AND column_name IN ('failure_cause', 'failure_actor', 'failure_calendar_id')`).Scan(&cols); err != nil {
		t.Fatalf("count columns before: %v", err)
	}
	if cols != 0 {
		t.Fatalf("failure columns exist before 000028 (%d), the fixture is not a pre-migration schema", cols)
	}

	execMigration(t, pool, "up "+pairs[idx].name, pairs[idx].up)

	var total int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM google_calendar_connections`).Scan(&total); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if total != len(seeds) {
		t.Fatalf("rows after 000028 = %d, want %d", total, len(seeds))
	}
	for _, s := range seeds {
		var (
			broken           bool
			access, refresh  []byte
			expiry           time.Time
			level            string
			cause, actor     *string
			causeIs, actorIs bool
		)
		if err := pool.QueryRow(ctx, `
			SELECT broken, access_token_enc, refresh_token_enc, token_expiry, access_level,
			       failure_cause, failure_actor, failure_cause IS NULL, failure_actor IS NULL
			FROM google_calendar_connections WHERE id = $1 AND user_id = $2`, s.id, s.userID).
			Scan(&broken, &access, &refresh, &expiry, &level, &cause, &actor, &causeIs, &actorIs); err != nil {
			t.Fatalf("read %s after 000028: %v", s.email, err)
		}
		if broken != s.broken {
			t.Errorf("%s: broken = %v, want %v", s.email, broken, s.broken)
		}
		if !bytes.Equal(access, s.access) || !bytes.Equal(refresh, s.refresh) {
			t.Errorf("%s: tokens changed by 000028", s.email)
		}
		if !expiry.Equal(s.expiry) || level != "read_write" {
			t.Errorf("%s: expiry %v level %q changed by 000028", s.email, expiry, level)
		}
		if cause != nil || actor != nil || !causeIs || !actorIs {
			t.Errorf("%s: failure_cause/failure_actor = %v/%v, want NULL on a pre-existing row", s.email, cause, actor)
		}
	}

	// The down on populated rows: record a failure on the broken row, then
	// roll 000028 back. Both rows survive with their flags and tokens.
	if _, err := pool.Exec(ctx, `UPDATE google_calendar_connections
		SET failure_cause = 'invalid_grant', failure_actor = 'connecting_member' WHERE id = $1`, seeds[1].id); err != nil {
		t.Fatalf("record failure before down: %v", err)
	}
	execMigration(t, pool, "down "+pairs[idx].name, pairs[idx].down)
	for _, s := range seeds {
		var broken bool
		var access []byte
		if err := pool.QueryRow(ctx, `SELECT broken, access_token_enc FROM google_calendar_connections WHERE id = $1`, s.id).
			Scan(&broken, &access); err != nil {
			t.Fatalf("read %s after 000028 down: %v", s.email, err)
		}
		if broken != s.broken || !bytes.Equal(access, s.access) {
			t.Errorf("%s: after down broken=%v tokens equal=%v, want unchanged", s.email, broken, bytes.Equal(access, s.access))
		}
	}
}
