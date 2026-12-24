package identity

import (
	"bytes"
	"crypto/hmac"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

func TestGenerateVerificationCodeFormatAndDistribution(t *testing.T) {
	seen := make(map[string]bool)
	for range 32 {
		code, err := generateVerificationCode()
		if err != nil {
			t.Fatal(err)
		}
		if !validVerificationCodeFormat(code) {
			t.Fatalf("invalid 6-digit code %q", code)
		}
		seen[code] = true
	}
	if len(seen) < 2 {
		t.Fatalf("expected random 6-digit codes, got %v", seen)
	}
}

func TestSecretsCodeMACAndSealScope(t *testing.T) {
	var nilSecrets *Secrets
	id := uuid.New()
	if _, err := nilSecrets.codeMAC(id, identitybiz.VerificationPurposeSignIn, "user@example.test", "123456"); !errs.HasCode(err, "identity_key_not_configured") {
		t.Fatalf("nil secrets codeMAC = %v, want identity_key_not_configured", err)
	}
	if _, err := nilSecrets.seal("scope", "value"); !errs.HasCode(err, "identity_key_not_configured") {
		t.Fatalf("nil secrets seal = %v, want identity_key_not_configured", err)
	}
	if public, ok := errs.As(identityKeyRequired()); !ok || public.Status != http.StatusConflict {
		t.Fatalf("identityKeyRequired = %v, want 409", identityKeyRequired())
	}

	secrets, err := NewSecrets(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewSecrets(bytes.Repeat([]byte{0x43}, 32))
	if err != nil {
		t.Fatal(err)
	}

	base, err := secrets.codeMAC(id, identitybiz.VerificationPurposeSignIn, "user@example.test", "012345")
	if err != nil {
		t.Fatal(err)
	}
	if len(base) != 32 {
		t.Fatalf("code MAC length = %d, want 32", len(base))
	}
	again, err := secrets.codeMAC(id, identitybiz.VerificationPurposeSignIn, "user@example.test", "012345")
	if err != nil || !hmac.Equal(base, again) {
		t.Fatalf("identical inputs produced different MACs: err=%v", err)
	}

	for name, mac := range map[string][]byte{
		"other challenge": mustCodeMAC(t, secrets, uuid.New(), identitybiz.VerificationPurposeSignIn, "user@example.test", "012345"),
		"other purpose":   mustCodeMAC(t, secrets, id, identitybiz.VerificationPurposeResetPassword, "user@example.test", "012345"),
		"other target":    mustCodeMAC(t, secrets, id, identitybiz.VerificationPurposeSignIn, "other@example.test", "012345"),
		"other code":      mustCodeMAC(t, secrets, id, identitybiz.VerificationPurposeSignIn, "user@example.test", "012346"),
		"other key":       mustCodeMAC(t, other, id, identitybiz.VerificationPurposeSignIn, "user@example.test", "012345"),
	} {
		if hmac.Equal(base, mac) {
			t.Errorf("%s matched base code MAC", name)
		}
	}

	scope := identityMessageSealScope(id)
	sealed, err := secrets.seal(scope, `{"code":"012345"}`)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := secrets.open(scope, sealed)
	if err != nil || opened != `{"code":"012345"}` {
		t.Fatalf("open returned %q, %v", opened, err)
	}
	if _, err := secrets.open(identityMessageSealScope(uuid.New()), sealed); err == nil {
		t.Fatal("open accepted mismatched row scope")
	}
	if _, err := other.open(scope, sealed); err == nil {
		t.Fatal("open accepted wrong identity key")
	}
}

func mustCodeMAC(t *testing.T, s *Secrets, id uuid.UUID, purpose, target, code string) []byte {
	t.Helper()
	mac, err := s.codeMAC(id, purpose, target, code)
	if err != nil {
		t.Fatal(err)
	}
	return mac
}
