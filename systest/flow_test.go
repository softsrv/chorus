//go:build systest

package systest

import (
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const (
	appScriptPath  = "/js/app.js"
	scriptPath     = "/dev/js/app.js"
	stylesheetPath = "/dev/css/dist/app.css"
)

// localRef matches every root-relative src="/..." and href="/..." on a page.
var localRef = regexp.MustCompile(`(?:src|href)="(/[^/"][^"]*)"`)

// TestSystem_CoreFlow drives the started app the way a new user does,
// against a freshly migrated database of its own with no users: health and
// readiness, the web client, a refused unauthenticated request, then sign-up
// through real SMTP, verification, login, and a household created and read
// back.
func TestSystem_CoreFlow(t *testing.T) {
	db := freshDatabase(t)
	if n := countUsers(t, db); n != 0 {
		t.Fatalf("fresh database has %d users, want 0", n)
	}
	app := startApp(t, appOpts{Env: map[string]string{"DATABASE_URL": db}}) // startApp already waited for /health 200 {status:ok}

	t.Run("health and readiness", func(t *testing.T) {
		var health struct {
			Status string `json:"status"`
		}
		app.do("GET", "/health", "", nil).expect(t, "GET /health", http.StatusOK).decode(t, &health)
		if health.Status != "ok" {
			t.Fatalf("GET /health status = %q, want ok", health.Status)
		}
		var ready struct {
			Status string `json:"status"`
		}
		app.do("GET", "/ready", "", nil).expect(t, "GET /ready", http.StatusOK).decode(t, &ready)
		if ready.Status != "ok" {
			t.Fatalf("GET /ready status = %q, want ok", ready.Status)
		}
	})

	t.Run("web pages", func(t *testing.T) {
		// The app runs from an empty directory, so every asset comes from
		// the embedded filesystem of the binary or image under test. The
		// family app is the site root; the web test client is under /dev/.
		for _, pg := range []struct {
			path, mark string
			want       []string
		}{
			{"/", "<title>QuestParty · Family quests</title>", []string{appScriptPath}},
			{"/verify-email?token=x", "<title>QuestParty · Family quests</title>", []string{appScriptPath}},
			{"/dev/", "API test client", []string{scriptPath, stylesheetPath}},
		} {
			index := app.do("GET", pg.path, "", nil).expect(t, "GET "+pg.path, http.StatusOK)
			page := string(index.Body)
			if !strings.Contains(page, pg.mark) {
				t.Fatalf("GET %s is not the expected page:\n%s", pg.path, page)
			}

			// Every local asset the page links must load, and the page must
			// link the ones it needs.
			linked := map[string]bool{}
			for _, m := range localRef.FindAllStringSubmatch(page, -1) {
				linked[m[1]] = true
			}
			for _, want := range pg.want {
				if !linked[want] {
					t.Fatalf("GET %s does not reference %s:\n%s", pg.path, want, page)
				}
			}
			paths := make([]string, 0, len(linked))
			for p := range linked {
				paths = append(paths, p)
			}
			sort.Strings(paths)

			// Every linked asset is asserted in both modes, the generated
			// stylesheet included: the image builds it in its Dockerfile, and
			// binary mode needs it built before TestMain embeds it (make
			// test-system and CI run `make tailwind` first). A missing
			// stylesheet fails here rather than being skipped.
			for _, p := range paths {
				if p == stylesheetPath && os.Getenv("SYSTEST_IMAGE") == "" {
					if _, err := os.Stat("../web/static/css/dist/app.css"); err != nil {
						t.Errorf("binary mode: web/static/css/dist/app.css is not built, so the binary under test cannot serve %s; run `make test-system` (it runs `make tailwind` first): %v", p, err)
					}
				}
				r := app.do("GET", p, "", nil).expect(t, "GET "+p, http.StatusOK)
				if len(r.Body) == 0 {
					t.Fatalf("GET %s returned an empty body", p)
				}
				if p == stylesheetPath && !strings.HasPrefix(r.Header.Get("Content-Type"), "text/css") {
					t.Fatalf("GET %s Content-Type = %q, want text/css", p, r.Header.Get("Content-Type"))
				}
			}
		}
	})

	t.Run("sign-in required", func(t *testing.T) {
		app.do("GET", "/api/v1/me", "", nil).expect(t, "GET /api/v1/me without a token", http.StatusUnauthorized)
	})

	t.Run("register verify login household", func(t *testing.T) {
		email := uniqueEmail(t)
		verified := app.signUp(t, email) // register 202, mail over SMTP, verify-email token pair
		if !strings.EqualFold(verified.User.Email, email) {
			t.Fatalf("verified user email = %q, want %q", verified.User.Email, email)
		}

		var login tokens
		app.do("POST", "/api/v1/auth/login", "", map[string]string{"email": email, "password": fakePassword}).
			expect(t, "login", http.StatusOK).decode(t, &login)
		if login.AccessToken == "" || login.User.ID != verified.User.ID {
			t.Fatalf("login returned %+v, want a token for user %s", login, verified.User.ID)
		}

		type household struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Timezone string `json:"timezone"`
			Role     string `json:"role"`
		}
		want := household{Name: "Systest Household", Timezone: "Europe/Berlin"}
		var created household
		app.do("POST", "/api/v1/households", login.AccessToken, map[string]string{"name": want.Name, "timezone": want.Timezone}).
			expect(t, "create household", http.StatusCreated).decode(t, &created)
		if created.ID == "" || created.Name != want.Name || created.Timezone != want.Timezone {
			t.Fatalf("created household = %+v, want name %q timezone %q", created, want.Name, want.Timezone)
		}

		var got household
		app.do("GET", "/api/v1/households/"+created.ID, login.AccessToken, nil).
			expect(t, "get household", http.StatusOK).decode(t, &got)
		if got != created {
			t.Fatalf("read back %+v, want %+v", got, created)
		}
	})
}
