package email

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// defaultTimeout bounds the dial and the whole SMTP exchange of one Send.
const defaultTimeout = 60 * time.Second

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
		dial:      (&net.Dialer{}).DialContext,
		timeout:   defaultTimeout,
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
	if strings.ContainsAny(to, "\r\n") || strings.ContainsAny(m.fromEmail, "\r\n") {
		return errors.New("smtp send: address contains CR or LF")
	}

	var auth smtp.Auth
	if m.username != "" {
		auth = smtp.PlainAuth("", m.username, m.password, m.host)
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

	if err := m.deliver(to, auth, []byte(msg.String())); err != nil {
		return fmt.Errorf("smtp send: %w", err)
	}
	return nil
}

// deliver runs the SMTP exchange smtp.SendMail would, over the mailer's dial.
func (m *SMTPMailer) deliver(to string, auth smtp.Auth, msg []byte) (err error) {
	// One deadline, fixed before the dial, bounds the dial and every later
	// phase: a slow dial leaves the exchange only what remains of it.
	deadline := time.Now().Add(m.timeout)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()

	conn, err := m.dial(ctx, "tcp", net.JoinHostPort(m.host, m.port))
	if err != nil {
		return err
	}
	// smtp.Client.Quit and a failed NewClient both close conn already, so a
	// second close reporting net.ErrClosed is expected and not an error.
	defer func() {
		if cerr := conn.Close(); cerr != nil && !errors.Is(cerr, net.ErrClosed) && err == nil {
			err = cerr
		}
	}()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}

	c, err := smtp.NewClient(conn, m.host)
	if err != nil {
		return err
	}
	if err := c.Hello("localhost"); err != nil {
		return err
	}
	if ok, _ := c.Extension("STARTTLS"); ok {
		cfg := m.tlsConfig
		if cfg == nil {
			cfg = &tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS12}
		}
		if err := c.StartTLS(cfg); err != nil {
			return err
		}
	}
	if auth != nil {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("server doesn't support AUTH")
		}
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(m.fromEmail); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}
