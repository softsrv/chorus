package handlers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// CLM-6: A static check test that fails if 'chorus_gcal_bind' or 'SetCookie'
// appears in any non-test source file under internal/http/handlers.
func TestGoogleCalendarHandler_NoCookieGrep(t *testing.T) {
	candidates := []string{".", "internal/http/handlers", "../handlers"}
	var dir string
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.IsDir() {
			if _, err := os.Stat(filepath.Join(c, "google_calendar.go")); err == nil {
				dir = c
				break
			}
		}
	}
	if dir == "" {
		t.Fatal("could not find internal/http/handlers directory")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("ReadFile %s: %v", path, err)
		}
		content := string(data)
		if strings.Contains(content, "chorus_gcal_bind") {
			t.Errorf("file %s contains forbidden string 'chorus_gcal_bind'", path)
		}
		if strings.Contains(content, "SetCookie") {
			t.Errorf("file %s calls SetCookie", path)
		}
	}
}
