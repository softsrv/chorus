package handlers

import (
	"os"
	"strings"
	"testing"
)

// routerSliceValues is the package-level string slices router.go ranges
// over: package web's, read from its source.
func routerSliceValues(t *testing.T) map[string][]string {
	t.Helper()
	src, err := os.ReadFile("../../../web/embed.go")
	if err != nil {
		t.Fatal(err)
	}
	values, err := stringSliceVars(src)
	if err != nil {
		t.Fatal(err)
	}
	return values
}

func TestReadNewRouter(t *testing.T) {
	values := map[string][]string{"web.Paths": {"/css/", "/js/"}, "web.Bad": {"/api/x"}}
	const head = "package http\nfunc NewRouter() http.Handler {\n api := http.NewServeMux()\n api.Handle(\"GET /api/v1/a\", x)\n mux := http.NewServeMux()\n mux.Handle(\"/api/\", noStore(api))\n"
	const tail = "\n return wrap(mux)\n}\n"
	for _, tc := range []struct {
		label, body, want string // want: a substring of the error; "" for none
	}{
		{"literal routes and the mount", "", ""},
		{"computed pages over a literal slice", "for _, p := range []string{\"/{$}\", \"/verify-email\"} { mux.HandleFunc(\"GET \"+p, page) }", ""},
		{"computed pages over a known package slice", "for _, p := range web.Paths { mux.Handle(\"GET \"+p, files) }", ""},
		// The finding's case: a method value registers a live API route.
		{"method-value alias of the api mux", "public := api.HandleFunc\n public(\"GET /api/v1/auth/features\", googleH.AuthConfig)", "uses the mux api other than"},
		{"api mux passed to a helper", "register(api)", "uses the mux api other than"},
		{"api mux copied", "other := api\n other.Handle(\"GET /api/v1/b\", x)", "uses the mux api other than"},
		{"api mux stored in a field", "cfg.mux = api", "uses the mux api other than"},
		{"non-literal api pattern", "api.Handle(prefix+\"/b\", x)", "not a string literal"},
		{"outer mux method value", "reg := mux.HandleFunc\n reg(\"GET /api/v1/b\", x)", "uses the mux mux other than"},
		{"computed outer pattern under /api/", "for _, p := range []string{\"/health\", \"/api/v1/b\"} { mux.HandleFunc(\"GET \"+p, page) }", `the API path "GET /api/v1/b" outside the api mux`},
		{"known package slice under /api/", "for _, p := range web.Bad { mux.Handle(\"GET \"+p, files) }", "outside the api mux"},
		{"computed outer pattern from an unknown slice", "for _, p := range pages() { mux.HandleFunc(\"GET \"+p, page) }", "cannot be shown to stay outside /api"},
		{"computed outer pattern from a variable", "mux.HandleFunc(prefix, page)", "cannot be shown to stay outside /api"},
		{"loop variable reassigned", "for _, p := range []string{\"/a\"} { p = \"/api/v1/b\"; mux.HandleFunc(\"GET \"+p, page) }", "reassigned"},
		{"literal API path on the outer mux", "mux.HandleFunc(\"GET /api/v1/b\", y)", "outside the api mux"},
		{"methodless API subtree on the outer mux", "mux.Handle(\"/api/v1/\", y)", "outside the api mux"},
		{"outer wildcard that could match api", "mux.Handle(\"GET /{any}/v1/b\", y)", "outside the api mux"},
		{"unbound mux", "wrap(http.NewServeMux())", "not bound with name := http.NewServeMux()"},
		{"var-declared mux", "var sub = http.NewServeMux()\n sub.Handle(\"GET /api/v1/c\", x)", "not bound with name := http.NewServeMux()"},
		{"mux from new", "sub := new(http.ServeMux)\n sub.Handle(\"GET /api/v1/c\", x)", "builds a mux from http.ServeMux"},
		{"mux from a literal", "sub := &http.ServeMux{}\n sub.Handle(\"GET /api/v1/c\", x)", "builds a mux from http.ServeMux"},
		{"third mux closed-world too", "sub := http.NewServeMux()\n sub.Handle(\"GET /api/v1/c\", x)\n mux.Handle(\"/sub/\", sub)", "uses the mux sub other than"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, err := readNewRouter([]byte(head+tc.body+tail), values)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("err = %v, want none", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
	t.Run("no mount", func(t *testing.T) {
		if _, err := readNewRouter([]byte("package http\nfunc NewRouter() { api := http.NewServeMux(); api.Handle(\"GET /api/v1/a\", x) }"), nil); err == nil || !strings.Contains(err.Error(), "must mount") {
			t.Fatalf("err = %v, want a missing-mount error", err)
		}
	})
	t.Run("the current router", func(t *testing.T) {
		src, err := os.ReadFile("../router.go")
		if err != nil {
			t.Fatal(err)
		}
		regs, err := readNewRouter(src, routerSliceValues(t))
		if err != nil {
			t.Fatal(err)
		}
		api := 0
		for _, reg := range regs {
			if reg.onAPI {
				api++
			}
		}
		if api == 0 || api == len(regs) {
			t.Fatalf("read %d API and %d other registrations, want both", api, len(regs)-api)
		}
	})
}

// The web route guards cannot import this package (web tests import no
// internal package), so they hold a copy of the reader. The copy must be
// this file byte for byte, the package clause apart.
func TestRouterReaderCopiesMatch(t *testing.T) {
	own, err := os.ReadFile("router_reader_test.go")
	if err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile("../../../web/router_reader_test.go")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(own), "\npackage handlers\n", "\npackage web\n", 1)
	if want == string(own) {
		t.Fatal("router_reader_test.go has no package handlers clause")
	}
	if string(copied) != want {
		t.Error("web/router_reader_test.go differs from internal/http/handlers/router_reader_test.go; regenerate it: sed 's/^package handlers$/package web/' internal/http/handlers/router_reader_test.go > web/router_reader_test.go")
	}
}
