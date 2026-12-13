package agent

import (
	"net/http"
	"net/http/httptest"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
)

type pollRepo struct{ agentbiz.Repo }

func (pollRepo) PollRetrySeconds() int { return 17 }

func TestAgentRuntimeEmptyPollUsesPolicy(t *testing.T) {
	h := NewHandler(pollRepo{}, Hooks{})
	server := kratoshttp.NewServer()
	server.Route("/").Handle(http.MethodPost, "/claim", func(ctx kratoshttp.Context) error {
		return h.runtimeResponse(ctx, "poll", (*agentbiz.ClaimResult)(nil), nil)
	})
	resp := httptest.NewRecorder()
	server.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/claim", nil))
	if resp.Code != http.StatusNoContent || resp.Header().Get("Retry-After") != "17" {
		t.Fatalf("empty poll returned %d, Retry-After %q", resp.Code, resp.Header().Get("Retry-After"))
	}
}
