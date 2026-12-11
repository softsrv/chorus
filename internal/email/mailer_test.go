package email

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/softsrv/chorus/internal/testnet"
)

// fakeSMTP is an in-process SMTP server on a loopback listener. It records the
// commands it receives and reports the end of the connection on done.
type fakeSMTP struct {
	ln        net.Listener
	tlsConfig *tls.Config // when set, STARTTLS is offered
	rcptReply string      // reply to RCPT; default 250
	silent    bool        // accept the connection and never reply

	mu       sync.Mutex
	commands []string
	body     string
	done     chan error // nil when the client closed cleanly (EOF), else the read error
}

func startFakeSMTP(t *testing.T, f *fakeSMTP) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f.ln = ln
	f.done = make(chan error, 1)
	if f.rcptReply == "" {
		f.rcptReply = "250 ok"
	}
	t.Cleanup(func() {
		if err := ln.Close(); err != nil {
			t.Errorf("close listener: %v", err)
		}
	})
	go f.serve()
	return f
}

func (f *fakeSMTP) hostPort(t *testing.T) (string, string) {
	t.Helper()
	host, port, err := net.SplitHostPort(f.ln.Addr().String())
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	return host, port
}

func (f *fakeSMTP) record(cmd string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, cmd)
}

func (f *fakeSMTP) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.commands...)
}

func (f *fakeSMTP) serve() {
	conn, err := f.ln.Accept()
	if err != nil {
		return
	}
	defer func() {
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return
		}
	}()
	if f.silent {
		// Hold the connection until the client gives up.
		_, err := bufio.NewReader(conn).ReadByte()
		f.done <- err
		return
	}
	f.done <- f.talk(conn)
}

// talk speaks SMTP until the client quits or the connection ends; the returned
// error is what ended the read (io.EOF is mapped to nil by eofToNil).
func (f *fakeSMTP) talk(conn net.Conn) error {
	rw := conn
	tp := textproto.NewConn(rw)
	reply := func(s string) {
		if err := tp.PrintfLine("%s", s); err != nil {
			return
		}
	}
	reply("220 fake ESMTP")
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return err
		}
		f.record(line)
		cmd := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(cmd, "EHLO"):
			offerTLS := f.tlsConfig != nil
			_, isTLS := rw.(*tls.Conn)
			if offerTLS && !isTLS {
				reply("250-fake")
				reply("250 STARTTLS")
			} else {
				reply("250-fake")
				reply("250 AUTH PLAIN")
			}
		case cmd == "STARTTLS":
			reply("220 go ahead")
			tlsConn := tls.Server(conn, f.tlsConfig)
			if err := tlsConn.Handshake(); err != nil {
				return err
			}
			rw = tlsConn
			tp = textproto.NewConn(rw)
		case strings.HasPrefix(cmd, "AUTH PLAIN"):
			reply("235 ok")
		case strings.HasPrefix(cmd, "MAIL FROM"):
			reply("250 ok")
		case strings.HasPrefix(cmd, "RCPT TO"):
			reply(f.rcptReply)
		case cmd == "DATA":
			reply("354 go")
			body, err := tp.ReadDotLines()
			if err != nil {
				return err
			}
			f.mu.Lock()
			f.body = strings.Join(body, "\n")
			f.mu.Unlock()
			reply("250 queued")
		case cmd == "QUIT":
			reply("221 bye")
			// Wait for the client to close: EOF means it did.
			if _, err := tp.ReadLine(); err != nil {
				return eofToNil(err)
			}
			return nil
		case cmd == "RSET":
			reply("250 ok")
		default:
			reply("500 unknown")
		}
	}
}

func eofToNil(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (f *fakeSMTP) waitDone(t *testing.T) error {
	t.Helper()
	select {
	case err := <-f.done:
		return eofToNil(err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the fake server to see the connection end")
		return nil
	}
}

func (f *fakeSMTP) mailer(t *testing.T, username string) *SMTPMailer {
	t.Helper()
	host, port := f.hostPort(t)
	m := NewSMTPMailer(host, port, username, "pw", "from@chorus.test", "Chorus").WithDial(testnet.DialContext)
	m.timeout = 5 * time.Second
	return m
}

func TestSendRefusesExternalHost(t *testing.T) {
	for _, host := range []string{"192.0.2.1", "smtp.example.com"} {
		m := NewSMTPMailer(host, "25", "", "", "from@chorus.test", "Chorus").WithDial(testnet.DialContext)
		start := time.Now()
		err := m.Send("to@chorus.test", "s", "<p>h</p>", "t")
		if !errors.Is(err, testnet.ErrExternalDial) {
			t.Errorf("%s: want ErrExternalDial, got %v", host, err)
		}
		if err != nil && !strings.Contains(err.Error(), host) {
			t.Errorf("%s: error should name the host: %v", host, err)
		}
		if time.Since(start) > time.Second {
			t.Errorf("%s: refusal took %v, expected immediate", host, time.Since(start))
		}
	}
}

func TestSendDeliversOverLoopback(t *testing.T) {
	cases := []struct {
		name     string
		username string
		wantAuth bool
	}{
		{"no username skips auth", "", false},
		{"username authenticates with AUTH PLAIN", "user", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := startFakeSMTP(t, &fakeSMTP{})
			m := f.mailer(t, tc.username)
			if err := m.Send("to@chorus.test", "Hello", "<b>html part</b>", "plain part"); err != nil {
				t.Fatalf("Send: %v", err)
			}
			if err := f.waitDone(t); err != nil {
				t.Fatalf("connection did not end cleanly: %v", err)
			}
			cmds := f.seen()
			var authIdx, mailIdx = -1, -1
			var gotMail, gotRcpt bool
			for i, c := range cmds {
				switch {
				case strings.HasPrefix(c, "AUTH PLAIN"):
					authIdx = i
					enc := strings.TrimSpace(strings.TrimPrefix(c, "AUTH PLAIN"))
					raw, err := base64.StdEncoding.DecodeString(enc)
					if err != nil || string(raw) != "\x00user\x00pw" {
						t.Errorf("unexpected AUTH PLAIN payload %q (%v)", raw, err)
					}
				case strings.HasPrefix(c, "MAIL FROM:<from@chorus.test>"):
					gotMail, mailIdx = true, i
				case c == "RCPT TO:<to@chorus.test>":
					gotRcpt = true
				}
			}
			if !gotMail || !gotRcpt {
				t.Errorf("want MAIL FROM and RCPT TO, got %v", cmds)
			}
			if tc.wantAuth && (authIdx < 0 || authIdx > mailIdx) {
				t.Errorf("want AUTH PLAIN before MAIL FROM, got %v", cmds)
			}
			if !tc.wantAuth && authIdx >= 0 {
				t.Errorf("no username: auth must be skipped, got %v", cmds)
			}
			f.mu.Lock()
			body := f.body
			f.mu.Unlock()
			for _, want := range []string{"Content-Type: text/plain", "plain part", "Content-Type: text/html", "<b>html part</b>", "To: to@chorus.test"} {
				if !strings.Contains(body, want) {
					t.Errorf("body missing %q:\n%s", want, body)
				}
			}
		})
	}
}

func TestSendRefusesCRLFAddressesWithoutDialing(t *testing.T) {
	dialed := false
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = true
		return nil, errors.New("must not dial")
	}
	m := NewSMTPMailer("127.0.0.1", "25", "", "", "from@chorus.test", "Chorus").WithDial(dial)
	if err := m.Send("a@b.c\r\nRCPT TO:<x@y.z>", "s", "h", "t"); err == nil {
		t.Error("CRLF in the recipient: want an error")
	}
	if err := m.Send("a@b.c\nRCPT TO:<x@y.z>", "s", "h", "t"); err == nil {
		t.Error("LF in the recipient: want an error")
	}
	bad := NewSMTPMailer("127.0.0.1", "25", "", "", "f@b.c\r\nRCPT TO:<x@y.z>", "Chorus").WithDial(dial)
	if err := bad.Send("to@chorus.test", "s", "h", "t"); err == nil {
		t.Error("CRLF in the from-address: want an error")
	}
	if dialed {
		t.Error("Send dialed despite a CR/LF address")
	}
}

func TestSendIsBoundedByTimeout(t *testing.T) {
	f := startFakeSMTP(t, &fakeSMTP{silent: true})
	m := f.mailer(t, "")
	m.timeout = 300 * time.Millisecond

	start := time.Now()
	err := m.Send("to@chorus.test", "s", "h", "t")
	if err == nil {
		t.Fatal("want an error from a server that never replies")
	}
	if elapsed := time.Since(start); elapsed > m.timeout+timeoutSlack {
		t.Errorf("Send took %v, want it bounded by the %v timeout", elapsed, m.timeout)
	}
	// waitDone fails the test unless the server sees the connection end (EOF).
	if err := f.waitDone(t); err != nil {
		t.Errorf("server should see the client close the connection: %v", err)
	}
}

// timeoutSlack is how far past the configured timeout Send may return: room
// for scheduling under -race, well short of a second full timeout window.
const timeoutSlack = 200 * time.Millisecond

// A slow dial uses up most of the timeout; the exchange gets only what is left,
// never a fresh window, so dial plus exchange stays within one timeout.
func TestSendTimeoutBoundsDialAndExchangeTogether(t *testing.T) {
	f := startFakeSMTP(t, &fakeSMTP{silent: true})
	m := f.mailer(t, "")
	m.timeout = 600 * time.Millisecond
	const dialDelay = 450 * time.Millisecond
	m.WithDial(func(ctx context.Context, network, addr string) (net.Conn, error) {
		select {
		case <-time.After(dialDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return testnet.DialContext(ctx, network, addr)
	})

	start := time.Now()
	err := m.Send("to@chorus.test", "s", "h", "t")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("want an error from a server that never replies")
	}
	// A fresh exchange window after the dial would take dialDelay+timeout (1.05s).
	if elapsed > m.timeout+timeoutSlack {
		t.Errorf("Send took %v; dial plus exchange must stay within the %v timeout", elapsed, m.timeout)
	}
	if elapsed < dialDelay {
		t.Errorf("Send took %v, less than the %v dial: the slow dial was not exercised", elapsed, dialDelay)
	}
	if err := f.waitDone(t); err != nil {
		t.Errorf("server should see the client close the connection: %v", err)
	}
}

func TestSendClosesConnectionWhenServerRejects(t *testing.T) {
	f := startFakeSMTP(t, &fakeSMTP{rcptReply: "550 no such user"})
	m := f.mailer(t, "")
	err := m.Send("to@chorus.test", "s", "h", "t")
	if err == nil || !strings.Contains(err.Error(), "550") {
		t.Fatalf("want a 550 error, got %v", err)
	}
	// The server read until EOF: the client closed the connection.
	if derr := f.waitDone(t); derr != nil {
		t.Errorf("server did not see a clean close: %v", derr)
	}
}

func TestSendNegotiatesStartTLS(t *testing.T) {
	cert := selfSignedCert(t)
	pool := x509.NewCertPool()
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	pool.AddCert(leaf)

	f := startFakeSMTP(t, &fakeSMTP{tlsConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}})
	m := f.mailer(t, "")
	m.tlsConfig = &tls.Config{RootCAs: pool, ServerName: "localhost", MinVersion: tls.VersionTLS12}
	if err := m.Send("to@chorus.test", "s", "<i>h</i>", "t"); err != nil {
		t.Fatalf("Send over STARTTLS: %v", err)
	}
	if err := f.waitDone(t); err != nil {
		t.Fatalf("connection did not end cleanly: %v", err)
	}
	cmds := f.seen()
	var sawStartTLS, sawMailAfter bool
	for _, c := range cmds {
		if c == "STARTTLS" {
			sawStartTLS = true
		}
		if sawStartTLS && strings.HasPrefix(c, "MAIL FROM") {
			sawMailAfter = true
		}
	}
	if !sawStartTLS || !sawMailAfter {
		t.Errorf("want STARTTLS then MAIL FROM, got %v", cmds)
	}
}

func selfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
