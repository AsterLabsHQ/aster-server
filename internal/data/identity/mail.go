package identity

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/url"
	"time"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/pkg/smtpmail"
)

var (
	errInvalidMailHeader = smtpmail.ErrInvalidHeader
	errSMTPTLSRequired   = smtpmail.ErrTLSRequired
	errSMTPDelivery      = smtpmail.ErrDelivery
)

// MailSender delivers account verification, invitation, and emergency access messages.
type MailSender interface {
	SendVerificationMail(ctx context.Context, target, purpose, code string) error
	SendInvitationMail(ctx context.Context, target, organizationName, inviterName, link string) error
	SendEmergencyAccessMail(ctx context.Context, target, organizationName, actorName string, occurredAt time.Time) error
}

// SMTPMailer sends verification messages over SMTP with mandatory TLS outside loopback.
type SMTPMailer struct {
	client         *smtpmail.Client
	implicitTLS    bool
	timeout        time.Duration
	tlsConfig      *tls.Config
	allowPlaintext func(net.Conn) bool
}

// NewSMTPMailer constructs an SMTP sender from validated process mail settings.
func NewSMTPMailer(cfg conf.MailConfig) (*SMTPMailer, error) {
	client, err := smtpmail.NewClient(smtpmail.Config{
		SMTPAddr:     cfg.SMTPAddr,
		SMTPUser:     cfg.SMTPUser,
		SMTPPassword: cfg.SMTPPassword.Value(),
		From:         cfg.From,
	})
	if err != nil {
		return nil, err
	}
	return &SMTPMailer{
		client:      client,
		implicitTLS: client.ImplicitTLS,
		timeout:     client.Timeout,
	}, nil
}

// SendVerificationMail formats and sends a plain-text Chinese verification mail.
// Returned errors are sanitized so callers never log codes, targets or payloads.
func (m *SMTPMailer) SendVerificationMail(ctx context.Context, target, purpose, code string) error {
	envelopeFrom, envelopeTo, rawMsg, err := formatVerificationMail(m.client.From(), target, purpose, code)
	if err != nil {
		return err
	}
	return m.sendRawMail(ctx, envelopeFrom, envelopeTo, rawMsg)
}

// SendInvitationMail formats and sends a plain-text Chinese organization invitation mail.
// Returned errors are sanitized so callers never log tokens, targets or payloads.
func (m *SMTPMailer) SendInvitationMail(ctx context.Context, target, organizationName, inviterName, link string) error {
	envelopeFrom, envelopeTo, rawMsg, err := formatInvitationMail(m.client.From(), target, organizationName, inviterName, link)
	if err != nil {
		return err
	}
	return m.sendRawMail(ctx, envelopeFrom, envelopeTo, rawMsg)
}

// SendEmergencyAccessMail formats and sends a plain-text Chinese emergency access alert mail.
func (m *SMTPMailer) SendEmergencyAccessMail(ctx context.Context, target, organizationName, actorName string, occurredAt time.Time) error {
	envelopeFrom, envelopeTo, rawMsg, err := formatEmergencyAccessMail(m.client.From(), target, organizationName, actorName, occurredAt)
	if err != nil {
		return err
	}
	return m.sendRawMail(ctx, envelopeFrom, envelopeTo, rawMsg)
}

func (m *SMTPMailer) sendRawMail(ctx context.Context, envelopeFrom, envelopeTo string, rawMsg []byte) error {
	client := *m.client
	client.ImplicitTLS = m.implicitTLS
	client.Timeout = m.timeout
	client.TLSConfig = m.tlsConfig
	client.AllowPlaintext = m.allowPlaintext
	return client.SendRaw(ctx, envelopeFrom, envelopeTo, rawMsg)
}

func hasHeaderControl(value string) bool {
	return smtpmail.HasHeaderControl(value)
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

func sanitizeMailName(raw string) string {
	return smtpmail.SanitizeHeaderText(raw)
}

func formatPlainTextMail(from, to, subject, body string) (string, string, []byte, error) {
	return smtpmail.FormatPlainText(from, to, subject, body)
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
