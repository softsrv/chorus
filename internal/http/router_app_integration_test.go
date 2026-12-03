//go:build integration

package http_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	internalhttp "github.com/softsrv/chorus/internal/http"
)

// TestRouter_ServesFamilyApp: the family app is the site, served at the root
// under the strict security headers; emailed links open it too; the old /app/
// address redirects home; and the web test client lives under /dev/.
func TestRouter_ServesFamilyApp(t *testing.T) {
	s := newTestServer(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, err := client.Get(s.srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	const appScript, devScript = `src="/js/app.js"`, `src="/dev/js/app.js"`

	resp, body := get("/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, appScript) {
		t.Fatalf("GET /: status %d, want 200 with the family app's script; body starts %.80q", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("GET / Cache-Control = %q, want no-cache", got)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("GET / CSP = %q, want the strict policy", csp)
	}

	// The paths emailed links use (internal/app/auth_service.go) open the
	// family app, which reads the token itself.
	for _, p := range []string{"/verify-email?token=x", "/reset-password?token=x", "/forgot-password"} {
		if resp, body := get(p); resp.StatusCode != http.StatusOK || !strings.Contains(body, appScript) {
			t.Errorf("GET %s: status %d, want the family app", p, resp.StatusCode)
		}
	}

	for path, wantType := range map[string]string{
		"/css/app.css":              "text/css",
		"/js/app.js":                "text/javascript",
		"/fonts/nunito-latin.woff2": "font/woff2",
		"/icon.svg":                 "image/svg+xml",
		"/dev/js/app.js":            "text/javascript",
	} {
		resp, _ := get(path)
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), wantType) {
			t.Errorf("GET %s: status %d type %q, want 200 %s", path, resp.StatusCode, resp.Header.Get("Content-Type"), wantType)
		}
	}
	for _, p := range []string{"/js/missing.js", "/nope", "/static/js/app.js", "/account", "/app/js/app.js"} {
		if resp, _ := get(p); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", p, resp.StatusCode)
		}
	}
	for _, p := range []string{"/app", "/app/"} {
		if resp, _ := get(p); resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "/" {
			t.Errorf("GET %s: status %d location %q, want 301 to /", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}

	for _, p := range []string{"/dev/", "/dev/account", "/dev/verify-email", "/dev/reset-password", "/dev/forgot-password"} {
		resp, body := get(p)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, devScript) {
			t.Errorf("GET %s: status %d, want the web test client", p, resp.StatusCode)
		}
	}
	if resp, _ := get("/dev"); resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "/dev/" {
		t.Errorf("GET /dev: status %d location %q, want 307 to /dev/", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := get("/api/v1/nope"); resp.StatusCode != http.StatusNotFound || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Errorf("GET /api/v1/nope: status %d type %q, want the JSON 404", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

// TestRouter_ProductionHasNoTestClient: production serves the family app and
// the emailed-link paths, but not the web test client under /dev/.
func TestRouter_ProductionHasNoTestClient(t *testing.T) {
	s := newTestServerWith(t, func(c *internalhttp.RouterConfig) { c.Secure = true })
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, err := client.Get(s.srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}

	for _, p := range []string{"/", "/verify-email?token=x", "/reset-password?token=x", "/forgot-password"} {
		if resp, body := get(p); resp.StatusCode != http.StatusOK || !strings.Contains(body, `src="/js/app.js"`) {
			t.Errorf("GET %s: status %d, want the family app", p, resp.StatusCode)
		}
	}
	if resp, _ := get("/js/app.js"); resp.StatusCode != http.StatusOK {
		t.Errorf("GET /js/app.js: status %d, want 200", resp.StatusCode)
	}
	for _, p := range []string{"/dev", "/dev/", "/dev/account", "/dev/verify-email", "/dev/js/app.js", "/dev/css/dist/app.css"} {
		if resp, _ := get(p); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404 (no test client in production)", p, resp.StatusCode)
		}
	}
}
