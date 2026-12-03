//go:build systest

package systest

import (
	"net/http"
	"strings"
	"testing"
)

// TestSystem_ProductionServesOnlyTheFamilyApp: with APP_ENV=production the
// binary (or image) serves the family app at the root and for emailed links,
// from its embedded copy, and does not serve the web test client.
func TestSystem_ProductionServesOnlyTheFamilyApp(t *testing.T) {
	app := startApp(t, appOpts{Env: map[string]string{"APP_ENV": "production"}})

	for _, p := range []string{"/", "/verify-email?token=x", "/reset-password?token=x"} {
		page := string(app.do("GET", p, "", nil).expect(t, "GET "+p, http.StatusOK).Body)
		if !strings.Contains(page, `src="`+appScriptPath+`"`) {
			t.Fatalf("GET %s is not the family app:\n%s", p, page)
		}
	}
	app.do("GET", appScriptPath, "", nil).expect(t, "GET "+appScriptPath, http.StatusOK)
	for _, p := range []string{"/dev/", scriptPath, stylesheetPath} {
		app.do("GET", p, "", nil).expect(t, "GET "+p+" in production", http.StatusNotFound)
	}
}
