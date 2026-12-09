package http_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLayout_IntegrationFilesTagged: every *_integration_test.go file starts
// with the integration build tag and is in package http_test, so the untagged
// build and vet skip it and the tagged ones include it.
func TestLayout_IntegrationFilesTagged(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*_integration_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("list integration test files: %v (%d files)", err, len(files))
	}
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		lines := strings.SplitN(string(src), "\n", 4)
		if len(lines) < 3 || lines[0] != "//go:build integration" || lines[1] != "" || lines[2] != "package http_test" {
			t.Errorf("%s does not start with //go:build integration, a blank line and package http_test", path)
		}
	}
}
