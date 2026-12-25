package identity

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/url"
	"strings"
	"time"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

const defaultSMTPTimeout = 15 * time.Second

var (
	errInvalidMailHeader = errors.New("invalid mail header value")
	errSMTPTLSRequired   = errors.New("smtp server requires TLS")
	errSMTPDelivery      = errors.New("smtp delivery failed")
)

// MailSender delivers account verification, invitation, and emergency access messages.
type MailSender interface {
	SendVerificationMail(ctx context.Context, target, purpose, code string) error
	SendInvitationMail(ctx context.Context, target, organizationName, inviterName, link string) error
	SendEmergencyAccessMail(ctx context.Context, target, organizationName, actorName string, occurredAt time.Time) error
}

// SMTPMailer sends verification messages over SMTP with mandatory TLS outside loopback.
type SMTPMailer struct {
	addr           string
	user           string
	password       string
	from           string
	implicitTLS    bool
	timeout        time.Duration
	tlsConfig      *tls.Config
	allowPlaintext func(net.Conn) bool
}

// NewSMTPMailer constructs an SMTP sender from validated process mail settings.
func NewSMTPMailer(cfg conf.MailConfig) (*SMTPMailer, error) {
	host, port, err := net.SplitHostPort(cfg.SMTPAddr)
	if err != nil || host == "" || port == "" || hasHeaderControl(cfg.SMTPAddr) {
		return nil, errors.New("invalid SMTP address")
	}
	if hasHeaderControl(cfg.From) {
		return nil, errInvalidMailHeader
	}
	parsed, err := mail.ParseAddress(cfg.From)
	if err != nil || parsed.Address == "" || hasHeaderControl(parsed.Address) || hasHeaderControl(parsed.Name) {
		return nil, errInvalidMailHeader
	}
	if hasHeaderControl(cfg.SMTPUser) || hasHeaderControl(cfg.SMTPPassword.Value()) {
		return nil, errInvalidMailHeader
	}
	return &SMTPMailer{
		addr:        cfg.SMTPAddr,
		user:        cfg.SMTPUser,
		password:    cfg.SMTPPassword.Value(),
		from:        cfg.From,
		implicitTLS: port == "465",
		timeout:     defaultSMTPTimeout,
	}, nil
}

// SendVerificationMail formats and sends a plain-text Chinese verification mail.
// Returned errors are sanitized so callers never log codes, targets or payloads.
func (m *SMTPMailer) SendVerificationMail(ctx context.Context, target, purpose, code string) error {
	envelopeFrom, envelopeTo, rawMsg, err := formatVerificationMail(m.from, target, purpose, code)
	if err != nil {
		return err
	}
	return m.sendRawMail(ctx, envelopeFrom, envelopeTo, rawMsg)
}

// SendInvitationMail formats and sends a plain-text Chinese organization invitation mail.
// Returned errors are sanitized so callers never log tokens, targets or payloads.
func (m *SMTPMailer) SendInvitationMail(ctx context.Context, target, organizationName, inviterName, link string) error {
	envelopeFrom, envelopeTo, rawMsg, err := formatInvitationMail(m.from, target, organizationName, inviterName, link)
	if err != nil {
		return err
	}
	return m.sendRawMail(ctx, envelopeFrom, envelopeTo, rawMsg)
}

// SendEmergencyAccessMail formats and sends a plain-text Chinese emergency access alert mail.
func (m *SMTPMailer) SendEmergencyAccessMail(ctx context.Context, target, organizationName, actorName string, occurredAt time.Time) error {
	envelopeFrom, envelopeTo, rawMsg, err := formatEmergencyAccessMail(m.from, target, organizationName, actorName, occurredAt)
	if err != nil {
		return err
	}
	return m.sendRawMail(ctx, envelopeFrom, envelopeTo, rawMsg)
}

func (m *SMTPMailer) sendRawMail(ctx context.Context, envelopeFrom, envelopeTo string, rawMsg []byte) error {
	timeout := m.timeout
	if timeout <= 0 {
		timeout = defaultSMTPTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()

	host, _, err := net.SplitHostPort(m.addr)
	if err != nil {
		return errSMTPDelivery
	}
	tlsCfg := m.clientTLSConfig(host)
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	if m.implicitTLS {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsCfg}).DialContext(ctx, "tcp", m.addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", m.addr)
	}
	if err != nil {
		return sanitizeSMTPError(ctx, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return sanitizeSMTPError(ctx, err)
	}
	defer client.Close()

	if !m.implicitTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsCfg); err != nil {
				return sanitizeSMTPError(ctx, err)
			}
		} else if !m.plaintextAllowed(conn) {
			return errSMTPTLSRequired
		}
	}
	if m.user != "" {
		if err := client.Auth(smtp.PlainAuth("", m.user, m.password, host)); err != nil {
			return sanitizeSMTPError(ctx, err)
		}
	}
	if err := client.Mail(envelopeFrom); err != nil {
		return sanitizeSMTPError(ctx, err)
	}
	if err := client.Rcpt(envelopeTo); err != nil {
		return sanitizeSMTPError(ctx, err)
	}
	writer, err := client.Data()
	if err != nil {
		return sanitizeSMTPError(ctx, err)
	}
	if _, err := writer.Write(rawMsg); err != nil {
		_ = writer.Close()
		return sanitizeSMTPError(ctx, err)
	}
	if err := writer.Close(); err != nil {
		return sanitizeSMTPError(ctx, err)
	}
	_ = client.Quit()
	return nil
}

func (m *SMTPMailer) clientTLSConfig(host string) *tls.Config {
	if m.tlsConfig == nil {
		return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	}
	cfg := m.tlsConfig.Clone()
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	if cfg.MinVersion == 0 {
		cfg.MinVersion = tls.VersionTLS12
	}
	return cfg
}

func (m *SMTPMailer) plaintextAllowed(conn net.Conn) bool {
	if m.allowPlaintext != nil {
		return m.allowPlaintext(conn)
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

func sanitizeSMTPError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var netErr net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout()) {
		return context.DeadlineExceeded
	}
	return errSMTPDelivery
}

func hasHeaderControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validVerificationCodeFormat(code string) bool {
	if len(code) != 6 {
		return false
	}
	for i := range len(code) {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

func verificationMailContent(purpose, code string) (string, string, error) {
	if !validVerificationCodeFormat(code) {
		return "", "", errInvalidMailHeader
	}
	var subject, action string
	switch purpose {
	case identitybiz.VerificationPurposeSignIn:
		subject, action = "登录验证码", "登录账号中心"
	case identitybiz.VerificationPurposeResetPassword:
		subject, action = "重置密码验证码", "重置账号密码"
	case identitybiz.VerificationPurposeAddContact:
		subject, action = "邮箱绑定验证码", "绑定新邮箱"
	case identitybiz.VerificationPurposeRegister:
		subject, action = "注册验证码", "注册个人账号"
	case identitybiz.VerificationPurposeEmergency:
		subject, action = "应急登录验证码", "组织应急登录"
	default:
		return "", "", errInvalidMailHeader
	}
	body := fmt.Sprintf("您好：\r\n\r\n您正在进行%s，本次验证码为：%s。\r\n\r\n该验证码 10 分钟内有效，请勿向他人泄露。如非本人操作，请忽略此邮件。\r\n", action, code)
	return subject, body, nil
}

func validEncodedHeader(value string) bool {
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

func sanitizeMailName(raw string) string {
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

func formatPlainTextMail(from, to, subject, body string) (string, string, []byte, error) {
	if hasHeaderControl(from) || hasHeaderControl(to) || hasHeaderControl(subject) {
		return "", "", nil, errInvalidMailHeader
	}
	fromAddr, err := mail.ParseAddress(from)
	if err != nil || fromAddr.Address == "" || hasHeaderControl(fromAddr.Address) || hasHeaderControl(fromAddr.Name) {
		return "", "", nil, errInvalidMailHeader
	}
	normalizedTo, ok := identitybiz.NormalizeContact("email", to)
	if !ok || normalizedTo != to {
		return "", "", nil, errInvalidMailHeader
	}
	toAddr, err := mail.ParseAddress(to)
	if err != nil || toAddr.Address != to || hasHeaderControl(toAddr.Address) {
		return "", "", nil, errInvalidMailHeader
	}
	fromHeader := fromAddr.String()
	encodedSubject := mime.BEncoding.Encode("utf-8", subject)
	if hasHeaderControl(fromHeader) || !validEncodedHeader(encodedSubject) {
		return "", "", nil, errInvalidMailHeader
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

func formatVerificationMail(from, to, purpose, code string) (string, string, []byte, error) {
	subject, body, err := verificationMailContent(purpose, code)
	if err != nil {
		return "", "", nil, err
	}
	return formatPlainTextMail(from, to, subject, body)
}

func formatInvitationMail(from, to, organizationName, inviterName, link string) (string, string, []byte, error) {
	orgName := sanitizeMailName(organizationName)
	inviter := sanitizeMailName(inviterName)
	if orgName == "" || inviter == "" || link == "" || hasHeaderControl(link) {
		return "", "", nil, errInvalidMailHeader
	}
	parsedLink, err := url.Parse(link)
	if err != nil || (parsedLink.Scheme != "https" && parsedLink.Scheme != "http") || parsedLink.Host == "" {
		return "", "", nil, errInvalidMailHeader
	}
	subject := fmt.Sprintf("加入 %s 组织邀请", orgName)
	body := fmt.Sprintf("您好：\r\n\r\n%s 邀请您加入组织「%s」。\r\n\r\n请打开以下链接查看并处理邀请：\r\n%s\r\n\r\n该邀请 7 天内有效。如非本人预期，请忽略此邮件。\r\n", inviter, orgName, link)
	return formatPlainTextMail(from, to, subject, body)
}

func formatEmergencyAccessMail(from, to, organizationName, actorName string, occurredAt time.Time) (string, string, []byte, error) {
	orgName := sanitizeMailName(organizationName)
	actor := sanitizeMailName(actorName)
	if orgName == "" || actor == "" || occurredAt.IsZero() {
		return "", "", nil, errInvalidMailHeader
	}
	subject := fmt.Sprintf("%s 应急登录通知", orgName)
	body := fmt.Sprintf("您好：\r\n\r\n应急所有者 %s 于 %s 通过应急通道登录了组织「%s」。\r\n\r\n如非预期操作，请立即检查组织登录服务与安全审计记录。\r\n",
		actor, occurredAt.UTC().Format(time.RFC3339), orgName)
	return formatPlainTextMail(from, to, subject, body)
}
