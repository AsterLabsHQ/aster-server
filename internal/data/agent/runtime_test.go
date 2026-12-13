package agent

import (
	"crypto/sha256"
	"strings"
	"testing"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestRuntimeTokenFormat(t *testing.T) {
	const runtimeID = "019415a9-9af7-7ba0-b203-1247ee7f79b8"
	token, digest := newRuntimeToken(runtimeID)
	next, _ := newRuntimeToken(runtimeID)
	if token == next || digest != sha256.Sum256([]byte(token)) {
		t.Fatal("expected independent credentials and a digest of the entire token")
	}
	if got, ok := runtimeTokenID(token); !ok || got != runtimeID {
		t.Fatal("generated token did not identify its runtime")
	}

	const prefix = "art1_" + runtimeID + "."
	secret := strings.Repeat("A", 43)
	if got, ok := runtimeTokenID(prefix + secret); !ok || got != runtimeID {
		t.Fatal("canonical 32-byte secret rejected")
	}
	for _, raw := range []string{
		"", token + "=", " " + token, token + "\n",
		"aru1_" + runtimeID + "." + secret,
		"art1_" + strings.ToUpper(runtimeID) + "." + secret,
		"art1_" + strings.Replace(runtimeID, "-7", "-4", 1) + "." + secret,
		"art1_" + runtimeID + "-" + secret,
		prefix + secret[:42], prefix + secret + "A",
		prefix + secret[:42] + "B", // nonzero trailing bits
		prefix + secret[:42] + "\n", prefix + secret[:42] + "+",
	} {
		if _, ok := runtimeTokenID(raw); ok {
			t.Error("accepted a noncanonical runtime token")
		}
		subject, epoch, err := NewService(nil).ResolveRuntimeToken(t.Context(), "test-org", raw)
		if !errs.HasCode(err, errs.CodeUnauthenticated) || subject != (authz.Subject{}) || epoch != 0 {
			t.Error("invalid credentials must be rejected before accessing the database")
		}
	}
}

func TestRuntimeRejectsUnsafeName(t *testing.T) {
	for _, name := range []string{
		"", " ", " leading", "trailing ", "line\nbreak", "tab\tname", "\x00", "\xff",
		strings.Repeat("镜", 121), "worker art1_private", "aru1_private", "ones_pat_private",
	} {
		_, err := NewService(nil).IssueRuntime(t.Context(), agentbiz.Command{}, agentbiz.IssueInput{Name: name})
		if !errs.HasCode(err, "invalid_agent_runtime_name") {
			t.Error("accepted invalid runtime name")
		}
	}
}

func TestRuntimeSecretRequiresCommit(t *testing.T) {
	issued, err := issuedRuntime(agentbiz.Result{ID: "runtime"}, "secret", false, nil)
	if err != nil || issued.Token == "" {
		t.Fatal("expected a credential after a successful commit")
	}
	failed, err := issuedRuntime(agentbiz.Result{ID: "runtime"}, "secret", false, errs.Conflict("failed", "failed"))
	if !errs.HasCode(err, "failed") || failed != (agentbiz.IssuedRuntime{}) {
		t.Fatal("failed transaction returned data")
	}
}

func TestRuntimeRejectsInvalidScopeAndRevision(t *testing.T) {
	const runtimeID = "019415a9-9af7-7ba0-b203-1247ee7f79b8"
	service := NewService(nil)
	token, _ := newRuntimeToken(runtimeID)
	for _, tenant := range []string{"", " test-org", "test-org\x00"} {
		_, _, err := service.ResolveRuntimeToken(t.Context(), tenant, token)
		if !errs.HasCode(err, errs.CodeUnauthenticated) {
			t.Error("invalid tenant accepted")
		}
	}
	for _, revision := range []int64{0, -1} {
		_, rotateErr := service.RotateRuntime(t.Context(), agentbiz.Command{}, runtimeID, revision)
		_, revokeErr := service.RevokeRuntime(t.Context(), agentbiz.Command{}, runtimeID, revision)
		if !errs.HasCode(rotateErr, errs.CodeInvalidRevision) || !errs.HasCode(revokeErr, errs.CodeInvalidRevision) {
			t.Error("invalid revision accepted")
		}
	}
	_, err := service.Runtime(t.Context(), authz.Subject{}, strings.ToUpper(runtimeID))
	if !errs.HasCode(err, "agent_runtime_not_found") {
		t.Error("noncanonical runtime ID accepted")
	}
}
