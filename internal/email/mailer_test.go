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
	"fmt"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/softsrv/chorus/internal/testnet"
)

const (
	smtpFixtureLimit = 3 * time.Second
	sender           = "sender@example.test"
	recipient        = "recipient@example.test"
	subject          = "Loopback mail"
	htmlBody         = "<p>Hello</p>"
	textBody         = "Hello"
	fixtureUser      = "fixture-user"
	fixturePassword  = "fixture-pass"
)

var fixtureAuth = base64.StdEncoding.EncodeToString([]byte("\x00" + fixtureUser + "\x00" + fixturePassword))

func TestSMTPMailerSendDeadline(t *testing.T) {
	if got := NewSMTPMailer("", "", "", "", "", "").WithDial(testnet.DialContext).timeout; got != 30*time.Second {
		t.Fatalf("default SMTP timeout = %v, want 30s", got)
	}
	const budget = 400 * time.Millisecond
	for _, tc := range []struct {
		name   string
		script func(*smtpPeer) error
	}{
		{"greeting", func(p *smtpPeer) error {
			return p.stall()
		}},
		{"post-DATA", func(p *smtpPeer) error {
			if err := p.hello("250 loopback"); err != nil {
				return err
			}
			if _, err := p.receive(""); err != nil {
				return err
			}
			return p.stall()
		}},
		{"AUTH abort", func(p *smtpPeer) error {
			if err := p.hello("250-loopback\r\n250 AUTH PLAIN"); err != nil {
				return err
			}
			if err := p.exchange("AUTH PLAIN "+fixtureAuth, "535 authentication rejected"); err != nil {
				return err
			}
			if err := p.command("*"); err != nil {
				return err
			}
			return p.stall()
		}},
		{"TLS handshake", func(p *smtpPeer) error {
			if err := p.hello("250-loopback\r\n250 STARTTLS"); err != nil {
				return err
			}
			if err := p.exchange("STARTTLS", "220 begin TLS"); err != nil {
				return err
			}
			var record [5]byte
			if _, err := io.ReadFull(p.conn, record[:]); err != nil {
				return fmt.Errorf("read TLS record header: %w", err)
			}
			if record[0] != 22 {
				return fmt.Errorf("TLS record type = %d, want handshake", record[0])
			}
			size := int64(record[3])<<8 | int64(record[4])
			if _, err := io.CopyN(io.Discard, p.conn, size); err != nil {
				return fmt.Errorf("read TLS record: %w", err)
			}
			// Withhold the handshake reply and observe transport closure.
			if _, err := io.Copy(io.Discard, p.conn); err != nil {
				return fmt.Errorf("waiting for TLS peer EOF: %w", err)
			}
			return nil
		}},
		{"cumulative", func(p *smtpPeer) error {
			// Neither pause consumes the whole budget on its own. An idle
			// timeout would receive the greeting and finish through QUIT.
			const pause = 5 * budget / 8
			time.Sleep(pause)
			if err := p.hello("250 loopback"); err != nil {
				return err
			}
			if _, err := p.receive(""); err != nil {
				return err
			}
			if err := p.reply("250 queued"); err != nil {
				return err
			}
			if err := p.command("QUIT"); err != nil {
				return err
			}
			if err := p.conn.SetReadDeadline(time.Now().Add(pause)); err != nil {
				return err
			}
			err := p.stall()
			if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() {
				return p.reply("221 bye")
			}
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, served := serveSMTP(t, tc.script)
			m.timeout = budget
			if tc.name == "AUTH abort" {
				m.host, m.username, m.password = "localhost", fixtureUser, fixturePassword
			}
			started := time.Now()
			err := sendFixtureMail(t, m, budget+500*time.Millisecond)
			if elapsed := time.Since(started); elapsed < budget || elapsed > budget+500*time.Millisecond {
				t.Errorf("Send took %v for a %v budget", elapsed, budget)
			}
			cause, ok := errors.AsType[net.Error](errors.Unwrap(err))
			if !ok || !cause.Timeout() || !strings.HasPrefix(err.Error(), "smtp send: ") {
				t.Errorf("Send error = %v, want wrapped network timeout", err)
			}
			checkSMTPScript(t, served)
		})
	}
}

// TLS close-notify sets a fresh write deadline; none of the transport's
// deadline setters should be able to extend or clear the SMTP expiry.
func TestSMTPDeadlineConnClampsDeadlines(t *testing.T) {
	expiry := time.Now().Add(time.Second)
	for _, tc := range []struct {
		name      string
		requested time.Time
		want      time.Time
	}{
		{"clear", time.Time{}, expiry},
		{"extend", expiry.Add(5 * time.Second), expiry},
		{"shorten", expiry.Add(-time.Second), expiry.Add(-time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			underlying := &deadlineRecorder{}
			conn := &smtpDeadlineConn{Conn: underlying, expiry: expiry}
			for _, setter := range []struct {
				name string
				set  func(time.Time) error
				got  *time.Time
			}{
				{"both", conn.SetDeadline, &underlying.both},
				{"read", conn.SetReadDeadline, &underlying.read},
				{"write", conn.SetWriteDeadline, &underlying.write},
			} {
				if err := setter.set(tc.requested); err != nil {
					t.Fatal(err)
				}
				if !setter.got.Equal(tc.want) {
					t.Errorf("%s deadline = %v, want %v", setter.name, *setter.got, tc.want)
				}
			}
		})
	}
}

type deadlineRecorder struct {
	net.Conn
	both, read, write time.Time
}

func (c *deadlineRecorder) SetDeadline(t time.Time) error      { c.both = t; return nil }
func (c *deadlineRecorder) SetReadDeadline(t time.Time) error  { c.read = t; return nil }
func (c *deadlineRecorder) SetWriteDeadline(t time.Time) error { c.write = t; return nil }

func TestSMTPMailerSendDelivery(t *testing.T) {
	m, served := serveSMTP(t, func(p *smtpPeer) error {
		if err := p.hello("250-loopback\r\n250 8BITMIME"); err != nil {
			return err
		}
		payload, err := p.receive(" BODY=8BITMIME")
		if err != nil {
			return err
		}
		if err := checkMailPayload(payload); err != nil {
			return err
		}
		return p.finishDelivery()
	})
	if err := sendFixtureMail(t, m, smtpFixtureLimit); err != nil {
		t.Errorf("Send: %v", err)
	}
	checkSMTPScript(t, served)
}

func checkMailPayload(payload []byte) error {
	msg, err := mail.ReadMessage(strings.NewReader(string(payload)))
	if err != nil {
		return err
	}
	for name, want := range map[string]string{
		"From": "Test Sender <" + sender + ">", "To": recipient, "Subject": subject, "MIME-Version": "1.0",
	} {
		if got := msg.Header.Get(name); got != want {
			return fmt.Errorf("header %s = %q, want %q", name, got, want)
		}
	}
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/alternative" {
		return fmt.Errorf("content type = %q, want multipart/alternative (parse error: %v)", mediaType, err)
	}
	parts := multipart.NewReader(msg.Body, params["boundary"])
	for _, want := range []struct{ contentType, body string }{
		{"text/plain; charset=utf-8", textBody},
		{"text/html; charset=utf-8", htmlBody},
	} {
		part, err := parts.NextPart()
		if err != nil {
			return err
		}
		body, err := io.ReadAll(part)
		if err != nil {
			return err
		}
		if got := part.Header.Get("Content-Type"); got != want.contentType || string(body) != want.body {
			return fmt.Errorf("part = (%q, %q), want (%q, %q)", got, body, want.contentType, want.body)
		}
	}
	if _, err := parts.NextPart(); err != io.EOF {
		return fmt.Errorf("expected exactly two MIME parts, got final read error %v", err)
	}
	return nil
}

func TestSMTPMailerSendStartTLS(t *testing.T) {
	m, served := serveSMTP(t, func(p *smtpPeer) error {
		if err := p.hello("250-loopback\r\n250-STARTTLS\r\n250 AUTH PLAIN"); err != nil {
			return err
		}
		if err := p.exchange("STARTTLS", "454 TLS unavailable"); err != nil {
			return err
		}
		return p.stall() // No AUTH or MAIL after refusal.
	})
	m.username, m.password = fixtureUser, fixturePassword
	err := sendFixtureMail(t, m, smtpFixtureLimit)
	refusal, ok := errors.AsType[*textproto.Error](errors.Unwrap(err))
	if !ok || refusal.Code != 454 || refusal.Msg != "TLS unavailable" {
		t.Errorf("Send error = %v, want wrapped SMTP 454 TLS unavailable", err)
	}
	checkSMTPScript(t, served)
}

func TestSMTPMailerSendAuth(t *testing.T) {
	for _, tc := range []struct {
		name, extensions string
		heloOnly         bool
		wantError        string
	}{
		{name: "advertised", extensions: "250-loopback\r\n250 AUTH PLAIN"},
		{name: "missing", extensions: "250 loopback", wantError: "smtp send: smtp: server doesn't support AUTH"},
		{name: "HELO fallback", extensions: "500 EHLO unsupported", heloOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, served := serveSMTP(t, func(p *smtpPeer) error {
				if err := p.hello(tc.extensions); err != nil {
					return err
				}
				switch {
				case tc.wantError != "":
					return p.stall() // No unauthenticated delivery after EHLO.
				case tc.heloOnly:
					if err := p.exchange("HELO localhost", "250 loopback"); err != nil {
						return err
					}
				default:
					if err := p.exchange("AUTH PLAIN "+fixtureAuth, "235 authenticated"); err != nil {
						return err
					}
				}
				if _, err := p.receive(""); err != nil {
					return err
				}
				return p.finishDelivery()
			})
			m.host, m.username, m.password = "localhost", fixtureUser, fixturePassword
			err := sendFixtureMail(t, m, smtpFixtureLimit)
			if tc.wantError == "" {
				if err != nil {
					t.Errorf("Send: %v", err)
				}
			} else if err == nil || err.Error() != tc.wantError {
				t.Errorf("Send error = %v, want %q", err, tc.wantError)
			}
			checkSMTPScript(t, served)
		})
	}
}

// serveSMTP runs one script on one real TCP connection. The independent
// fixture deadline keeps a broken Send from hanging the test or its cleanup.
func serveSMTP(t *testing.T, script func(*smtpPeer) error) (*SMTPMailer, <-chan error) {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close SMTP listener: %v", err)
		}
	})
	if err := listener.SetDeadline(time.Now().Add(smtpFixtureLimit)); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		served <- runSMTPPeer(listener, script)
	}()
	t.Cleanup(func() { <-finished })
	return NewSMTPMailer("127.0.0.1", port, "", "", sender, "Test Sender").WithDial(testnet.DialContext), served
}

func runSMTPPeer(listener *net.TCPListener, script func(*smtpPeer) error) (err error) {
	conn, err := listener.AcceptTCP()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if err := conn.SetDeadline(time.Now().Add(smtpFixtureLimit)); err != nil {
		return err
	}
	return script(&smtpPeer{conn: conn, text: textproto.NewConn(conn)})
}

func sendFixtureMail(t *testing.T, m *SMTPMailer, limit time.Duration) error {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- m.Send(recipient, subject, htmlBody, textBody) }()
	select {
	case err := <-result:
		return err
	case <-time.After(limit):
		t.Fatalf("Send did not return within %v", limit)
		return nil
	}
}

func checkSMTPScript(t *testing.T, served <-chan error) {
	t.Helper()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("SMTP peer: %v", err)
		}
	case <-time.After(smtpFixtureLimit):
		t.Fatal("SMTP peer did not finish")
	}
}

type smtpPeer struct {
	conn net.Conn
	text *textproto.Conn
}

func (p *smtpPeer) command(want string) error {
	got, err := p.text.ReadLine()
	if err != nil {
		return fmt.Errorf("reading %q: %w", want, err)
	}
	if got != want {
		return fmt.Errorf("command = %q, want %q", got, want)
	}
	return nil
}

func (p *smtpPeer) reply(line string) error {
	return p.text.PrintfLine("%s", line)
}

func (p *smtpPeer) exchange(command, reply string) error {
	if err := p.command(command); err != nil {
		return err
	}
	return p.reply(reply)
}

func (p *smtpPeer) hello(reply string) error {
	if err := p.reply("220 loopback ESMTP"); err != nil {
		return err
	}
	return p.exchange("EHLO localhost", reply)
}

func (p *smtpPeer) receive(mailOptions string) ([]byte, error) {
	if err := p.exchange("MAIL FROM:<"+sender+">"+mailOptions, "250 sender OK"); err != nil {
		return nil, err
	}
	if err := p.exchange("RCPT TO:<"+recipient+">", "250 recipient OK"); err != nil {
		return nil, err
	}
	if err := p.exchange("DATA", "354 send message"); err != nil {
		return nil, err
	}
	return p.text.ReadDotBytes()
}

func (p *smtpPeer) finishDelivery() error {
	if err := p.reply("250 queued"); err != nil {
		return err
	}
	return p.exchange("QUIT", "221 bye")
}

func (p *smtpPeer) stall() error {
	line, err := p.text.ReadLine()
	if err == io.EOF && line == "" {
		return nil
	}
	return fmt.Errorf("while withholding reply, got %q and %v; want client EOF: %w", line, err, err)
}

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
