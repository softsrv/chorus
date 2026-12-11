package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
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
// The database half forbids by default too: every identifier of pgx, pgxpool,
// pgconn, stdlib, golang-migrate's migrate/v4 (and its database/pgx/v5
// driver) and database/sql that is not on the closed pgxAllowed list is a
// violation, called or not. Every other package under the pgx and migrate
// modules (migrate's database and source packages with their Open, other
// drivers, pgproto3, any later subpackage) is watched with an empty list, so
// all of its identifiers are refused; only pgtype, value types with no route
// to a connection, is left out. The list holds only entry points that take an
// already-built config (pgxpool.NewWithConfig, pgx.ConnectConfig,
// stdlib.OpenDB, migrate.NewWithInstance), iofs.New (a migration source from
// an fs.FS) and the types and sentinels the tree uses, so every route that
// connects, parses a URL or opens by name (pgx.Connect, ParseConfig,
// ParseConfigWithOptions, ConnectWithOptions, pgxpool.New, migrate.New,
// database.Open, sql.Open, and any a later release adds) is refused until a
// human adds it. A test gets its pool from testnet.NewPool or
// testnet.PoolConfig. The seam files in dialAllowList build configs from a
// URL themselves and are exempt.
//
// The scan reads every .go file in the module whatever its build constraints,
// tags or GOOS/GOARCH suffix, so a file behind an opt-in tag is held to the
// same rule.
//
// Not watched: net/http (RefuseExternal covers the default transport),
// net/textproto and net/rpc. systest/ is excluded: it imports no chorus
// package and refuses egress with its own proxy.

// nonDialing lists, per watched import path, the identifiers that cannot open
// a connection: types, parsing and formatting helpers, sentinels, and
// stream listening (a stream listener only accepts inbound connections:
// Listen, ListenTCP, ListenUnix and their Listener types). Datagram listeners
// (ListenUDP, ListenPacket, ListenMulticastUDP, ListenUnixgram) and
// ListenConfig (whose ListenPacket does the same) stay forbidden: the conn
// they return can WriteTo any address, so it can send outbound traffic. A nil
// list means a deny-list applies.
var nonDialing = map[string][]string{
	"net": {
		"Addr", "Conn", "Error", "ErrClosed", "IP", "IPNet", "IPv4", "IPv6loopback",
		"JoinHostPort", "Listen", "ListenTCP", "ListenUnix", "Listener", "OpError",
		"ParseCIDR", "ParseIP", "SplitHostPort", "TCPAddr", "TCPListener", "UnixListener",
	},
	"net/smtp":   {"Auth", "Client", "CRAMMD5Auth", "NewClient", "PlainAuth", "ServerInfo"},
	"crypto/tls": nil,
}

// pgxAllowed lists, per watched database import path, the only identifiers a
// file outside the seams may reference. A package here forbids everything
// else by default.
var pgxAllowed = map[string][]string{
	"github.com/jackc/pgx/v5":                              {"ConnectConfig", "ErrNoRows", "ErrTxClosed", "Row", "Rows", "Tx"},
	"github.com/jackc/pgx/v5/pgxpool":                      {"Config", "NewWithConfig", "Pool"},
	"github.com/jackc/pgx/v5/pgconn":                       {"CommandTag", "Config", "DialFunc", "LookupFunc", "PgError"},
	"github.com/jackc/pgx/v5/stdlib":                       {"OpenDB"},
	"github.com/golang-migrate/migrate/v4":                 {"ErrDirty", "ErrNilVersion", "ErrNoChange", "Migrate", "NewWithInstance"},
	"github.com/golang-migrate/migrate/v4/database/pgx/v5": {"Config", "WithInstance"},
	"database/sql":                                         {"DB", "ErrNoRows", "Row", "Rows", "Tx"},
	// iofs.New builds a migration source from an fs.FS; it opens no database.
	"github.com/golang-migrate/migrate/v4/source/iofs": {"New"},
}

// pgxModules are the database module roots whose every package is watched:
// a package under one of them that pgxAllowed does not list (migrate's
// database.Open, source.Open, another driver, a pgx subpackage a later release
// adds) has an empty allowed list, so all of its identifiers are refused.
var pgxModules = []string{"github.com/jackc/pgx/v5", "github.com/golang-migrate/migrate/v4"}

// pgxNoConnect lists the packages under pgxModules that hold only value types
// and codecs, with no route to a connection, and so are not watched.
var pgxNoConnect = []string{"github.com/jackc/pgx/v5/pgtype"}

// pgxRule reports whether the database rule watches import path ip and, if
// so, the closed list of identifiers a file outside the seams may use.
func pgxRule(ip string) (allowed []string, watched bool) {
	if a, ok := pgxAllowed[ip]; ok {
		return a, true
	}
	if slices.Contains(pgxNoConnect, ip) {
		return nil, false
	}
	for _, m := range pgxModules {
		if strings.HasPrefix(ip, m+"/") {
			return nil, true
		}
	}
	return nil, false
}

// pgxSeamIdent is the dialAllow identifier that exempts one file from the
// pgxAllowed rule.
const pgxSeamIdent = "pgx and migrate routes"

// pkgName is the name an unaliased import of ip binds: its last element, or
// the one before it for a major-version suffix (".../pgx/v5" binds pgx).
func pkgName(ip string) string {
	base := path.Base(ip)
	if len(base) > 1 && base[0] == 'v' && strings.Trim(base[1:], "0123456789") == "" {
		return path.Base(path.Dir(ip))
	}
	return base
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
	// the seams that build a database config or connection from a URL: the
	// refusing test pool config, and the production pool and migrate command
	{"internal/testnet/pgx.go", pgxSeamIdent},
	{"cmd/app/main.go", pgxSeamIdent},
	{"cmd/app/migrate.go", pgxSeamIdent},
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
	inEmail := strings.HasPrefix(rel, "internal/email/")
	mailerRule := isTest && !inEmail
	emailTestRule := isTest && inEmail

	// local name -> import path of the watched packages this file imports
	local := map[string]string{}
	for _, imp := range f.Imports {
		ip, uerr := strconv.Unquote(imp.Path.Value)
		if uerr != nil {
			return nil, nil, uerr
		}
		_, watched := nonDialing[ip]
		if _, isPgx := pgxRule(ip); isPgx {
			watched = true
		}
		// The email import is watched in every test file: outside internal/email
		// by the mailer rule, inside it by the email-test rule.
		if !watched && (!isTest || ip != emailPath) {
			continue
		}
		name := pkgName(ip)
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

	if emailTestRule {
		bad = append(bad, emailTestMailerViolations(f, local, emailPath, pos)...)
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
			if mailerRule && (ident == "NewSMTPMailer" || ident == "SMTPMailer") {
				bad = append(bad, fmt.Sprintf("%s: email.%s in a test file: %s", pos(sel), ident, mailerRuleMsg))
			}
			return true
		}
		if allowed, isPgx := pgxRule(ip); isPgx {
			if slices.Contains(allowed, ident) {
				return true
			}
			if a := (dialAllow{File: rel, Ident: pgxSeamIdent}); slices.Contains(allow, a) {
				used = append(used, a)
				return true
			}
			bad = append(bad, fmt.Sprintf("%s: %s.%s is not on the pgxAllowed list: it can connect, parse a URL or open outside the testnet seam (use testnet.NewPool or testnet.PoolConfig, or add it to pgxAllowed after review)", pos(sel), pkgName(ip), ident))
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

const emailTestRuleMsg = "internal/email tests build the mailer only as NewSMTPMailer(...).WithDial(dial), so its default (real) dial never runs"

// emailTestMailerViolations holds internal/email's own test files to the
// mailer rule by default: the only allowed use of NewSMTPMailer is as the
// call WithDial is chained onto in the same expression
// (NewSMTPMailer(...).WithDial(dial)), and SMTPMailer may appear only behind a
// pointer (*SMTPMailer), never as a value, literal or new(SMTPMailer). Anything
// else (a mailer built and sent without WithDial, WithDial on a later line, a
// function value of NewSMTPMailer) is refused, because it could Send through
// the default net.Dialer. Both the in-package (bare identifier) and the
// external email_test (selector) spellings are resolved.
func emailTestMailerViolations(f *ast.File, local map[string]string, emailPath string, pos func(ast.Node) string) []string {
	// A file in internal/email that is not the external _test package is the
	// email package itself, where the mailer is named by bare identifiers.
	inPkg := !strings.HasSuffix(f.Name.Name, "_test")
	// refName returns the mailer identifier e names, or "".
	refName := func(e ast.Expr) string {
		switch x := e.(type) {
		case *ast.Ident:
			if inPkg && (x.Name == "NewSMTPMailer" || x.Name == "SMTPMailer") {
				return x.Name
			}
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && local[id.Name] == emailPath &&
				(x.Sel.Name == "NewSMTPMailer" || x.Sel.Name == "SMTPMailer") {
				return x.Sel.Name
			}
		}
		return ""
	}

	ok := map[ast.Expr]bool{}   // references in an allowed position
	skip := map[ast.Expr]bool{} // Sel idents of selectors, judged with their selector
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if s, isSel := x.Fun.(*ast.SelectorExpr); isSel && s.Sel.Name == "WithDial" {
				if inner, isCall := s.X.(*ast.CallExpr); isCall && refName(inner.Fun) == "NewSMTPMailer" {
					ok[inner.Fun] = true
				}
			}
		case *ast.StarExpr:
			if refName(x.X) == "SMTPMailer" {
				ok[x.X] = true
			}
		case *ast.SelectorExpr:
			skip[x.Sel] = true
		}
		return true
	})

	var bad []string
	ast.Inspect(f, func(n ast.Node) bool {
		e, isExpr := n.(ast.Expr)
		if !isExpr || skip[e] {
			return true
		}
		name := refName(e)
		if name == "" || ok[e] {
			return true
		}
		bad = append(bad, fmt.Sprintf("%s: %s outside NewSMTPMailer(...).WithDial(dial): %s", pos(e), name, emailTestRuleMsg))
		return true
	})
	return bad
}

// walkAllGoFiles calls visit for every .go file under root whatever its build
// constraints, filename GOOS/GOARCH suffix or tags: a source policy that must
// hold under any build sees every file, not only those one tag set selects.
// It skips the same directories as walkGoFiles.
func walkAllGoFiles(root string, visit func(abs, rel string) error) error {
	return walkGoTree(root, func(string, string) (bool, error) { return true, nil }, visit)
}

// scanDials runs dialViolations over every Go file under root, whatever its
// build constraints, tags or GOOS/GOARCH filename suffix (a file only an
// opt-in tag selects can still dial when that tag is used), and returns the
// messages and the allow entries used.
func scanDials(root, module string, allow []dialAllow) (bad []string, used []dialAllow, files int, err error) {
	err = walkAllGoFiles(root, func(p, rel string) error {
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
	pgxSeam := []dialAllow{{"internal/testnet/pgx.go", pgxSeamIdent}}
	const (
		pgxImp     = `"github.com/jackc/pgx/v5"`
		poolImp    = `"github.com/jackc/pgx/v5/pgxpool"`
		connImp    = `"github.com/jackc/pgx/v5/pgconn"`
		stdlibImp  = `"github.com/jackc/pgx/v5/stdlib"`
		migrateImp = `"github.com/golang-migrate/migrate/v4"`
		testnetImp = `"example.com/chorus/internal/testnet"`
	)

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
		// typed dials and datagram listeners (whose conn can WriteTo any address) stay refused
		{name: "net.DialUDP", rel: "internal/x/a_test.go", src: imp(`var _ = net.DialUDP`, `"net"`), want: []string{"net.DialUDP"}},
		{name: "net.DialUnix", rel: "internal/x/a_test.go", src: imp(`var _ = net.DialUnix`, `"net"`), want: []string{"net.DialUnix"}},
		{name: "net.DialIP", rel: "internal/x/a_test.go", src: imp(`var _ = net.DialIP`, `"net"`), want: []string{"net.DialIP"}},
		{name: "net.ListenUDP", rel: "internal/x/a_test.go", src: imp(`var _ = net.ListenUDP`, `"net"`), want: []string{"net.ListenUDP"}},
		{name: "net.ListenPacket", rel: "internal/x/a_test.go", src: imp(`var _ = net.ListenPacket`, `"net"`), want: []string{"net.ListenPacket"}},
		{name: "net.ListenMulticastUDP", rel: "internal/x/a_test.go", src: imp(`var _ = net.ListenMulticastUDP`, `"net"`), want: []string{"net.ListenMulticastUDP"}},
		{name: "net.ListenUnixgram", rel: "internal/x/a_test.go", src: imp(`var _ = net.ListenUnixgram`, `"net"`), want: []string{"net.ListenUnixgram"}},
		{name: "net.ListenConfig value", rel: "internal/x/a_test.go", src: imp(`var _ net.ListenConfig`, `"net"`), want: []string{"net.ListenConfig"}},
		{name: "listen-only next to a typed dial", rel: "internal/x/a_test.go", src: imp("var _, _ = net.ListenTCP(\"tcp\", nil)\nvar _ = net.DialTCP", `"net"`), want: []string{"net.DialTCP"}},
		// allowed forms
		{name: "smtp.NewClient", rel: "internal/x/a.go", src: imp(`var _ = smtp.NewClient`, `"net/smtp"`)},
		{name: "net.SplitHostPort", rel: "internal/x/a.go", src: imp(`var _, _, _ = net.SplitHostPort("h:1")`, `"net"`)},
		{name: "net.Conn and net.Listen", rel: "internal/x/a_test.go", src: imp("var _ net.Conn\nvar _, _ = net.Listen(\"tcp\", \"127.0.0.1:0\")", `"net"`)},
		{name: "typed stream listeners only accept", rel: "internal/x/a_test.go", src: imp("var _, _ = net.ListenTCP(\"tcp\", &net.TCPAddr{})\nvar _ *net.TCPListener\nvar _, _ = net.ListenUnix(\"unix\", nil)\nvar _ *net.UnixListener", `"net"`)},
		{name: "tls.Config", rel: "internal/x/a.go", src: imp(`var _ = &tls.Config{MinVersion: tls.VersionTLS12}`, `"crypto/tls"`)},
		{name: "aliased allowed identifier", rel: "internal/x/a.go", src: imp(`var _ n.Conn`, `n "net"`)},
		{name: "blank import", rel: "internal/x/a.go", src: imp(``, `_ "net"`)},
		{name: "allow-listed file's net.Dialer", rel: "internal/email/mailer.go", src: imp(`var _ = &net.Dialer{}`, `"net"`), allow: mailerAllow},
		{name: "a field named like a package is not a package", rel: "internal/x/a.go", src: imp("type s struct{ net struct{ Dial int } }\nvar _ = s{}.net.Dial", `"net"`)},
		{name: "systest is excluded", rel: "systest/a_test.go", src: imp(`var _ = net.Dial`, `"net"`)},

		// claim 2.6/2.7: the database and migrate packages forbid by default
		{name: "pgxpool.New", rel: "internal/x/a_integration_test.go", src: imp(`var _ = pgxpool.New`, poolImp), want: []string{"pgxpool.New "}},
		{name: "pgx.Connect", rel: "internal/x/a_test.go", src: imp(`var _ = pgx.Connect`, pgxImp), want: []string{"pgx.Connect "}},
		{name: "pgx.ConnectWithOptions", rel: "internal/x/a_test.go", src: imp(`var _ = pgx.ConnectWithOptions`, pgxImp), want: []string{"pgx.ConnectWithOptions"}},
		{name: "pgx.ParseConfig", rel: "internal/x/a_test.go", src: imp(`var _, _ = pgx.ParseConfig("u")`, pgxImp), want: []string{"pgx.ParseConfig "}},
		{name: "pgx.ParseConfigWithOptions", rel: "internal/x/a_test.go", src: imp(`var _ = pgx.ParseConfigWithOptions`, pgxImp), want: []string{"pgx.ParseConfigWithOptions"}},
		{name: "pgxpool.ParseConfig", rel: "internal/x/a_test.go", src: imp(`var _, _ = pgxpool.ParseConfig("u")`, poolImp), want: []string{"pgxpool.ParseConfig"}},
		{name: "pgxpool.NewWithOptions", rel: "internal/x/a_test.go", src: imp(`var _ = pgxpool.NewWithOptions`, poolImp), want: []string{"pgxpool.NewWithOptions"}},
		{name: "pgconn.Connect", rel: "internal/x/a_test.go", src: imp(`var _ = pgconn.Connect`, connImp), want: []string{"pgconn.Connect "}},
		{name: "pgconn.ConnectWithOptions", rel: "internal/x/a_test.go", src: imp(`var _ = pgconn.ConnectWithOptions`, connImp), want: []string{"pgconn.ConnectWithOptions"}},
		{name: "pgconn.ParseConfig", rel: "internal/x/a_test.go", src: imp(`var _ = pgconn.ParseConfig`, connImp), want: []string{"pgconn.ParseConfig "}},
		{name: "pgconn.ParseConfigWithOptions", rel: "internal/x/a_test.go", src: imp(`var _ = pgconn.ParseConfigWithOptions`, connImp), want: []string{"pgconn.ParseConfigWithOptions"}},
		{name: "migrate.New", rel: "internal/x/a_test.go", src: imp(`var _ = migrate.New`, migrateImp), want: []string{"migrate.New "}},
		{name: "sql.Open", rel: "internal/x/a_test.go", src: imp(`var _, _ = sql.Open("pgx", "u")`, `"database/sql"`), want: []string{"sql.Open"}},
		{name: "stdlib.RegisterConnConfig", rel: "internal/x/a_test.go", src: imp(`var _ = stdlib.RegisterConnConfig`, stdlibImp), want: []string{"stdlib.RegisterConnConfig"}},
		{name: "aliased pgxpool import", rel: "internal/x/a_test.go", src: imp(`var _ = pp.New`, `pp `+poolImp), want: []string{"pgxpool.New "}},
		{name: "dot-import of pgx", rel: "internal/x/a_test.go", src: imp(`var _ = Connect`, `. `+pgxImp), want: []string{"dot-import"}},
		{name: "dot-import of migrate", rel: "internal/x/a_test.go", src: imp(`var _ = New`, `. `+migrateImp), want: []string{"dot-import"}},
		{name: "uncalled function value from pgx.Connect", rel: "internal/x/a_test.go", src: imp(`var connect = pgx.Connect`, pgxImp), want: []string{"pgx.Connect "}},
		{name: "identifier not on the allowed list", rel: "internal/x/a_test.go", src: imp(`var _ = pgx.BrandNewConnectRoute`, pgxImp), want: []string{"pgx.BrandNewConnectRoute"}},
		{name: "pgx driver identifier not on the allowed list", rel: "internal/x/a_test.go", src: imp(`var _ = pgxmigrate.Open`, `pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"`), want: []string{"pgx.Open"}},
		{name: "allow entry for another file does not exempt", rel: "internal/x/a_test.go", src: imp(`var _ = pgxpool.New`, poolImp), allow: pgxSeam, want: []string{"pgxpool.New "}},
		{name: "two database violations", rel: "internal/x/a_test.go", src: imp("var _ = pgx.Connect\nvar _ = pgxpool.New", pgxImp, poolImp), want: []string{"pgx.Connect ", "pgxpool.New "}},
		// every other package of the pgx and migrate modules is closed by default
		{name: "migrate database.Open", rel: "internal/x/a_test.go", src: imp(`var _, _ = database.Open("pgx5://u@h/db")`, `"github.com/golang-migrate/migrate/v4/database"`), want: []string{"database.Open"}},
		{name: "aliased migrate database.Open", rel: "internal/x/a_test.go", src: imp(`var _ = mdb.Open`, `mdb "github.com/golang-migrate/migrate/v4/database"`), want: []string{"database.Open"}},
		{name: "migrate source.Open", rel: "internal/x/a_test.go", src: imp(`var _ = source.Open`, `"github.com/golang-migrate/migrate/v4/source"`), want: []string{"source.Open"}},
		{name: "another migrate driver", rel: "internal/x/a_test.go", src: imp(`var _ = postgres.WithInstance`, `"github.com/golang-migrate/migrate/v4/database/postgres"`), want: []string{"postgres.WithInstance"}},
		{name: "pgx driver Postgres.Open route", rel: "internal/x/a_test.go", src: imp(`var _ pgxmigrate.Postgres`, `pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"`), want: []string{"pgx.Postgres"}},
		{name: "a pgx subpackage nobody listed", rel: "internal/x/a_test.go", src: imp(`var _ = pgproto3.NewFrontend`, `"github.com/jackc/pgx/v5/pgproto3"`), want: []string{"pgproto3.NewFrontend"}},
		{name: "dot-import of migrate database", rel: "internal/x/a_test.go", src: imp(`var _ = Open`, `. "github.com/golang-migrate/migrate/v4/database"`), want: []string{"dot-import"}},
		{name: "iofs identifier not on the list", rel: "internal/x/a_test.go", src: imp(`var _ = iofs.WithInstance`, `"github.com/golang-migrate/migrate/v4/source/iofs"`), want: []string{"iofs.WithInstance"}},

		// the database routes that take a built config pass
		{name: "testnet.NewPool", rel: "internal/x/a_integration_test.go", src: imp(`var _ = testnet.NewPool`, testnetImp)},
		{name: "testnet.PoolConfig with pgxpool.NewWithConfig", rel: "internal/x/a_integration_test.go", src: imp("var _ = testnet.PoolConfig\nvar _ = pgxpool.NewWithConfig\nvar _ *pgxpool.Pool", testnetImp, poolImp)},
		{name: "pgx.ConnectConfig on a Copy of a pool config", rel: "internal/x/a_integration_test.go", src: imp("func f(p *pgxpool.Pool) { _, _ = pgx.ConnectConfig(nil, p.Config().ConnConfig.Copy()) }", pgxImp, poolImp)},
		{name: "stdlib.OpenDB on a config", rel: "internal/x/a.go", src: imp(`var _ = stdlib.OpenDB`, stdlibImp)},
		{name: "migrate.NewWithInstance", rel: "internal/x/a.go", src: imp(`var _ = migrate.NewWithInstance`, migrateImp)},
		{name: "pgxmigrate.WithInstance", rel: "internal/x/a.go", src: imp(`var _ = pgxmigrate.WithInstance`, `pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"`)},
		{name: "database types and sentinels", rel: "internal/x/a.go", src: imp("var _ = pgx.ErrNoRows\nvar _ *pgconn.PgError\nvar _ = migrate.ErrNoChange\nvar _ pgx.Tx", pgxImp, connImp, migrateImp)},
		{name: "forbidden call inside an allow-listed file", rel: "internal/testnet/pgx.go", src: imp(`var _, _ = pgxpool.ParseConfig("u")`, poolImp), allow: pgxSeam},
		{name: "systest database use is excluded", rel: "systest/a_test.go", src: imp(`var _ = pgx.Connect`, pgxImp)},
		{name: "iofs.New builds a source from an fs.FS", rel: "cmd/app/migrate_test.go", src: imp(`var _, _ = iofs.New(nil, ".")`, `"github.com/golang-migrate/migrate/v4/source/iofs"`)},
		{name: "pgtype value types are not watched", rel: "internal/x/a.go", src: imp(`var _ pgtype.Text`, `"github.com/jackc/pgx/v5/pgtype"`)},
		{name: "blank import of a migrate driver", rel: "internal/x/a.go", src: imp(``, `_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"`)},

		// claim 1.11: tests outside internal/email never build the real mailer
		{name: "app test wires NewSMTPMailer", rel: "internal/app/a_test.go", src: imp(`var _ = email.NewSMTPMailer`, `"example.com/chorus/internal/email"`), want: []string{"email.NewSMTPMailer"}},
		{name: "http test names SMTPMailer", rel: "internal/http/a_integration_test.go", src: imp(`var _ *email.SMTPMailer`, `"example.com/chorus/internal/email"`), want: []string{"email.SMTPMailer"}},
		{name: "aliased email import", rel: "internal/app/a_test.go", src: imp(`var _ = mail.NewSMTPMailer`, `mail "example.com/chorus/internal/email"`), want: []string{"email.NewSMTPMailer"}},
		{name: "dot-imported email package", rel: "internal/app/a_test.go", src: imp(`var _ = NewSMTPMailer`, `. "example.com/chorus/internal/email"`), want: []string{"dot-import"}},
		{name: "external test package outside email", rel: "internal/http/handlers/a_test.go", src: "package handlers_test\n\nimport \"example.com/chorus/internal/email\"\n\nvar _ = email.NewSMTPMailer\n", want: []string{"email.NewSMTPMailer"}},
		{name: "email tests may use the mailer with an injected dial", rel: "internal/email/mailer_test.go", src: imp("var _ = NewSMTPMailer(\"h\", \"25\", \"\", \"\", \"f\", \"n\").WithDial(nil)\nfunc f(m *SMTPMailer) {}")},
		{name: "email external test package may use the mailer with an injected dial", rel: "internal/email/x_test.go", src: "package email_test\n\nimport \"example.com/chorus/internal/email\"\n\nvar _ = email.NewSMTPMailer(\"h\", \"25\", \"\", \"\", \"f\", \"n\").WithDial(nil)\nvar _ *email.SMTPMailer\n"},
		{name: "email production file is not held to the test rule", rel: "internal/email/mailer.go", src: "package email\n\nvar _ = NewSMTPMailer\nvar _ SMTPMailer\n"},

		// internal/email's own tests: the real mailer only with WithDial chained on
		{name: "email test sends through the default dial", rel: "internal/email/mailer_test.go", src: imp(`func f() error { return NewSMTPMailer("smtp.example.com", "25", "", "", "f", "n").Send("t", "s", "h", "x") }`), want: []string{"NewSMTPMailer outside"}},
		{name: "email test builds then sends without WithDial", rel: "internal/email/mailer_test.go", src: imp("func f() error {\n\tm := NewSMTPMailer(\"h\", \"25\", \"\", \"\", \"f\", \"n\")\n\treturn m.Send(\"t\", \"s\", \"h\", \"x\")\n}"), want: []string{"NewSMTPMailer outside"}},
		{name: "email test adds WithDial on a later statement", rel: "internal/email/mailer_test.go", src: imp("func f() {\n\tm := NewSMTPMailer(\"h\", \"25\", \"\", \"\", \"f\", \"n\")\n\tm.WithDial(nil)\n}"), want: []string{"NewSMTPMailer outside"}},
		{name: "email test takes NewSMTPMailer as a value", rel: "internal/email/mailer_test.go", src: imp(`var _ = NewSMTPMailer`), want: []string{"NewSMTPMailer outside"}},
		{name: "email test builds an SMTPMailer literal", rel: "internal/email/mailer_test.go", src: imp(`var _ = &SMTPMailer{}`), want: []string{"SMTPMailer outside"}},
		{name: "email test builds new(SMTPMailer)", rel: "internal/email/mailer_test.go", src: imp(`var _ = new(SMTPMailer)`), want: []string{"SMTPMailer outside"}},
		{name: "email test holds an SMTPMailer value", rel: "internal/email/mailer_test.go", src: imp(`var _ SMTPMailer`), want: []string{"SMTPMailer outside"}},
		{name: "email external test sends through the default dial", rel: "internal/email/x_test.go", src: "package email_test\n\nimport \"example.com/chorus/internal/email\"\n\nvar _ = email.NewSMTPMailer(\"h\", \"25\", \"\", \"\", \"f\", \"n\").Send(\"t\", \"s\", \"h\", \"x\")\n", want: []string{"NewSMTPMailer outside"}},
		{name: "email external test, aliased import, no WithDial", rel: "internal/email/x_test.go", src: "package email_test\n\nimport mail \"example.com/chorus/internal/email\"\n\nvar _ = mail.NewSMTPMailer(\"h\", \"25\", \"\", \"\", \"f\", \"n\")\n", want: []string{"NewSMTPMailer outside"}},
		{name: "email external test dot-imports email", rel: "internal/email/x_test.go", src: "package email_test\n\nimport . \"example.com/chorus/internal/email\"\n\nvar _ = NewSMTPMailer\n", want: []string{"dot-import"}},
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

	t.Run("fixture: pgx seam entry used is reported", func(t *testing.T) {
		_, used, err := dialViolations("internal/testnet/pgx.go", module, imp(`var _, _ = pgxpool.ParseConfig("u")`, poolImp), pgxSeam)
		if err != nil || len(used) != 1 || used[0] != pgxSeam[0] {
			t.Errorf("want the pgx seam entry reported used, got %v, %v", used, err)
		}
	})

	t.Run("fixture: unparsable source is an error, not clean", func(t *testing.T) {
		if _, _, err := dialViolations("internal/x/a.go", module, "package p\nfunc (", nil); err == nil {
			t.Error("want a parse error")
		}
	})

	// The tree scan reads files no tag set selects: an opt-in tag, an ignore
	// constraint and a foreign GOOS/GOARCH suffix are all scanned, through the
	// real walk, not only the pure checker.
	t.Run("fixture: tree scan ignores build constraints", func(t *testing.T) {
		dir := t.TempDir()
		files := map[string]string{
			"internal/x/opt_test.go":      "//go:build someoptintag\n\n" + imp(`var _ = pgx.Connect`, pgxImp),
			"internal/x/ignored.go":       "//go:build ignore\n\n" + imp(`var _ = database.Open`, `"github.com/golang-migrate/migrate/v4/database"`),
			"internal/x/plan9_mips64.go":  imp(`var _ = net.Dial`, `"net"`),
			"internal/x/clean_windows.go": imp(`var _ = pgx.ErrNoRows`, pgxImp),
			"systest/x/excluded_test.go":  "//go:build systest\n\n" + imp(`var _ = pgx.Connect`, pgxImp),
			"internal/x/testdata/skip.go": imp(`var _ = net.Dial`, `"net"`),
			"internal/x/notgo.txt":        "pgx.Connect",
		}
		for rel, src := range files {
			p := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		bad, _, n, err := scanDials(dir, module, nil)
		if err != nil {
			t.Fatal(err)
		}
		if n != 4 {
			t.Errorf("scanned %d files, want 4 (systest, testdata and non-Go excluded)", n)
		}
		sort.Strings(bad)
		want := []string{"internal/x/ignored.go:", "internal/x/opt_test.go:", "internal/x/plan9_mips64.go:"}
		if len(bad) != len(want) {
			t.Fatalf("want %d violations, got %d: %v", len(want), len(bad), bad)
		}
		for i, w := range want {
			if !strings.HasPrefix(bad[i], w) {
				t.Errorf("violation %d = %q, want it in %s", i, bad[i], w)
			}
		}
	})

	// The real tree: every .go file, whatever its build constraints.
	root, mod := moduleRoot(t)
	usedAll := map[dialAllow]bool{}
	t.Run("tree: every file under any build constraint", func(t *testing.T) {
		bad, used, files, err := scanDials(root, mod, dialAllowList)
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
