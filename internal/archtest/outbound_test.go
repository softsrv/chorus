package archtest

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// TestOutboundCallsHaveTimeouts is a syntax-only backstop for the named
// package-qualified forms, including import aliases. It does not resolve
// types or local shadowing, verify runtime timeouts or connection deadlines,
// or inspect clients injected through configuration.
func TestOutboundCallsHaveTimeouts(t *testing.T) {
	root, _ := moduleRoot(t)
	problems, err := outboundCallProblems(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func outboundCallProblems(tree fs.FS) ([]string, error) {
	var problems []string
	for _, root := range []string{"cmd", "internal", "web"} {
		err := fs.WalkDir(tree, root, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return fmt.Errorf("walk %s: %w", name, err)
			}
			if name == root && !entry.IsDir() {
				return fmt.Errorf("walk %s: source root is not a directory", name)
			}
			base := entry.Name()
			hidden := strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_")
			if entry.IsDir() {
				if hidden || base == "vendor" || base == "node_modules" || base == "testdata" || name == "internal/db" {
					return fs.SkipDir
				}
				return nil
			}
			if hidden || !strings.HasSuffix(base, ".go") || strings.HasSuffix(base, "_test.go") {
				return nil
			}
			// Include build-tagged files, even when they do not build on CI's GOOS.
			data, err := fs.ReadFile(tree, name)
			if err != nil {
				return fmt.Errorf("read %s: %w", name, err)
			}
			found, err := outboundSourceProblems(name, data)
			if err != nil {
				return err
			}
			problems = append(problems, found...)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return problems, nil
}

func outboundSourceProblems(name string, data []byte) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, data, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", name, err)
	}
	imports := make(map[string]string)
	for _, spec := range file.Imports {
		pkg, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("parse import in %s: %w", fset.PositionFor(spec.Pos(), false), err)
		}
		switch pkg {
		case "net/smtp", "net", "crypto/tls", "net/http":
			local := path.Base(pkg)
			if spec.Name != nil {
				local = spec.Name.Name
			}
			imports[local] = pkg
		}
	}

	var problems []string
	ast.Inspect(file, func(node ast.Node) bool {
		var problem string
		switch expr := node.(type) {
		case *ast.SelectorExpr:
			form := outboundForm(expr, imports)
			switch form {
			case "net/smtp.SendMail", "net/smtp.Dial", "net.Dial", "crypto/tls.Dial",
				"net/http.DefaultClient", "net/http.Get", "net/http.Head", "net/http.Post", "net/http.PostForm":
				problem = form + " has no explicit timeout"
			}
		case *ast.CompositeLit:
			sel, ok := expr.Type.(*ast.SelectorExpr)
			if ok {
				form := outboundForm(sel, imports)
				if (form == "net/http.Client" || form == "net.Dialer") && !outboundHasTimeout(expr) {
					problem = form + " literal requires a Timeout field"
				}
			}
		}
		if problem != "" {
			problems = append(problems, fmt.Sprintf("%s: %s", fset.PositionFor(node.Pos(), false), problem))
		}
		return true
	})
	return problems, nil
}

func outboundForm(sel *ast.SelectorExpr, imports map[string]string) string {
	if local, ok := sel.X.(*ast.Ident); ok {
		if pkg := imports[local.Name]; pkg != "" {
			return pkg + "." + sel.Sel.Name
		}
	}
	return ""
}

func outboundHasTimeout(lit *ast.CompositeLit) bool {
	for _, expr := range lit.Elts {
		if field, ok := expr.(*ast.KeyValueExpr); ok {
			if key, ok := field.Key.(*ast.Ident); ok && key.Name == "Timeout" {
				return true
			}
		}
	}
	return false
}

func TestOutboundCallProblems(t *testing.T) {
	t.Run("forbidden forms", func(t *testing.T) {
		for _, tt := range []struct {
			pkg, expression, diagnostic string
		}{
			{"net/smtp", "SendMail", "net/smtp.SendMail has no explicit timeout"},
			{"net/smtp", "Dial", "net/smtp.Dial has no explicit timeout"},
			{"net", "Dial", "net.Dial has no explicit timeout"},
			{"crypto/tls", "Dial", "crypto/tls.Dial has no explicit timeout"},
			{"net/http", "DefaultClient", "net/http.DefaultClient has no explicit timeout"},
			{"net/http", "Get", "net/http.Get has no explicit timeout"},
			{"net/http", "Head", "net/http.Head has no explicit timeout"},
			{"net/http", "Post", "net/http.Post has no explicit timeout"},
			{"net/http", "PostForm", "net/http.PostForm has no explicit timeout"},
			{"net/http", "Client{}", "net/http.Client literal requires a Timeout field"},
			{"net", "Dialer{KeepAlive: 1}", "net.Dialer literal requires a Timeout field"},
		} {
			t.Run(tt.pkg+"."+tt.expression, func(t *testing.T) {
				const defaultPath = "cmd/outbound_plan9.go"
				const aliasPath = "internal/example/outbound.go"
				tree := outboundFixtureTree()
				tree[defaultPath] = &fstest.MapFile{Data: fmt.Appendf(nil, "//go:build plan9\n\npackage fixture\nimport %q\nvar _ = %s.%s\n", tt.pkg, path.Base(tt.pkg), tt.expression)}
				tree[aliasPath] = &fstest.MapFile{Data: fmt.Appendf(nil, "package fixture\nimport alias %q\nvar _ = alias.%s\n", tt.pkg, tt.expression)}
				got, err := outboundCallProblems(tree)
				if err != nil {
					t.Fatal(err)
				}
				want := []string{defaultPath + ":5:9: " + tt.diagnostic, aliasPath + ":3:9: " + tt.diagnostic}
				if !slices.Equal(got, want) {
					t.Fatalf("diagnostics = %q; want %q", got, want)
				}
			})
		}
	})

	t.Run("allowed forms and scan exclusions", func(t *testing.T) {
		tree := outboundFixtureTree()
		tree["internal/example/clients.go"] = &fstest.MapFile{Data: []byte(`package fixture
import (
	"crypto/tls"
	"net"
	"net/smtp"
	webhttp "net/http"
	"time"
)
var _ = &webhttp.Client{Timeout: time.Second}
var _ = &net.Dialer{KeepAlive: time.Second, Timeout: time.Second}
var _ = smtp.NewClient
var _ = net.DialTimeout
var _, _ = tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", "localhost:1234", nil)
`)}
		tree["web/other.go"] = &fstest.MapFile{Data: []byte(`package fixture
import (
	smtp "example.org/mail"
	net "example.org/network"
	tls "example.org/security"
	http "example.org/web"
)
var _ = smtp.SendMail
var _ = smtp.Dial
var _ = net.Dial
var _ = tls.Dial
var _ = http.DefaultClient
var _ = http.Get
var _ = http.Head
var _ = http.Post
var _ = http.PostForm
var _ = http.Client{}
var _ = net.Dialer{}
`)}
		for _, name := range []string{
			"extras/worker.go",
			"cmd/.hidden/worker.go",
			"cmd/_hidden/worker.go",
			"cmd/vendor/worker.go",
			"internal/node_modules/worker.go",
			"internal/testdata/worker.go",
			"internal/db/worker.go",
			"web/.worker.go",
			"web/_worker.go",
			"web/worker_test.go",
			"web/worker.txt",
		} {
			tree[name] = &fstest.MapFile{Data: []byte("package fixture\nimport \"net/http\"\nvar _ = http.Get\n")}
		}
		got, err := outboundCallProblems(tree)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) > 0 {
			t.Fatalf("unexpected diagnostics: %q", got)
		}
	})

	t.Run("scan failures", func(t *testing.T) {
		for _, root := range []string{"cmd", "internal", "web"} {
			t.Run("missing "+root, func(t *testing.T) {
				tree := outboundFixtureTree()
				delete(tree, root)
				assertOutboundScanError(t, tree, "walk "+root, fs.ErrNotExist)
			})
		}
		t.Run("not a directory", func(t *testing.T) {
			tree := outboundFixtureTree()
			tree["web"] = &fstest.MapFile{}
			assertOutboundScanError(t, tree, "walk web: source root is not a directory", nil)
		})
		t.Run("unreadable source", func(t *testing.T) {
			const name = "cmd/unreadable.go"
			tree := outboundFixtureTree()
			tree[name] = &fstest.MapFile{Data: []byte("package fixture\n")}
			assertOutboundScanError(t, outboundUnreadableFS{FS: tree, denied: name}, "read "+name, fs.ErrPermission)
		})
		t.Run("malformed source", func(t *testing.T) {
			const name = "web/malformed.go"
			tree := outboundFixtureTree()
			tree[name] = &fstest.MapFile{Data: []byte("package fixture\nfunc {\n")}
			assertOutboundScanError(t, tree, "parse "+name+": "+name+":2:", nil)
		})
	})
}

func assertOutboundScanError(t *testing.T, tree fs.FS, prefix string, cause error) {
	t.Helper()
	_, err := outboundCallProblems(tree)
	if err == nil || !strings.HasPrefix(err.Error(), prefix) {
		t.Fatalf("scan error = %v; want error starting with %q", err, prefix)
	}
	if cause != nil && !errors.Is(err, cause) {
		t.Fatalf("scan error = %v; want wrapped %v", err, cause)
	}
}

// Only Open on the selected source fails. The underlying directory remains
// walkable, so this exercises the read failure after file selection.
type outboundUnreadableFS struct {
	fs.FS
	denied string
}

func (tree outboundUnreadableFS) Open(name string) (fs.File, error) {
	if name == tree.denied {
		return nil, fs.ErrPermission
	}
	return tree.FS.Open(name)
}

func outboundFixtureTree() fstest.MapFS {
	return fstest.MapFS{
		"cmd":      {Mode: fs.ModeDir},
		"internal": {Mode: fs.ModeDir},
		"web":      {Mode: fs.ModeDir},
	}
}
