package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
)

type runTokenResolver struct {
	agentbiz.ToolRepo
}

func (runTokenResolver) ResolveRunToken(_ context.Context, tenantID, token string) (agentbiz.RunScope, error) {
	if tenantID != "studio" || token != "aru1_test" {
		return agentbiz.RunScope{}, identityapi.ErrUnauthenticated
	}
	return agentbiz.RunScope{RecordID: "item"}, nil
}

func TestWorkItemCredentialsWithoutAgentManagement(t *testing.T) {
	s := service{secureCookies: true, agentTools: runTokenResolver{}}
	r := httptest.NewRequest("POST", "https://studio.example.test/open/v1/agent-runtime/v1/mcp", nil)
	r.Header.Set("Authorization", "Bearer aru1_test")
	auth, err := s.authenticateAgent(t.Context(), r, "studio", authz.CredentialAgentRun)
	if err != nil || auth.run.RecordID != "item" || auth.runToken != "aru1_test" {
		t.Fatalf("run credential did not reach the tool resolver: %v", err)
	}
	if _, err := s.authenticateAgent(t.Context(), r, "studio", authz.CredentialAgentRuntime); !errors.Is(err, identityapi.ErrUnauthenticated) {
		t.Fatalf("runtime credential with only tool access: %v", err)
	}
}
