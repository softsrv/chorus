//go:build systest

package systest

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// migrateDeadline bounds one `app migrate` run on an empty database.
const migrateDeadline = 2 * time.Minute

// TestSystem_MigrateCommand runs `app migrate` (what the deploy's
// chorus-migrate job runs) against an empty database: it applies every
// migration, a second run changes nothing, and the server then works on the
// result. A run without DATABASE_URL fails without serving.
func TestSystem_MigrateCommand(t *testing.T) {
	t.Run("empty database to latest, then a no-op", func(t *testing.T) {
		dbURL := emptyDatabase(t)
		latest := latestMigrationVersion(t)

		first := runMigrateCommand(t, map[string]string{"DATABASE_URL": dbURL})
		if !strings.Contains(first, "migrate applied") {
			t.Errorf("first run did not report applying migrations; output:\n%s", first)
		}
		if v, dirty := schemaVersion(t, dbURL); v != latest || dirty {
			t.Fatalf("schema version = %d (dirty %v), want %d clean", v, dirty, latest)
		}

		second := runMigrateCommand(t, map[string]string{"DATABASE_URL": dbURL})
		if !strings.Contains(second, "migrate up to date") {
			t.Errorf("second run did not report up to date; output:\n%s", second)
		}
		if v, dirty := schemaVersion(t, dbURL); v != latest || dirty {
			t.Fatalf("after second run schema version = %d (dirty %v), want %d clean", v, dirty, latest)
		}

		app := startApp(t, appOpts{Env: map[string]string{"DATABASE_URL": dbURL}})
		app.signUp(t, uniqueEmail(t))
		if n := countUsers(t, dbURL); n != 1 {
			t.Errorf("users after sign-up on the migrated database = %d, want 1", n)
		}
	})

	t.Run("missing DATABASE_URL fails", func(t *testing.T) {
		app := startApp(t, appOpts{Env: map[string]string{"DATABASE_URL": ""}, NoWait: true, Args: []string{"migrate"}})
		code, err := app.Wait(migrateDeadline)
		if err != nil {
			t.Fatal(err)
		}
		if code == 0 {
			t.Fatalf("migrate without DATABASE_URL exited 0; output:\n%s", app.Output())
		}
		if !strings.Contains(app.Output(), "DATABASE_URL is not set") {
			t.Errorf("output does not name DATABASE_URL:\n%s", app.Output())
		}
	})
}

// runMigrateCommand runs `app migrate` with env layered over startApp's base
// environment, requires exit code 0, and returns its output.
func runMigrateCommand(t *testing.T, env map[string]string) string {
	t.Helper()
	app := startApp(t, appOpts{Env: env, NoWait: true, Args: []string{"migrate"}})
	code, err := app.Wait(migrateDeadline)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("app migrate exited %d; output:\n%s", code, app.Output())
	}
	return app.Output()
}

// latestMigrationVersion is the highest NNNNNN prefix in db/migrations.
func latestMigrationVersion(t *testing.T) int64 {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "db", "migrations", "*.up.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("list migrations: %v (%d files)", err, len(files))
	}
	var latest int64
	for _, f := range files {
		prefix, _, _ := strings.Cut(filepath.Base(f), "_")
		v, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			t.Fatalf("migration %s: %v", f, err)
		}
		latest = max(latest, v)
	}
	return latest
}

// schemaVersion reads golang-migrate's schema_migrations row.
func schemaVersion(t *testing.T, dbURL string) (int64, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), dbAdminTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("schema version: connect: %v", err)
	}
	defer conn.Close(context.Background())
	var v int64
	var dirty bool
	if err := conn.QueryRow(ctx, "SELECT version, dirty FROM schema_migrations").Scan(&v, &dirty); err != nil {
		t.Fatalf("schema version: %v", err)
	}
	return v, dirty
}
