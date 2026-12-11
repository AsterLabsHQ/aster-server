package identity

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/platform/errs"
)

func TestAnonymousPasswordLoginRejectionMessage(t *testing.T) {
	const want = "登录名或密码不正确，或多次失败后暂时无法登录，请稍后再试"
	failure, ok := errs.As(invalidLoginCredentials())
	if !ok || failure.Status != http.StatusUnauthorized || failure.Code != "invalid_login_credentials" || failure.Message != want {
		t.Fatalf("anonymous password login rejection = %#v, want 401 invalid_login_credentials with %q", failure, want)
	}
}
