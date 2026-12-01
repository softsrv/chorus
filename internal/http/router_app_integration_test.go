//go:build integration

package http_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestRouter_ServesFamilyApp: the family app is served at /app/ next to the
// web test client, under the same security headers, and leaves the test
// client and the API where they were.
func TestRouter_ServesFamilyApp(t *testing.T) {
	s := newTestServer(t)
	get := func(path string) (*http.Response, string) {
		t.Helper()
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Get(s.srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}

	resp, body := get("/app/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `src="/app/js/app.js"`) {
		t.Fatalf("GET /app/: status %d, want 200 with the app's script; body starts %.80q", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("GET /app/ Cache-Control = %q, want no-cache", got)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("GET /app/ CSP = %q, want the strict policy", csp)
	}

	for path, wantType := range map[string]string{
		"/app/css/app.css":              "text/css",
		"/app/js/app.js":                "text/javascript",
		"/app/fonts/nunito-latin.woff2": "font/woff2",
		"/app/icon.svg":                 "image/svg+xml",
	} {
		resp, _ := get(path)
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), wantType) {
			t.Errorf("GET %s: status %d type %q, want 200 %s", path, resp.StatusCode, resp.Header.Get("Content-Type"), wantType)
		}
	}

	if resp, _ := get("/app/js/missing.js"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /app/js/missing.js: status %d, want 404", resp.StatusCode)
	}
	if resp, _ := get("/app"); resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "/app/" {
		t.Errorf("GET /app: status %d location %q, want 307 to /app/", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, body := get("/"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "/static/js/app.js") {
		t.Errorf("GET /: status %d, want the web test client still at /", resp.StatusCode)
	}
}
