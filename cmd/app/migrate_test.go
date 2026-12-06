package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4/source/iofs"

	"github.com/softsrv/chorus/db/migrations"
)

func TestRunMigrate_RequiresDatabaseURL(t *testing.T) {
	path := writeEnvFile(t, t.TempDir(), "APP_ENV=production\n")
	var out bytes.Buffer
	code := runMigrate(context.Background(), fakeLookup(map[string]string{"ENV_FILE": path}), &out)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(out.String(), "DATABASE_URL is not set") {
		t.Errorf("output does not name DATABASE_URL:\n%s", out.String())
	}
}

func TestRunMigrate_MissingEnvFileFails(t *testing.T) {
	var out bytes.Buffer
	missing := filepath.Join(t.TempDir(), "absent.env")
	code := runMigrate(context.Background(), fakeLookup(map[string]string{"ENV_FILE": missing}), &out)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(out.String(), "migrate configuration error") {
		t.Errorf("output does not report the configuration error:\n%s", out.String())
	}
}

func TestRunMigrate_UnparseableDatabaseURLFails(t *testing.T) {
	path := writeEnvFile(t, t.TempDir(), "DATABASE_URL=postgres://user@host:notaport/db\n")
	var out bytes.Buffer
	code := runMigrate(context.Background(), fakeLookup(map[string]string{"ENV_FILE": path}), &out)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(out.String(), "migrate failed") {
		t.Errorf("output does not report the failure:\n%s", out.String())
	}
}

// The embedded set must be exactly the SQL files in db/migrations, and every
// name must parse as a golang-migrate migration, or `app migrate` would
// silently skip one.
func TestEmbeddedMigrationsMatchTheDirectory(t *testing.T) {
	onDisk, err := filepath.Glob(filepath.Join("..", "..", "db", "migrations", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(onDisk) == 0 || len(embedded) != len(onDisk) {
		t.Fatalf("embedded %d migration files, db/migrations has %d", len(embedded), len(onDisk))
	}
	for _, p := range onDisk {
		if _, err := fs.Stat(migrations.FS, filepath.Base(p)); err != nil {
			t.Errorf("%s is not embedded: %v", filepath.Base(p), err)
		}
	}

	src, err := iofs.New(migrations.FS, ".")
	if err != nil {
		t.Fatalf("iofs.New: %v", err)
	}
	defer func() {
		if err := src.Close(); err != nil {
			t.Errorf("close source: %v", err)
		}
	}()
	// Each version has an up and a down file, so the source must list half
	// as many versions as files.
	count := 0
	v, err := src.First()
	if err != nil {
		t.Fatalf("first migration: %v", err)
	}
	for i := 0; i < 10000; i++ {
		count++
		next, err := src.Next(v)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("next after %d: %v", v, err)
			}
			break
		}
		v = next
	}
	if count*2 != len(onDisk) {
		t.Errorf("golang-migrate sees %d versions, want %d (one up and one down file each)", count, len(onDisk)/2)
	}
}
