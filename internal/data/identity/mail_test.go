package identity

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/pkg/smtpmail"
)

func TestVerificationMailFormatAndHeaderSafety(t *testing.T) {
	cases := []struct {
		purpose     string
		wantPurpose string
	}{
		{identitybiz.VerificationPurposeSignIn, "登录账号中心"},
		{identitybiz.VerificationPurposeResetPassword, "重置账号密码"},
		{identitybiz.VerificationPurposeAddContact, "绑定新邮箱"},
		{identitybiz.VerificationPurposeRegister, "注册个人账号"},
		{identitybiz.VerificationPurposeEmergency, "组织应急登录"},
	}
	for _, tc := range cases {
		t.Run(tc.purpose, func(t *testing.T) {
			from, to, raw, err := formatVerificationMail("Aster <no-reply@example.test>", "user@example.test", tc.purpose, "048291")
			if err != nil {
				t.Fatal(err)
			}
			if from != "no-reply@example.test" || to != "user@example.test" {
				t.Fatalf("envelope = (%q, %q)", from, to)
			}
			text := string(raw)
			head, body, ok := strings.Cut(text, "\r\n\r\n")
			if !ok {
				t.Fatalf("missing header/body separator in %q", text)
			}
			if !strings.Contains(head, "To: user@example.test") ||
				!strings.Contains(head, "Content-Type: text/plain; charset=utf-8") ||
				!strings.Contains(head, "Subject: =?utf-8?") {
				t.Fatalf("unexpected headers: %q", head)
			}
			if !strings.Contains(body, "048291") || !strings.Contains(body, tc.wantPurpose) || !strings.Contains(body, "10 分钟") {
				t.Fatalf("body missing code, purpose or validity: %q", body)
			}
		})
	}

	badInputs := []struct {
		name    string
		from    string
		to      string
		purpose string
		code    string
	}{
		{"from crlf", "a@example.test\r\nBcc: x@example.test", "u@example.test", identitybiz.VerificationPurposeSignIn, "123456"},
		{"from lf", "a@example.test\nBcc: x@example.test", "u@example.test", identitybiz.VerificationPurposeSignIn, "123456"},
		{"to crlf", "a@example.test", "u@example.test\r\nBcc: x@example.test", identitybiz.VerificationPurposeSignIn, "123456"},
		{"to nul", "a@example.test", "u@example.test\x00", identitybiz.VerificationPurposeSignIn, "123456"},
		{"bad code", "a@example.test", "u@example.test", identitybiz.VerificationPurposeSignIn, "12345\r\n"},
		{"bad purpose", "a@example.test", "u@example.test", "unknown", "123456"},
	}
	for _, tc := range badInputs {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := formatVerificationMail(tc.from, tc.to, tc.purpose, tc.code); !errors.Is(err, errInvalidMailHeader) {
				t.Fatalf("got %v, want errInvalidMailHeader", err)
			}
		})
	}
}

func selfSignedSMTPTestCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, pool
}

type testSMTPServer struct {
	addr         string
	close        func()
	mu           sync.Mutex
	usedTLS      bool
	authPayload  string
	envelopeFrom string
	envelopeTo   string
	data         string
}

func startTestSMTPServer(t *testing.T, serverTLS *tls.Config, implicitTLS, advertiseStartTLS bool, rcptReject string, stall bool) *testSMTPServer {
	t.Helper()
	var ln net.Listener
	var err error
	if implicitTLS {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", serverTLS)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	srv := &testSMTPServer{addr: ln.Addr().String()}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		if stall {
			time.Sleep(time.Second)
			return
		}
		srv.serve(conn, serverTLS, implicitTLS, advertiseStartTLS, rcptReject)
	}()
	srv.close = func() {
		_ = ln.Close()
		wg.Wait()
	}
	t.Cleanup(srv.close)
	return srv
}

func (s *testSMTPServer) serve(conn net.Conn, serverTLS *tls.Config, isTLS, advertiseStartTLS bool, rcptReject string) {
	if isTLS {
		s.mu.Lock()
		s.usedTLS = true
		s.mu.Unlock()
	}
	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	writeLine := func(line string) bool {
		if _, err := writer.WriteString(line + "\r\n"); err != nil {
			return false
		}
		return writer.Flush() == nil
	}
	if !writeLine("220 localhost ESMTP") {
		return
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(upper, "EHLO "):
			if !isTLS && advertiseStartTLS {
				if !writeLine("250-localhost") || !writeLine("250-STARTTLS") || !writeLine("250 AUTH PLAIN") {
					return
				}
			} else {
				if !writeLine("250-localhost") || !writeLine("250 AUTH PLAIN") {
					return
				}
			}
		case upper == "STARTTLS" && !isTLS && advertiseStartTLS:
			if !writeLine("220 Ready to start TLS") {
				return
			}
			tlsConn := tls.Server(conn, serverTLS)
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn = tlsConn
			isTLS = true
			s.mu.Lock()
			s.usedTLS = true
			s.mu.Unlock()
			reader = bufio.NewReader(conn)
			writer = bufio.NewWriter(conn)
		case strings.HasPrefix(upper, "AUTH PLAIN "):
			s.mu.Lock()
			s.authPayload = strings.TrimSpace(cmd[len("AUTH PLAIN "):])
			s.mu.Unlock()
			if !writeLine("235 Authentication successful") {
				return
			}
		case strings.HasPrefix(upper, "MAIL FROM:"):
			s.mu.Lock()
			s.envelopeFrom = strings.TrimSpace(cmd[len("MAIL FROM:"):])
			s.mu.Unlock()
			if !writeLine("250 OK") {
				return
			}
		case strings.HasPrefix(upper, "RCPT TO:"):
			s.mu.Lock()
			s.envelopeTo = strings.TrimSpace(cmd[len("RCPT TO:"):])
			s.mu.Unlock()
			if rcptReject != "" {
				writeLine(rcptReject)
				return
			}
			if !writeLine("250 OK") {
				return
			}
		case upper == "DATA":
			if !writeLine("354 End data with <CR><LF>.<CR><LF>") {
				return
			}
			var body strings.Builder
			for {
				dataLine, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				trimmed := strings.TrimRight(dataLine, "\r\n")
				if trimmed == "." {
					break
				}
				trimmed = strings.TrimPrefix(trimmed, "..")
				body.WriteString(trimmed)
				body.WriteString("\r\n")
			}
			s.mu.Lock()
			s.data = body.String()
			s.mu.Unlock()
			if !writeLine("250 Queued") {
				return
			}
		case upper == "QUIT":
			writeLine("221 Bye")
			return
		default:
			writeLine("502 Unsupported")
			return
		}
	}
}

func newTestSMTPMailer(cfg smtpmail.Config) (*SMTPMailer, error) {
	client, err := smtpmail.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return NewSMTPMailer(client), nil
}

func TestSMTPMailerInProcessTLS(t *testing.T) {
	cert, roots := selfSignedSMTPTestCert(t)
	serverTLS := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	clientTLS := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	wantAuth := base64.StdEncoding.EncodeToString([]byte("\x00mailer\x00smtp-pass"))

	t.Run("STARTTLS", func(t *testing.T) {
		srv := startTestSMTPServer(t, serverTLS, false, true, "", false)
		mailer, err := newTestSMTPMailer(smtpmail.Config{
			SMTPAddr:     srv.addr,
			SMTPUser:     "mailer",
			SMTPPassword: "smtp-pass",
			From:         "no-reply@example.test",
		})
		if err != nil {
			t.Fatal(err)
		}
		mailer.client.TLSConfig = clientTLS
		if err := mailer.SendVerificationMail(t.Context(), "user@example.test", identitybiz.VerificationPurposeSignIn, "654321"); err != nil {
			t.Fatal(err)
		}
		srv.close()
		if !srv.usedTLS || srv.authPayload != wantAuth || srv.envelopeFrom != "<no-reply@example.test>" ||
			srv.envelopeTo != "<user@example.test>" || !strings.Contains(srv.data, "654321") || !strings.Contains(srv.data, "10 分钟") {
			t.Fatalf("unexpected STARTTLS delivery: tls=%t auth=%q from=%q to=%q data=%q",
				srv.usedTLS, srv.authPayload, srv.envelopeFrom, srv.envelopeTo, srv.data)
		}
	})

	t.Run("implicit TLS", func(t *testing.T) {
		srv := startTestSMTPServer(t, serverTLS, true, false, "", false)
		mailer, err := newTestSMTPMailer(smtpmail.Config{
			SMTPAddr:     srv.addr,
			SMTPUser:     "mailer",
			SMTPPassword: "smtp-pass",
			From:         "no-reply@example.test",
		})
		if err != nil {
			t.Fatal(err)
		}
		mailer.client.ImplicitTLS = true
		mailer.client.TLSConfig = clientTLS
		if err := mailer.SendVerificationMail(t.Context(), "user@example.test", identitybiz.VerificationPurposeResetPassword, "112233"); err != nil {
			t.Fatal(err)
		}
		srv.close()
		if !srv.usedTLS || srv.authPayload != wantAuth || !strings.Contains(srv.data, "112233") || !strings.Contains(srv.data, "重置账号密码") {
			t.Fatalf("unexpected implicit TLS delivery: tls=%t data=%q", srv.usedTLS, srv.data)
		}
	})

	t.Run("plaintext rejected outside loopback and allowed on loopback", func(t *testing.T) {
		srv := startTestSMTPServer(t, nil, false, false, "", false)
		mailer, err := newTestSMTPMailer(smtpmail.Config{
			SMTPAddr:     srv.addr,
			SMTPUser:     "mailer",
			SMTPPassword: "smtp-pass",
			From:         "no-reply@example.test",
		})
		if err != nil {
			t.Fatal(err)
		}
		mailer.client.AllowPlaintext = func(net.Conn) bool { return false }
		if err := mailer.SendVerificationMail(t.Context(), "user@example.test", identitybiz.VerificationPurposeSignIn, "999000"); !errors.Is(err, errSMTPTLSRequired) {
			t.Fatalf("non-loopback plaintext error = %v, want errSMTPTLSRequired", err)
		}
		srv.close()
		if srv.authPayload != "" || srv.data != "" {
			t.Fatal("sent credentials or mail over rejected plaintext connection")
		}

		loopbackSrv := startTestSMTPServer(t, nil, false, false, "", false)
		loopbackMailer, err := newTestSMTPMailer(smtpmail.Config{
			SMTPAddr: loopbackSrv.addr,
			From:     "no-reply@example.test",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := loopbackMailer.SendVerificationMail(t.Context(), "user@example.test", identitybiz.VerificationPurposeAddContact, "223344"); err != nil {
			t.Fatalf("loopback plaintext failed: %v", err)
		}
		loopbackSrv.close()
		if !strings.Contains(loopbackSrv.data, "223344") {
			t.Fatalf("loopback delivery missing code: %q", loopbackSrv.data)
		}
	})

	t.Run("sanitized error hides recipient and code", func(t *testing.T) {
		srv := startTestSMTPServer(t, serverTLS, false, true, "550 5.1.1 <secret.target@example.test> rejected", false)
		mailer, err := newTestSMTPMailer(smtpmail.Config{
			SMTPAddr: srv.addr,
			From:     "no-reply@example.test",
		})
		if err != nil {
			t.Fatal(err)
		}
		mailer.client.TLSConfig = clientTLS
		err = mailer.SendVerificationMail(t.Context(), "secret.target@example.test", identitybiz.VerificationPurposeSignIn, "778899")
		if !errors.Is(err, errSMTPDelivery) {
			t.Fatalf("got %v, want errSMTPDelivery", err)
		}
		if strings.Contains(err.Error(), "secret.target@example.test") || strings.Contains(err.Error(), "778899") {
			t.Fatalf("sanitized error leaked sensitive fields: %v", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		srv := startTestSMTPServer(t, nil, false, false, "", true)
		mailer, err := newTestSMTPMailer(smtpmail.Config{
			SMTPAddr: srv.addr,
			From:     "no-reply@example.test",
		})
		if err != nil {
			t.Fatal(err)
		}
		mailer.client.Timeout = 50 * time.Millisecond
		err = mailer.SendVerificationMail(t.Context(), "user@example.test", identitybiz.VerificationPurposeSignIn, "123456")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout error = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestInvitationMailFormatAndHeaderSafety(t *testing.T) {
	const link = "https://account.example.test/invitations#token=ones_invite_abc123"
	from, to, raw, err := formatInvitationMail("Aster <no-reply@example.test>", "invitee@example.test", "星尘研发工作室", "张管理员", link)
	if err != nil {
		t.Fatal(err)
	}
	if from != "no-reply@example.test" || to != "invitee@example.test" {
		t.Fatalf("envelope = (%q, %q)", from, to)
	}
	head, body, ok := strings.Cut(string(raw), "\r\n\r\n")
	if !ok {
		t.Fatalf("missing header/body separator in %q", string(raw))
	}
	if !strings.Contains(head, "To: invitee@example.test") ||
		!strings.Contains(head, "Content-Type: text/plain; charset=utf-8") ||
		!strings.Contains(head, "Subject: =?utf-8?") {
		t.Fatalf("unexpected headers: %q", head)
	}
	if !strings.Contains(body, "星尘研发工作室") || !strings.Contains(body, "张管理员") ||
		!strings.Contains(body, link) || !strings.Contains(body, "7 天") {
		t.Fatalf("body missing expected invitation content: %q", body)
	}

	// Names containing CRLF or control characters must never inject headers.
	_, _, injectedRaw, err := formatInvitationMail(
		"no-reply@example.test",
		"invitee@example.test",
		"Acme\r\nBcc: evil@example.test",
		"Alice\nX-Injected: yes",
		link,
	)
	if err != nil {
		t.Fatalf("sanitized names should format safely: %v", err)
	}
	injectedHead, _, ok := strings.Cut(string(injectedRaw), "\r\n\r\n")
	if !ok || strings.Contains(injectedHead, "Bcc:") || strings.Contains(injectedHead, "X-Injected:") {
		t.Fatalf("header injection occurred: %q", injectedHead)
	}

	// Long UTF-8 organization names fold cleanly under RFC 2047 without failing header checks.
	longOrg := strings.Repeat("星尘研发协同平台", 8)
	if _, _, _, err := formatInvitationMail("no-reply@example.test", "invitee@example.test", longOrg, "管理员", link); err != nil {
		t.Fatalf("long UTF-8 organization name failed: %v", err)
	}

	for _, tc := range []struct {
		name, from, to, org, inviter, link string
	}{
		{"bad link crlf", "a@example.test", "u@example.test", "Org", "Admin", link + "\r\nBcc: x@example.test"},
		{"bad link scheme", "a@example.test", "u@example.test", "Org", "Admin", "javascript:alert(1)"},
		{"empty org", "a@example.test", "u@example.test", "\r\n\t", "Admin", link},
		{"empty inviter", "a@example.test", "u@example.test", "Org", "   ", link},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := formatInvitationMail(tc.from, tc.to, tc.org, tc.inviter, tc.link); !errors.Is(err, errInvalidMailHeader) {
				t.Fatalf("got %v, want errInvalidMailHeader", err)
			}
		})
	}

	// Delivery sends invitation mail over SMTP cleanly.
	srv := startTestSMTPServer(t, nil, false, false, "", false)
	mailer, err := newTestSMTPMailer(smtpmail.Config{SMTPAddr: srv.addr, From: "no-reply@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mailer.SendInvitationMail(t.Context(), "invitee@example.test", "星尘组织", "管理员", link); err != nil {
		t.Fatal(err)
	}
	srv.close()
	if !strings.Contains(srv.data, link) || !strings.Contains(srv.data, "星尘组织") || !strings.Contains(srv.data, "7 天") {
		t.Fatalf("delivered invitation mail missing fields: %q", srv.data)
	}

	at := time.Date(2026, 12, 25, 1, 2, 3, 0, time.UTC)
	if _, _, raw, err := formatEmergencyAccessMail("no-reply@example.test", "owner@example.test", "星尘组织", "应急管理员", at); err != nil {
		t.Fatalf("formatEmergencyAccessMail failed: %v", err)
	} else if !strings.Contains(string(raw), "星尘组织") || !strings.Contains(string(raw), "应急管理员") || !strings.Contains(string(raw), "2026-12-25T01:02:03Z") {
		t.Fatalf("emergency alert mail missing fields: %q", string(raw))
	}
	if _, _, _, err := formatEmergencyAccessMail("no-reply@example.test", "owner@example.test", "", "管理员", at); !errors.Is(err, errInvalidMailHeader) {
		t.Fatalf("got %v, want errInvalidMailHeader", err)
	}
}
