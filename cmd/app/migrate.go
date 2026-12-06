package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"

	"github.com/golang-migrate/migrate/v4"
	pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/softsrv/chorus/db/migrations"
)

// migrateCommand is the first argument that runs the migrations instead of
// the server: `app migrate`. The deploy runs it as the Cloud Run job
// chorus-migrate before it rolls out a new revision (see README "Deploying").
const migrateCommand = "migrate"

// runMigrate applies every embedded up migration not yet applied to
// DATABASE_URL and returns the process exit code. It reads its settings the
// way the server does (process environment over ENV_FILE or ./.env) but needs
// only DATABASE_URL, plus APP_ENV for the log format. It never migrates down.
func runMigrate(ctx context.Context, lookupenv func(string) (string, bool), logOut io.Writer) int {
	getenv, err := withEnvFile(lookupenv)
	if err != nil {
		setupLogger("development", logOut)
		slog.LogAttrs(ctx, slog.LevelError, "migrate configuration error", slog.Any("error", err))
		return 1
	}
	env := getenv("APP_ENV")
	if env == "" {
		env = "development"
	}
	setupLogger(env, logOut)

	databaseURL := getenv("DATABASE_URL")
	if databaseURL == "" {
		slog.LogAttrs(ctx, slog.LevelError, "migrate configuration error", slog.String("error", "required environment variable DATABASE_URL is not set"))
		return 1
	}

	result, err := migrateUp(databaseURL, migrations.FS)
	if err != nil {
		attrs := []slog.Attr{slog.Any("error", err)}
		var dirty migrate.ErrDirty
		if errors.As(err, &dirty) {
			// A failed migration leaves its version marked dirty and every
			// later run refuses to continue until someone repairs the schema
			// and clears the mark by hand (migrate force <version>).
			attrs = append(attrs, slog.Int("dirty_version", dirty.Version))
		}
		slog.LogAttrs(ctx, slog.LevelError, "migrate failed", attrs...)
		return 1
	}
	if result.from == result.to {
		slog.LogAttrs(ctx, slog.LevelInfo, "migrate up to date", slog.Uint64("version", uint64(result.to)))
	} else {
		slog.LogAttrs(ctx, slog.LevelInfo, "migrate applied",
			slog.Uint64("from_version", uint64(result.from)),
			slog.Uint64("to_version", uint64(result.to)),
		)
	}
	return 0
}

// migrateResult is the schema version before and after a migrateUp; 0 means
// no migration had been applied.
type migrateResult struct {
	from, to uint
}

// migrateUp applies the up migrations in files (NNNNNN_name.up.sql at its
// root) to the database at databaseURL with golang-migrate, the same library
// as the pinned migrate CLI the Makefile and CI use, so both share the
// schema_migrations table and its advisory lock: two concurrent runs apply
// each migration once.
func migrateUp(databaseURL string, files fs.FS) (result migrateResult, err error) {
	source, err := iofs.New(files, ".")
	if err != nil {
		return result, fmt.Errorf("read migrations: %w", err)
	}
	connConfig, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return result, fmt.Errorf("parse database url: %w", err)
	}
	driver, err := pgxmigrate.WithInstance(stdlib.OpenDB(*connConfig), &pgxmigrate.Config{})
	if err != nil {
		return result, fmt.Errorf("connect to database: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", source, "pgx5", driver)
	if err != nil {
		return result, fmt.Errorf("start migrate: %w", err)
	}
	defer func() {
		sourceErr, dbErr := m.Close()
		if closeErr := errors.Join(sourceErr, dbErr); closeErr != nil && err == nil {
			err = fmt.Errorf("close migrate: %w", closeErr)
		}
	}()

	if result.from, err = version(m); err != nil {
		return result, err
	}
	if err = m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return result, fmt.Errorf("migrate up from version %d: %w", result.from, err)
	}
	result.to, err = version(m)
	return result, err
}

// version is the applied schema version, 0 when none has been applied. A
// dirty version is returned as migrate.ErrDirty, the error Up gives for it.
func version(m *migrate.Migrate) (uint, error) {
	v, dirty, err := m.Version()
	switch {
	case errors.Is(err, migrate.ErrNilVersion):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read schema version: %w", err)
	case dirty:
		return v, migrate.ErrDirty{Version: int(v)}
	}
	return v, nil
}
