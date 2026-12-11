package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The no-direct-dial guard. A test binary refuses external dials only if every
// dial goes through the internal/testnet seam, so no file may open a
// connection with net, net/smtp or crypto/tls on its own. The rule forbids by
// default: for net and net/smtp every identifier not on an allowed
// non-dialing list is a violation, so a function nobody thought of is refused
// until a human adds it here. crypto/tls has too many non-dialing identifiers
// to list, so its dialing ones (Dial*, Dialer) are named. Aliased and
// dot-imports are resolved by import path, not by the spelling in the source.
//
// Not watched: net/http (RefuseExternal covers the default transport),
// net/textproto, net/rpc and drivers opened by name (see the pgx rules for the
// database). systest/ is excluded: it imports no chorus package and refuses
// egress with its own proxy.

// nonDialing lists, per watched import path, the identifiers that cannot open
// a connection: types, parsing and formatting helpers, sentinels, and
// listening (a listener only accepts). A nil list means a deny-list applies.
var nonDialing = map[string][]string{
	"net": {
		"Addr", "Conn", "Error", "ErrClosed", "IP", "IPNet", "IPv4", "IPv6loopback",
		"JoinHostPort", "Listen", "Listener", "OpError", "ParseCIDR", "ParseIP",
		"SplitHostPort", "TCPAddr",
	},
	"net/smtp":   {"Auth", "Client", "CRAMMD5Auth", "NewClient", "PlainAuth", "ServerInfo"},
	"crypto/tls": nil,
}

// tlsDialing is the crypto/tls deny-list: every route to a dialed TLS conn.
func tlsDialing(ident string) bool {
	return ident == "Dialer" || strings.HasPrefix(ident, "Dial")
}

// dialAllow names a dial-capable identifier ("net.Dialer") one approved file
// may use: the seams that build the real dialer.
type dialAllow struct {
	File  string
	Ident string
}

// dialAllowList is the approved seams: testnet's refusing dial wraps a
// net.Dialer, and the mailer's default dial is a plain net.Dialer that
// production uses and tests replace with testnet.DialContext.
var dialAllowList = []dialAllow{
	{"internal/testnet/testnet.go", "net.Dialer"},
	{"internal/email/mailer.go", "net.Dialer"},
}

const mailerRuleMsg = "tests outside internal/email use a fake mailer, never the real one with its default dial"

// dialViolations parses one Go file's source (rel is its slash path from the
// module root, module the module path) and returns one message per
// dial-capable reference not covered by allow, plus the allow entries it
// used. It is pure: no filesystem access. Files under systest/ are excluded.
func dialViolations(rel, module, src string, allow []dialAllow) (bad []string, used []dialAllow, err error) {
	if strings.HasPrefix(rel, "systest/") {
		return nil, nil, nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	pos := func(n ast.Node) string { return fmt.Sprintf("%s:%d", rel, fset.Position(n.Pos()).Line) }

	isTest := strings.HasSuffix(rel, "_test.go")
	emailPath := module + "/internal/email"
	mailerRule := isTest && !strings.HasPrefix(rel, "internal/email/")

	// local name -> import path of the watched packages this file imports
	local := map[string]string{}
	for _, imp := range f.Imports {
		ip, uerr := strconv.Unquote(imp.Path.Value)
		if uerr != nil {
			return nil, nil, uerr
		}
		_, watched := nonDialing[ip]
		if !watched && (!mailerRule || ip != emailPath) {
			continue
		}
		name := path.Base(ip)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch name {
		case "_":
			continue
		case ".":
			bad = append(bad, fmt.Sprintf("%s: dot-import of %s hides which of its identifiers dial", pos(imp), ip))
			continue
		}
		local[name] = ip
	}

	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		ip, ok := local[id.Name]
		if !ok {
			return true
		}
		ident := sel.Sel.Name
		if ip == emailPath {
			if ident == "NewSMTPMailer" || ident == "SMTPMailer" {
				bad = append(bad, fmt.Sprintf("%s: email.%s in a test file: %s", pos(sel), ident, mailerRuleMsg))
			}
			return true
		}
		key := path.Base(ip) + "." + ident
		var dials bool
		if ip == "crypto/tls" {
			dials = tlsDialing(ident)
		} else {
			dials = !slices.Contains(nonDialing[ip], ident)
		}
		if !dials {
			return true
		}
		if a := (dialAllow{File: rel, Ident: key}); slices.Contains(allow, a) {
			used = append(used, a)
			return true
		}
		bad = append(bad, fmt.Sprintf("%s: %s can open a connection outside the testnet seam (use testnet.DialContext, or add it to nonDialing/dialAllowList after review)", pos(sel), key))
		return true
	})
	return bad, used, nil
}

// scanDials runs dialViolations over every Go file under root that builds
// with tags and returns the messages and the allow entries used.
func scanDials(root, module string, tags []string, allow []dialAllow) (bad []string, used []dialAllow, files int, err error) {
	err = walkGoFiles(root, tags, func(p, rel string) error {
		if strings.HasPrefix(rel, "systest/") {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		files++
		b, u, perr := dialViolations(rel, module, string(data), allow)
		if perr != nil {
			return fmt.Errorf("%s: %w", rel, perr)
		}
		bad = append(bad, b...)
		used = append(used, u...)
		return nil
	})
	return bad, used, files, err
}

func TestNoDirectDials(t *testing.T) {
	const module = "example.com/chorus"
	mailerAllow := []dialAllow{{"internal/email/mailer.go", "net.Dialer"}}

	type fixture struct {
		name  string
		rel   string
		src   string
		allow []dialAllow
		want  []string // one substring per expected violation, in order
	}
	imp := func(body string, imports ...string) string {
		var b strings.Builder
		b.WriteString("package p\n\nimport (\n")
		for _, i := range imports {
			b.WriteString("\t" + i + "\n")
		}
		b.WriteString(")\n\n" + body + "\n")
		return b.String()
	}
	fixtures := []fixture{
		// forbidden routes
		{name: "smtp.SendMail", rel: "internal/x/a.go", src: imp(`var _ = smtp.SendMail`, `"net/smtp"`), want: []string{"smtp.SendMail"}},
		{name: "smtp.Dial", rel: "internal/x/a.go", src: imp(`var _ = smtp.Dial`, `"net/smtp"`), want: []string{"smtp.Dial"}},
		{name: "net.Dial", rel: "internal/x/a.go", src: imp(`var _ = net.Dial`, `"net"`), want: []string{"net.Dial"}},
		{name: "net.DialTimeout", rel: "internal/x/a.go", src: imp(`var _ = net.DialTimeout`, `"net"`), want: []string{"net.DialTimeout"}},
		{name: "net.DialTCP", rel: "internal/x/a.go", src: imp(`var _ = net.DialTCP`, `"net"`), want: []string{"net.DialTCP"}},
		{name: "net.Dialer value", rel: "internal/x/a.go", src: imp(`var _ = &net.Dialer{}`, `"net"`), want: []string{"net.Dialer"}},
		{name: "net.Resolver value", rel: "internal/x/a.go", src: imp(`var _ net.Resolver`, `"net"`), want: []string{"net.Resolver"}},
		{name: "net.DefaultResolver", rel: "internal/x/a.go", src: imp(`var _ = net.DefaultResolver`, `"net"`), want: []string{"net.DefaultResolver"}},
		{name: "net.LookupHost", rel: "internal/x/a.go", src: imp(`var _, _ = net.LookupHost("h")`, `"net"`), want: []string{"net.LookupHost"}},
		{name: "net.ResolveTCPAddr", rel: "internal/x/a.go", src: imp(`var _, _ = net.ResolveTCPAddr("tcp", "h:1")`, `"net"`), want: []string{"net.ResolveTCPAddr"}},
		{name: "tls.Dial", rel: "internal/x/a.go", src: imp(`var _ = tls.Dial`, `"crypto/tls"`), want: []string{"tls.Dial"}},
		{name: "tls.DialWithDialer", rel: "internal/x/a.go", src: imp(`var _ = tls.DialWithDialer`, `"crypto/tls"`), want: []string{"tls.DialWithDialer"}},
		{name: "tls.Dialer value", rel: "internal/x/a.go", src: imp(`var _ tls.Dialer`, `"crypto/tls"`), want: []string{"tls.Dialer"}},
		{name: "aliased net", rel: "internal/x/a.go", src: imp(`var _ = n.Dial`, `n "net"`), want: []string{"net.Dial"}},
		{name: "aliased smtp", rel: "internal/x/a.go", src: imp(`var _ = mail.SendMail`, `mail "net/smtp"`), want: []string{"smtp.SendMail"}},
		{name: "aliased tls", rel: "internal/x/a.go", src: imp(`var _ = t.Dial`, `t "crypto/tls"`), want: []string{"tls.Dial"}},
		{name: "dot-import net", rel: "internal/x/a.go", src: imp(`var _ = Dial`, `. "net"`), want: []string{"dot-import"}},
		{name: "dot-import smtp", rel: "internal/x/a.go", src: imp(`var _ = SendMail`, `. "net/smtp"`), want: []string{"dot-import"}},
		{name: "dot-import tls", rel: "internal/x/a.go", src: imp(`var _ = Dial`, `. "crypto/tls"`), want: []string{"dot-import"}},
		{name: "never-seen net identifier", rel: "internal/x/a.go", src: imp(`var _ = net.DialHappyEyeballs`, `"net"`), want: []string{"net.DialHappyEyeballs"}},
		{name: "never-seen smtp identifier", rel: "internal/x/a.go", src: imp(`var _ = smtp.SendMailTLS`, `"net/smtp"`), want: []string{"smtp.SendMailTLS"}},
		{name: "test file is held to the same rule", rel: "internal/x/a_test.go", src: imp(`var _ = net.Dial`, `"net"`), want: []string{"net.Dial"}},
		{name: "integration-tagged file", rel: "internal/x/a_integration_test.go", src: "//go:build integration\n\n" + imp(`var _ = net.Dial`, `"net"`), want: []string{"net.Dial"}},
		{name: "two violations in one file", rel: "internal/x/a.go", src: imp("var _ = net.Dial\nvar _ = smtp.SendMail", `"net"`, `"net/smtp"`), want: []string{"net.Dial", "smtp.SendMail"}},
		{name: "net.Dial in an allow-listed file", rel: "internal/email/mailer.go", src: imp("var _ net.Dialer\nvar _ = net.Dial", `"net"`), allow: mailerAllow, want: []string{"net.Dial"}},
		{name: "allow entry is for its own file only", rel: "internal/x/a.go", src: imp(`var _ net.Dialer`, `"net"`), allow: mailerAllow, want: []string{"net.Dialer"}},
		{name: "allow entry is for its own identifier only", rel: "internal/email/mailer.go", src: imp(`var _ net.Resolver`, `"net"`), allow: mailerAllow, want: []string{"net.Resolver"}},

		// allowed forms
		{name: "smtp.NewClient", rel: "internal/x/a.go", src: imp(`var _ = smtp.NewClient`, `"net/smtp"`)},
		{name: "net.SplitHostPort", rel: "internal/x/a.go", src: imp(`var _, _, _ = net.SplitHostPort("h:1")`, `"net"`)},
		{name: "net.Conn and net.Listen", rel: "internal/x/a_test.go", src: imp("var _ net.Conn\nvar _, _ = net.Listen(\"tcp\", \"127.0.0.1:0\")", `"net"`)},
		{name: "tls.Config", rel: "internal/x/a.go", src: imp(`var _ = &tls.Config{MinVersion: tls.VersionTLS12}`, `"crypto/tls"`)},
		{name: "aliased allowed identifier", rel: "internal/x/a.go", src: imp(`var _ n.Conn`, `n "net"`)},
		{name: "blank import", rel: "internal/x/a.go", src: imp(``, `_ "net"`)},
		{name: "allow-listed file's net.Dialer", rel: "internal/email/mailer.go", src: imp(`var _ = &net.Dialer{}`, `"net"`), allow: mailerAllow},
		{name: "a field named like a package is not a package", rel: "internal/x/a.go", src: imp("type s struct{ net struct{ Dial int } }\nvar _ = s{}.net.Dial", `"net"`)},
		{name: "systest is excluded", rel: "systest/a_test.go", src: imp(`var _ = net.Dial`, `"net"`)},

		// claim 1.11: tests outside internal/email never build the real mailer
		{name: "app test wires NewSMTPMailer", rel: "internal/app/a_test.go", src: imp(`var _ = email.NewSMTPMailer`, `"example.com/chorus/internal/email"`), want: []string{"email.NewSMTPMailer"}},
		{name: "http test names SMTPMailer", rel: "internal/http/a_integration_test.go", src: imp(`var _ *email.SMTPMailer`, `"example.com/chorus/internal/email"`), want: []string{"email.SMTPMailer"}},
		{name: "aliased email import", rel: "internal/app/a_test.go", src: imp(`var _ = mail.NewSMTPMailer`, `mail "example.com/chorus/internal/email"`), want: []string{"email.NewSMTPMailer"}},
		{name: "dot-imported email package", rel: "internal/app/a_test.go", src: imp(`var _ = NewSMTPMailer`, `. "example.com/chorus/internal/email"`), want: []string{"dot-import"}},
		{name: "external test package outside email", rel: "internal/http/handlers/a_test.go", src: "package handlers_test\n\nimport \"example.com/chorus/internal/email\"\n\nvar _ = email.NewSMTPMailer\n", want: []string{"email.NewSMTPMailer"}},
		{name: "email tests may use the mailer", rel: "internal/email/mailer_test.go", src: imp(`var _ = NewSMTPMailer`)},
		{name: "email external test package may use the mailer", rel: "internal/email/x_test.go", src: "package email_test\n\nimport \"example.com/chorus/internal/email\"\n\nvar _ = email.NewSMTPMailer\n"},
		{name: "production wiring uses the mailer", rel: "cmd/app/main.go", src: imp(`var _ = email.NewSMTPMailer`, `"example.com/chorus/internal/email"`)},
		{name: "tests use other email identifiers", rel: "internal/app/a_test.go", src: imp(`var _ email.Mailer`, `"example.com/chorus/internal/email"`)},
		{name: "systest may name the mailer", rel: "systest/a_test.go", src: imp(`var _ = email.NewSMTPMailer`, `"example.com/chorus/internal/email"`)},
	}
	for _, fx := range fixtures {
		t.Run("fixture: "+fx.name, func(t *testing.T) {
			bad, _, err := dialViolations(fx.rel, module, fx.src, fx.allow)
			if err != nil {
				t.Fatal(err)
			}
			if len(bad) != len(fx.want) {
				t.Fatalf("want %d violations %v, got %d: %v", len(fx.want), fx.want, len(bad), bad)
			}
			for i, w := range fx.want {
				if !strings.Contains(bad[i], w) || !strings.Contains(bad[i], fx.rel+":") {
					t.Errorf("violation %d = %q, want it to name %q and %s", i, bad[i], w, fx.rel)
				}
			}
		})
	}

	t.Run("fixture: allow entry used is reported", func(t *testing.T) {
		_, used, err := dialViolations("internal/email/mailer.go", module, imp(`var _ = &net.Dialer{}`, `"net"`), mailerAllow)
		if err != nil || len(used) != 1 || used[0] != mailerAllow[0] {
			t.Errorf("want the mailer entry reported used, got %v, %v", used, err)
		}
	})

	t.Run("fixture: unparsable source is an error, not clean", func(t *testing.T) {
		if _, _, err := dialViolations("internal/x/a.go", module, "package p\nfunc (", nil); err == nil {
			t.Error("want a parse error")
		}
	})

	// The real tree: every tag set, test and non-test files.
	root, mod := moduleRoot(t)
	usedAll := map[dialAllow]bool{}
	for _, tags := range tagSets {
		t.Run("tree tags="+strings.Join(tags, ","), func(t *testing.T) {
			bad, used, files, err := scanDials(root, mod, tags, dialAllowList)
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			if files == 0 {
				t.Fatal("scanned no files; the scan is not seeing the module")
			}
			for _, b := range bad {
				t.Error(b)
			}
			for _, u := range used {
				usedAll[u] = true
			}
		})
	}
	t.Run("tree: every allow-list entry is still used", func(t *testing.T) {
		var stale []string
		for _, a := range dialAllowList {
			if !usedAll[a] {
				stale = append(stale, a.File+" "+a.Ident)
			}
		}
		sort.Strings(stale)
		for _, s := range stale {
			t.Errorf("stale dialAllowList entry (no longer used): %s", s)
		}
	})
}
