package main

import (
	"os"
	"path/filepath"
	"testing"
)

func fakeLookup(env map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
}

func writeEnvFile(t *testing.T, dir, contents string) string {
	t.Helper()
	path := filepath.Join(dir, "test.env")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWithEnvFile_ExplicitFileFillsUnsetVars(t *testing.T) {
	path := writeEnvFile(t, t.TempDir(), "A=from-file\nB=from-file\nC=from-file\n")
	getenv, err := withEnvFile(fakeLookup(map[string]string{
		"ENV_FILE": path,
		"A":        "from-env",
		"B":        "", // set but empty still wins over the file
	}))
	if err != nil {
		t.Fatalf("withEnvFile: %v", err)
	}
	for key, want := range map[string]string{"A": "from-env", "B": "", "C": "from-file", "D": ""} {
		if got := getenv(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestWithEnvFile_ExplicitMissingFileIsAnError(t *testing.T) {
	_, err := withEnvFile(fakeLookup(map[string]string{
		"ENV_FILE": filepath.Join(t.TempDir(), "nope.env"),
	}))
	if err == nil {
		t.Fatal("expected an error for a missing ENV_FILE")
	}
}

func TestWithEnvFile_DefaultMissingFileIsIgnored(t *testing.T) {
	t.Chdir(t.TempDir())
	getenv, err := withEnvFile(fakeLookup(map[string]string{"A": "from-env"}))
	if err != nil {
		t.Fatalf("withEnvFile: %v", err)
	}
	if got := getenv("A"); got != "from-env" {
		t.Fatalf("A = %q, want from-env", got)
	}
}

func TestWithEnvFile_DefaultReadsDotEnvInWorkingDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("A=from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	getenv, err := withEnvFile(fakeLookup(nil))
	if err != nil {
		t.Fatalf("withEnvFile: %v", err)
	}
	if got := getenv("A"); got != "from-file" {
		t.Fatalf("A = %q, want from-file", got)
	}
}

func TestWithEnvFile_MalformedFileIsAnError(t *testing.T) {
	path := writeEnvFile(t, t.TempDir(), "A='unterminated\n")
	if _, err := withEnvFile(fakeLookup(map[string]string{"ENV_FILE": path})); err == nil {
		t.Fatal("expected an error for a malformed env file")
	}
}
