package email

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"time"
)

// smtpSendTimeout bounds the dial and the whole SMTP exchange of one Send.
const smtpSendTimeout = 30 * time.Second

// DialFunc opens the connection an SMTPMailer sends over.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// Mailer is the interface for sending emails.
type Mailer interface {
	Send(to, subject, htmlBody, textBody string) error
}

// SMTPMailer sends email via SMTP.
type SMTPMailer struct {
	host      string
	port      string
	username  string
	password  string
	fromEmail string
	fromName  string

	dial      DialFunc
	timeout   time.Duration
	tlsConfig *tls.Config // nil: verify the server against its host name
}

// NewSMTPMailer creates a new SMTP-backed mailer.
func NewSMTPMailer(host, port, username, password, fromEmail, fromName string) *SMTPMailer {
	return &SMTPMailer{
		host:      host,
		port:      port,
		username:  username,
		password:  password,
		fromEmail: fromEmail,
		fromName:  fromName,
		dial:      (&net.Dialer{Timeout: smtpSendTimeout}).DialContext,
		timeout:   smtpSendTimeout,
	}
}

// WithDial replaces the function the mailer dials with and returns the mailer.
// Tests pass a refusing or loopback-only dial; production keeps the plain net.Dialer.
func (m *SMTPMailer) WithDial(dial DialFunc) *SMTPMailer {
	m.dial = dial
	return m
}

// Send transmits an email via SMTP with both HTML and plain-text parts.
// When SMTP_USERNAME is empty (e.g. smtp4dev in local dev), auth is skipped so
// that net/smtp doesn't reject the unauthenticated plaintext connection.
// The dial and the whole exchange are bounded by the mailer's timeout, and the
// connection is closed on every path.
func (m *SMTPMailer) Send(to, subject, htmlBody, textBody string) error {
	// Preserve SendMail's envelope validation before opening a connection.
	if strings.ContainsAny(m.fromEmail, "\r\n") || strings.ContainsAny(to, "\r\n") {
		return errors.New("smtp send: envelope addresses must not contain CR or LF")
	}

	from := fmt.Sprintf("%s <%s>", m.fromName, m.fromEmail)

	boundary := "==boundary=="
	var msg strings.Builder
	msg.WriteString("From: " + from + "\r\n")
	msg.WriteString("To: " + to + "\r\n")
	msg.WriteString("Subject: " + subject + "\r\n")
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: multipart/alternative; boundary=" + strconv.Quote(boundary) + "\r\n")
	msg.WriteString("\r\n")

	// Plain-text part
	msg.WriteString("--" + boundary + "\r\n")
	msg.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
	msg.WriteString(textBody)
	msg.WriteString("\r\n")

	// HTML part
	msg.WriteString("--" + boundary + "\r\n")
	msg.WriteString("Content-Type: text/html; charset=utf-8\r\n\r\n")
	msg.WriteString(htmlBody)
	msg.WriteString("\r\n")

	msg.WriteString("--" + boundary + "--\r\n")

	if err := m.sendSMTP(to, msg.String()); err != nil {
		return fmt.Errorf("smtp send: %w", err)
	}
	return nil
}

func (m *SMTPMailer) sendSMTP(to, message string) (err error) {
	expiry := time.Now().Add(m.timeout)
	// One deadline, fixed before the dial, bounds the dial and every later
	// phase: a slow dial leaves the exchange only what remains of it.
	ctx, cancel := context.WithDeadline(context.Background(), expiry)
	defer cancel()
	conn, err := m.dial(ctx, "tcp", net.JoinHostPort(m.host, m.port))
	if err != nil {
		return err
	}
	defer func() {
		// Always release the TCP socket. Quit and net/smtp's error paths
		// may have already closed it.
		if closeErr := conn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			err = errors.Join(err, closeErr)
		}
	}()
	if err := conn.SetDeadline(expiry); err != nil {
		return err
	}
	transport := &smtpDeadlineConn{Conn: conn, expiry: expiry, watchingHello: true}
	client, err := smtp.NewClient(transport, m.host)
	if err != nil {
		return err
	}
	if err := client.Hello("localhost"); err != nil {
		return err
	}
	transport.watchingHello = false
	if ok, _ := client.Extension("STARTTLS"); ok {
		cfg := m.tlsConfig
		if cfg == nil {
			cfg = &tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS12}
		}
		if err := client.StartTLS(cfg); err != nil {
			return err
		}
	}
	if m.username != "" && !transport.usedHELO {
		if ok, _ := client.Extension("AUTH"); !ok {
			return errors.New("smtp: server doesn't support AUTH")
		}
		if err := client.Auth(smtp.PlainAuth("", m.username, m.password, m.host)); err != nil {
			// net/smtp may spend the rest of the budget aborting AUTH and
			// quitting, then return only the original authentication error.
			if !time.Now().Before(expiry) && !errors.Is(err, os.ErrDeadlineExceeded) {
				return errors.Join(err, os.ErrDeadlineExceeded)
			}
			return err
		}
	}
	if err := client.Mail(m.fromEmail); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	data, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := io.WriteString(data, message); err != nil {
		return err
	}
	if err := data.Close(); err != nil {
		return err
	}
	return client.Quit()
}

// smtpDeadlineConn prevents TLS close-notify from extending the send budget.
// crypto/tls sets its own write deadline when net/smtp closes a TLS session.
type smtpDeadlineConn struct {
	net.Conn
	expiry        time.Time
	watchingHello bool
	usedHELO      bool
}

func (c *smtpDeadlineConn) clamp(t time.Time) time.Time {
	if t.IsZero() || t.After(c.expiry) {
		return c.expiry
	}
	return t
}

func (c *smtpDeadlineConn) SetDeadline(t time.Time) error {
	return c.Conn.SetDeadline(c.clamp(t))
}

func (c *smtpDeadlineConn) SetReadDeadline(t time.Time) error {
	return c.Conn.SetReadDeadline(c.clamp(t))
}

func (c *smtpDeadlineConn) SetWriteDeadline(t time.Time) error {
	return c.Conn.SetWriteDeadline(c.clamp(t))
}

func (c *smtpDeadlineConn) Write(p []byte) (int, error) {
	// net/smtp doesn't expose whether Hello fell back to HELO. Observe
	// that command only during the initial, plaintext hello so a HELO-only
	// peer keeps working without allowing an ESMTP peer to omit AUTH.
	if c.watchingHello && string(p) == "HELO localhost\r\n" {
		c.usedHELO = true
	}
	return c.Conn.Write(p)
}
