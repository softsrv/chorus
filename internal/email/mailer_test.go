package email

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"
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
	if got := NewSMTPMailer("", "", "", "", "", "").timeout; got != 30*time.Second {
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
	for _, tc := range []struct {
		name, fromName, subject, textBody string
	}{
		{"ordinary", "Test Sender", subject, textBody},
		{"formatted", "Chorus, équipe", "Vérifiez votre adresse", "Hello\n--==boundary==\nStill plain text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, served := serveSMTP(t, func(p *smtpPeer) error {
				if err := p.hello("250-loopback\r\n250 8BITMIME"); err != nil {
					return err
				}
				payload, err := p.receive(" BODY=8BITMIME")
				if err != nil {
					return err
				}
				if err := checkMailPayload(payload, tc.fromName, tc.subject, tc.textBody); err != nil {
					return err
				}
				return p.finishDelivery()
			})
			m.fromName = tc.fromName
			m.timeout = smtpFixtureLimit
			if err := m.Send(recipient, tc.subject, htmlBody, tc.textBody); err != nil {
				t.Errorf("Send: %v", err)
			}
			checkSMTPScript(t, served)
		})
	}
}

func TestSMTPMailerRejectsHeaderLineBreaks(t *testing.T) {
	// Do not greet connections: invalid input must be rejected before dialing.
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	for _, newline := range []struct{ name, value string }{{"CR", "\r"}, {"LF", "\n"}, {"CRLF", "\r\n"}} {
		for _, field := range []string{"sender", "display name", "recipient", "subject"} {
			t.Run(newline.name+"/"+field, func(t *testing.T) {
				m := NewSMTPMailer(host, port, "", "", sender, "Test Sender")
				m.timeout = smtpFixtureLimit / 10
				to, subj := recipient, subject
				suffix := newline.value + "X-Fixture: unexpected"
				switch field {
				case "sender":
					m.fromEmail += suffix
				case "display name":
					m.fromName += suffix
				case "recipient":
					to += suffix
				case "subject":
					subj += suffix
				}
				if err := m.Send(to, subj, htmlBody, textBody); err == nil || err.Error() != "smtp send: mail header values must not contain CR or LF" {
					t.Errorf("Send error = %v, want header validation error", err)
				}
			})
		}
	}
	if err := listener.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.AcceptTCP()
	if err == nil {
		if closeErr := conn.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.Fatal("SMTP server received a connection for a rejected message")
	}
	if timeout, ok := errors.AsType[net.Error](err); !ok || !timeout.Timeout() {
		t.Fatalf("AcceptTCP = %v, want no connection before deadline", err)
	}
}

func checkMailPayload(payload []byte, fromName, wantSubject, wantText string) error {
	msg, err := mail.ReadMessage(strings.NewReader(string(payload)))
	if err != nil {
		return err
	}
	for header, want := range map[string]mail.Address{
		"From": {Name: fromName, Address: sender}, "To": {Address: recipient},
	} {
		got, err := msg.Header.AddressList(header)
		if err != nil || len(got) != 1 || *got[0] != want {
			return fmt.Errorf("header %s = %q, want one address %v (parse error: %v)", header, msg.Header.Get(header), want, err)
		}
	}
	gotSubject, err := (&mime.WordDecoder{}).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || gotSubject != wantSubject {
		return fmt.Errorf("Subject = %q, want %q (decode error: %v)", gotSubject, wantSubject, err)
	}
	if got := msg.Header.Get("MIME-Version"); got != "1.0" {
		return fmt.Errorf("MIME-Version = %q, want 1.0", got)
	}
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/alternative" {
		return fmt.Errorf("content type = %q, want multipart/alternative (parse error: %v)", mediaType, err)
	}
	parts := multipart.NewReader(msg.Body, params["boundary"])
	for _, want := range []struct{ contentType, body string }{
		{"text/plain; charset=utf-8", wantText},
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
	return NewSMTPMailer("127.0.0.1", port, "", "", sender, "Test Sender"), served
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
