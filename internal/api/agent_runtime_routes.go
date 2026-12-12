package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"

	identityapi "ones.local/backend/internal/api/identity"
	"ones.local/backend/internal/domain/agent"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

const (
	runtimeControl = "/open/v1/agent-runtime/v1"
	runtimeAttempt = runtimeControl + "/projects/{projectId}/runs/{runId}/attempts/{attempt}"
)

// Keep runtime and run authentication separate from the member and installation
// resolver. A daemon must never inherit a browser session or choose a tenant.
func (s service) authenticateAgent(ctx context.Context, r *http.Request, tenantID string, credential authz.CredentialSet) (authenticatedHTTPRequest, error) {
	if !s.secureRuntimeTransport(r) {
		return authenticatedHTTPRequest{}, errs.Forbidden("https_required", "runtime control requires HTTPS")
	}
	values := r.Header.Values("Authorization")
	if len(values) != 1 || len(r.Header.Values("Cookie")) != 0 || s.agents == nil {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	var auth authenticatedHTTPRequest
	auth.credential = credential
	var err error
	if credential == authz.CredentialAgentRun {
		auth.subject, err = s.agents.ResolveRunToken(ctx, tenantID, token)
	} else {
		auth.subject, auth.runtimeEpoch, err = s.agents.ResolveRuntimeToken(ctx, tenantID, token)
	}
	if public, ok := errs.As(err); ok && public.Status == http.StatusUnauthorized {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	return auth, err
}

type runtimeOperation func(kratoshttp.Context, agent.RuntimeCommand, agent.AttemptRef) error

func (s service) agentRuntimeRoutes() []authorizationHTTPBinding {
	return []authorizationHTTPBinding{
		runtimePost(s, runtimeControl+"/register", agentFields("protocolVersion", "profiles", "models", "tools"),
			func(ctx context.Context, cmd agent.RuntimeCommand, _ agent.AttemptRef, input agent.RegisterInput) (agent.Registration, error) {
				return s.agents.Register(ctx, cmd, input)
			}),
		runtimePost(s, runtimeControl+"/heartbeat", validateRuntimeHeartbeat,
			func(ctx context.Context, cmd agent.RuntimeCommand, _ agent.AttemptRef, input agent.HeartbeatInput) (agent.HeartbeatResult, error) {
				return s.agents.Heartbeat(ctx, cmd, input)
			}),
		runtimePost(s, runtimeControl+"/claim", agentFields("claimKey"),
			func(ctx context.Context, cmd agent.RuntimeCommand, _ agent.AttemptRef, input agent.ClaimInput) (*agent.ClaimResult, error) {
				return s.agents.Claim(ctx, cmd, input)
			}),
		runtimePost(s, runtimeAttempt+"/start", agentFields("configDigest"), s.agents.Start),
		runtimePost(s, runtimeAttempt+"/token:rotate", agentFields("expectedTokenEpoch"), s.agents.RotateRunToken),
		runtimePost(s, runtimeAttempt+"/heartbeat", agentFields("heartbeatSeq"), s.agents.Renew),
		runtimePost(s, runtimeAttempt+"/activities", validateActivities, s.agents.ReportActivities),
		runtimePost(s, runtimeAttempt+"/usage", validateUsage, s.agents.ReportUsage),
		runtimePost(s, runtimeAttempt+"/finish", validateFinish, s.agents.Finish),
		runtimePost(s, runtimeAttempt+"/stopped", agentFields(), s.agents.Stopped),
		s.runtimeRoute(http.MethodGet, runtimeAttempt, func(ctx kratoshttp.Context, cmd agent.RuntimeCommand, ref agent.AttemptRef) error {
			if requestHasBody(ctx.Request()) {
				return writeError(ctx, http.StatusBadRequest, "unexpected_body", "inspect does not accept a request body")
			}
			value, err := s.agents.Inspect(ctx, cmd, ref)
			return s.runtimeResponse(ctx, cmd.RequestID, value, err)
		}),
	}
}

func validateRuntimeHeartbeat(raw []byte) error {
	var input struct {
		Attempts []json.RawMessage `json:"attempts"`
	}
	if agentFields("attempts")(raw) != nil || json.Unmarshal(raw, &input) != nil {
		return errInvalidAgentBody
	}
	check := agentFields("projectId", "runId", "attempt")
	for _, ref := range input.Attempts {
		if err := check(ref); err != nil {
			return err
		}
	}
	return nil
}

func runtimePost[T, R any](s service, path string, validate func([]byte) error,
	run func(context.Context, agent.RuntimeCommand, agent.AttemptRef, T) (R, error),
) authorizationHTTPBinding {
	return s.runtimeRoute(http.MethodPost, path, func(ctx kratoshttp.Context, cmd agent.RuntimeCommand, ref agent.AttemptRef) error {
		key, ok := readIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		if key == "" {
			return writeError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply one Idempotency-Key")
		}
		cmd.IdempotencyKey = key
		limit := int64(maxJSONBody)
		if path == runtimeAttempt+"/activities" {
			limit = maxConfigJSONBody
		}
		input, ok := readJSONWithValidator[T](ctx, limit, validate)
		if !ok {
			return nil
		}
		result, err := run(ctx, cmd, ref, input)
		return s.runtimeResponse(ctx, cmd.RequestID, result, err)
	})
}

func (s service) runtimeRoute(method, path string, run runtimeOperation) authorizationHTTPBinding {
	entry := authz.HTTPEntry{Method: method, Path: path, Credentials: authz.CredentialAgentRuntime}
	handler := s.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, req authenticatedHTTPRequest, subject authz.Subject) error {
		if ctx.Request().URL.RawQuery != "" {
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "runtime requests do not accept query parameters")
		}
		instance := ctx.Header().Get("X-Runtime-Instance-Id")
		id, err := uuid.Parse(instance)
		if len(ctx.Header().Values("X-Runtime-Instance-Id")) != 1 || err != nil || id == uuid.Nil || id.String() != instance {
			return writeError(ctx, http.StatusBadRequest, "invalid_instance_id", "supply one canonical X-Runtime-Instance-Id UUID")
		}
		cmd := agent.RuntimeCommand{Subject: subject, KeyEpoch: req.runtimeEpoch, RequestID: req.requestID, InstanceID: instance}
		var ref agent.AttemptRef
		if raw := ctx.Vars().Get("attempt"); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || n < 1 || strconv.FormatInt(n, 10) != raw {
				return writeError(ctx, http.StatusBadRequest, "invalid_path", "supply a positive attempt number")
			}
			ref = agent.AttemptRef{ProjectID: ctx.Vars().Get("projectId"), RunID: ctx.Vars().Get("runId"), Attempt: int(n)}
		}
		return run(ctx, cmd, ref)
	})
	return authorizationHTTPBinding{entry: entry, handler: handler}
}

type runtimeMetadata struct {
	RequestID  string    `json:"requestId"`
	ServerTime time.Time `json:"serverTime"`
}

func (s service) runtimeResponse(ctx kratoshttp.Context, requestID string, value any, err error) error {
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	meta := runtimeMetadata{RequestID: requestID, ServerTime: time.Now().UTC()}
	switch v := value.(type) {
	case agent.Registration:
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			agent.Registration
		}{meta, v})
	case agent.HeartbeatResult:
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			agent.HeartbeatResult
		}{meta, v})
	case *agent.ClaimResult:
		if v == nil {
			ctx.Response().Header().Set("Date", meta.ServerTime.Format(http.TimeFormat))
			ctx.Response().Header().Set("Retry-After", strconv.Itoa(s.agents.PollRetrySeconds()))
			ctx.Response().WriteHeader(http.StatusNoContent)
			return nil
		}
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			*agent.ClaimResult
		}{meta, v})
	case agent.ActionResult:
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			agent.ActionResult
		}{meta, v})
	case agent.Execution:
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			agent.Execution
		}{meta, v})
	case agent.AttemptStatus:
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			agent.AttemptStatus
		}{meta, v})
	default:
		return s.storeError(ctx, requestID, errors.New("unknown runtime response"))
	}
}
