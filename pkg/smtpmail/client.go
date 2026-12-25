// Package smtpmail sends plain-text UTF-8 e-mail over SMTP with mandatory TLS
// outside loopback and sanitized transport errors.
package smtpmail

import (
	"context"
	"crypto/tls"
	"errors"
	"mime"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"regexp"
	"strings"
	"time"
)

const defaultTimeout = 15 * time.Second

var (
	// ErrInvalidHeader reports control characters or malformed envelope/header values.
	ErrInvalidHeader = errors.New("invalid mail header value")
	// ErrTLSRequired reports that a non-loopback SMTP server did not offer TLS.
	ErrTLSRequired = errors.New("smtp server requires TLS")
	// ErrDelivery is a sanitized transport error that never echoes targets or content.
	ErrDelivery = errors.New("smtp delivery failed")
)

var normalizedEmailPattern = regexp.MustCompile(`^[^@\s]+@[^@\s]+$`)

// Config holds validated SMTP connection and sender settings.
type Config struct {
	SMTPAddr     string
	SMTPUser     string
	SMTPPassword string
	From         string
}

// Client sends plain-text messages over SMTP.
type Client struct {
	addr           string
	user           string
	password       string
	from           string
	ImplicitTLS    bool
	Timeout        time.Duration
	TLSConfig      *tls.Config
	AllowPlaintext func(net.Conn) bool
}

// NewClient constructs an SMTP client from validated mail settings.
func NewClient(cfg Config) (*Client, error) {
	host, port, err := net.SplitHostPort(cfg.SMTPAddr)
	if err != nil || host == "" || port == "" || HasHeaderControl(cfg.SMTPAddr) {
		return nil, errors.New("invalid SMTP address")
	}
	if HasHeaderControl(cfg.From) {
		return nil, ErrInvalidHeader
	}
	parsed, err := mail.ParseAddress(cfg.From)
	if err != nil || parsed.Address == "" || HasHeaderControl(parsed.Address) || HasHeaderControl(parsed.Name) {
		return nil, ErrInvalidHeader
	}
	if HasHeaderControl(cfg.SMTPUser) || HasHeaderControl(cfg.SMTPPassword) {
		return nil, ErrInvalidHeader
	}
	return &Client{
		addr:        cfg.SMTPAddr,
		user:        cfg.SMTPUser,
		password:    cfg.SMTPPassword,
		from:        cfg.From,
		ImplicitTLS: port == "465",
		Timeout:     defaultTimeout,
	}, nil
}

// From returns the configured From header value.
func (c *Client) From() string {
	return c.from
}

// SendPlainText formats and sends a UTF-8 plain-text e-mail.
// Returned errors are sanitized so callers never log addresses, subjects, or bodies.
func (c *Client) SendPlainText(ctx context.Context, to, subject, body string) error {
	envelopeFrom, envelopeTo, rawMsg, err := FormatPlainText(c.from, to, subject, body)
	if err != nil {
		return err
	}
	return c.SendRaw(ctx, envelopeFrom, envelopeTo, rawMsg)
}

// SendRaw delivers a pre-formatted RFC 5322 message over SMTP.
func (c *Client) SendRaw(ctx context.Context, envelopeFrom, envelopeTo string, rawMsg []byte) error {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()

	host, _, err := net.SplitHostPort(c.addr)
	if err != nil {
		return ErrDelivery
	}
	tlsCfg := c.clientTLSConfig(host)
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	if c.ImplicitTLS {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsCfg}).DialContext(ctx, "tcp", c.addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", c.addr)
	}
	if err != nil {
		return SanitizeError(ctx, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return SanitizeError(ctx, err)
	}
	defer client.Close()

	if !c.ImplicitTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsCfg); err != nil {
				return SanitizeError(ctx, err)
			}
		} else if !c.plaintextAllowed(conn) {
			return ErrTLSRequired
		}
	}
	if c.user != "" {
		if err := client.Auth(smtp.PlainAuth("", c.user, c.password, host)); err != nil {
			return SanitizeError(ctx, err)
		}
	}
	if err := client.Mail(envelopeFrom); err != nil {
		return SanitizeError(ctx, err)
	}
	if err := client.Rcpt(envelopeTo); err != nil {
		return SanitizeError(ctx, err)
	}
	writer, err := client.Data()
	if err != nil {
		return SanitizeError(ctx, err)
	}
	if _, err := writer.Write(rawMsg); err != nil {
		_ = writer.Close()
		return SanitizeError(ctx, err)
	}
	if err := writer.Close(); err != nil {
		return SanitizeError(ctx, err)
	}
	_ = client.Quit()
	return nil
}

func (c *Client) clientTLSConfig(host string) *tls.Config {
	if c.TLSConfig == nil {
		return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	}
	cfg := c.TLSConfig.Clone()
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	if cfg.MinVersion == 0 {
		cfg.MinVersion = tls.VersionTLS12
	}
	return cfg
}

func (c *Client) plaintextAllowed(conn net.Conn) bool {
	if c.AllowPlaintext != nil {
		return c.AllowPlaintext(conn)
	}
	return isLoopbackConn(conn)
}

func isLoopbackConn(conn net.Conn) bool {
	tcp, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return false
	}
	addr, ok := netip.AddrFromSlice(tcp.IP)
	return ok && addr.Unmap().IsLoopback()
}

// SanitizeError maps transport failures to static sentinel errors without leaking payloads.
func SanitizeError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var netErr net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout()) {
		return context.DeadlineExceeded
	}
	if errors.Is(err, ErrInvalidHeader) {
		return ErrInvalidHeader
	}
	if errors.Is(err, ErrTLSRequired) {
		return ErrTLSRequired
	}
	return ErrDelivery
}

// HasHeaderControl reports whether value contains ASCII control characters.
func HasHeaderControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ValidEncodedHeader verifies that an RFC 2047 encoded header contains only
// printable characters and valid CRLF+space folding.
func ValidEncodedHeader(value string) bool {
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b == '\r' {
			// RFC 2047 folding emits CRLF followed by one space.
			if i+2 >= len(value) || value[i+1] != '\n' || value[i+2] != ' ' {
				return false
			}
			i += 2
			continue
		}
		if b < 0x20 || b == 0x7f {
			return false
		}
	}
	return true
}

// SanitizeHeaderText strips control characters and collapses whitespace for single-line header values.
func SanitizeHeaderText(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	space := false
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' {
			if b.Len() > 0 && !space {
				b.WriteByte(' ')
				space = true
			}
			continue
		}
		b.WriteRune(r)
		space = false
	}
	return strings.TrimSpace(b.String())
}

// MaskAddress masks the local part of an e-mail address for display to clients.
func MaskAddress(target string) string {
	local, domain, ok := strings.Cut(target, "@")
	if !ok || domain == "" {
		return "***"
	}
	runes := []rune(local)
	if len(runes) <= 1 {
		return "***@" + domain
	}
	return string(runes[0]) + "***@" + domain
}

// FormatPlainText builds a header-safe UTF-8 plain-text message and returns the envelope addresses.
func FormatPlainText(from, to, subject, body string) (string, string, []byte, error) {
	if HasHeaderControl(from) || HasHeaderControl(to) || HasHeaderControl(subject) {
		return "", "", nil, ErrInvalidHeader
	}
	fromAddr, err := mail.ParseAddress(from)
	if err != nil || fromAddr.Address == "" || HasHeaderControl(fromAddr.Address) || HasHeaderControl(fromAddr.Name) {
		return "", "", nil, ErrInvalidHeader
	}
	normalizedTo := strings.ToLower(strings.TrimSpace(to))
	if len(normalizedTo) > 254 || !normalizedEmailPattern.MatchString(normalizedTo) || normalizedTo != to {
		return "", "", nil, ErrInvalidHeader
	}
	toAddr, err := mail.ParseAddress(to)
	if err != nil || toAddr.Address != to || HasHeaderControl(toAddr.Address) {
		return "", "", nil, ErrInvalidHeader
	}
	fromHeader := fromAddr.String()
	encodedSubject := mime.BEncoding.Encode("utf-8", subject)
	if HasHeaderControl(fromHeader) || !ValidEncodedHeader(encodedSubject) {
		return "", "", nil, ErrInvalidHeader
	}
	var msg strings.Builder
	msg.WriteString("From: ")
	msg.WriteString(fromHeader)
	msg.WriteString("\r\nTo: ")
	msg.WriteString(toAddr.Address)
	msg.WriteString("\r\nSubject: ")
	msg.WriteString(encodedSubject)
	msg.WriteString("\r\nDate: ")
	msg.WriteString(time.Now().UTC().Format(time.RFC1123Z))
	msg.WriteString("\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
	msg.WriteString(body)
	return fromAddr.Address, toAddr.Address, []byte(msg.String()), nil
}
