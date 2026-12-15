package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"

	controlpb "github.com/AsterLabsHQ/aster-proto/business/support/agent/identity/v1"
	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

type runtimeOperation func(kratoshttp.Context, agentbiz.RuntimeCommand, agentbiz.AttemptRef) error

func (h *Handler) runtimeRoutes() []Route {
	return []Route{
		runtimePost(h, routeauth.HTTP(controlpb.OperationControlAgentsAPIRegisterAgentRuntime), h.agentFields("protocolVersion", "profiles", "models", "tools"),
			func(repo agentbiz.Repo, ctx context.Context, cmd agentbiz.RuntimeCommand, _ agentbiz.AttemptRef, input agentbiz.RegisterInput) (agentbiz.Registration, error) {
				return repo.Register(ctx, cmd, input)
			}),
		runtimePost(h, routeauth.HTTP(controlpb.OperationControlAgentsAPIHeartbeatAgentRuntime), h.validateRuntimeHeartbeat,
			func(repo agentbiz.Repo, ctx context.Context, cmd agentbiz.RuntimeCommand, _ agentbiz.AttemptRef, input agentbiz.HeartbeatInput) (agentbiz.HeartbeatResult, error) {
				return repo.Heartbeat(ctx, cmd, input)
			}),
		runtimePost(h, routeauth.HTTP(controlpb.OperationControlAgentsAPIClaimAgentRun), h.agentFields("claimKey"),
			func(repo agentbiz.Repo, ctx context.Context, cmd agentbiz.RuntimeCommand, _ agentbiz.AttemptRef, input agentbiz.ClaimInput) (*agentbiz.ClaimResult, error) {
				return repo.Claim(ctx, cmd, input)
			}),
		runtimePost(h, routeauth.HTTP(controlpb.OperationControlAgentsAPIStartAgentAttempt), h.agentFields("configDigest"), agentbiz.Repo.Start),
		runtimePost(h, routeauth.HTTP(controlpb.OperationControlAgentsAPIRotateAgentRunToken), h.agentFields("expectedTokenEpoch"), agentbiz.Repo.RotateRunToken),
		runtimePost(h, routeauth.HTTP(controlpb.OperationControlAgentsAPIRenewAgentAttempt), h.agentFields("heartbeatSeq"), agentbiz.Repo.Renew),
		runtimePost(h, routeauth.HTTP(controlpb.OperationControlAgentsAPIReportAgentActivities), h.validateActivities, agentbiz.Repo.ReportActivities),
		runtimePost(h, routeauth.HTTP(controlpb.OperationControlAgentsAPIReportAgentUsage), h.validateUsage, agentbiz.Repo.ReportUsage),
		runtimePost(h, routeauth.HTTP(controlpb.OperationControlAgentsAPIFinishAgentAttempt), h.validateFinish, agentbiz.Repo.Finish),
		runtimePost(h, routeauth.HTTP(controlpb.OperationControlAgentsAPIStopAgentAttempt), h.agentFields(), agentbiz.Repo.Stopped),
		h.runtimeRoute(routeauth.HTTP(controlpb.OperationControlAgentsAPIInspectAgentAttempt), func(ctx kratoshttp.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef) error {
			if h.hooks.RequestHasBody(ctx.Request()) {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_body", "inspect does not accept a request body")
			}
			value, err := h.repo.Inspect(ctx, cmd, ref)
			return h.runtimeResponse(ctx, cmd.RequestID, value, err)
		}),
	}
}

func (h *Handler) validateRuntimeHeartbeat(raw []byte) error {
	var input struct {
		Attempts []json.RawMessage `json:"attempts"`
	}
	if h.agentFields("attempts")(raw) != nil || json.Unmarshal(raw, &input) != nil {
		return errInvalidAgentBody
	}
	check := h.agentFields("projectId", "runId", "attempt")
	for _, ref := range input.Attempts {
		if err := check(ref); err != nil {
			return err
		}
	}
	return nil
}

func runtimePost[T, R any](h *Handler, binding routeauth.Binding, validate func([]byte) error,
	run func(agentbiz.Repo, context.Context, agentbiz.RuntimeCommand, agentbiz.AttemptRef, T) (R, error),
) Route {
	return h.runtimeRoute(binding, func(ctx kratoshttp.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef) error {
		key, ok := h.hooks.ReadIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		if key == "" {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply one Idempotency-Key")
		}
		cmd.IdempotencyKey = key
		limit := h.hooks.JSONBodyLimit
		if binding == routeauth.HTTP(controlpb.OperationControlAgentsAPIReportAgentActivities) {
			limit = h.hooks.ConfigBodyLimit
		}
		var input T
		if !h.hooks.ReadJSON(ctx, limit, validate, &input) {
			return nil
		}
		result, err := run(h.repo, ctx, cmd, ref, input)
		return h.runtimeResponse(ctx, cmd.RequestID, result, err)
	})
}

func (h *Handler) runtimeRoute(binding routeauth.Binding, run runtimeOperation) Route {
	entry := routeauth.HTTPEntry{Binding: binding, Credentials: authz.CredentialAgentRuntime}
	handler := func(ctx kratoshttp.Context, caller Caller) error {
		subject := caller.Subject
		if ctx.Request().URL.RawQuery != "" {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "runtime requests do not accept query parameters")
		}
		instance := ctx.Header().Get("X-Runtime-Instance-Id")
		id, err := uuid.Parse(instance)
		if len(ctx.Header().Values("X-Runtime-Instance-Id")) != 1 || err != nil || id == uuid.Nil || id.String() != instance {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_instance_id", "supply one canonical X-Runtime-Instance-Id UUID")
		}
		cmd := agentbiz.RuntimeCommand{Subject: subject, KeyEpoch: caller.RuntimeEpoch, RequestID: caller.RequestID, InstanceID: instance}
		var ref agentbiz.AttemptRef
		if raw := ctx.Vars().Get("attempt"); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || n < 1 || strconv.FormatInt(n, 10) != raw {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_path", "supply a positive attempt number")
			}
			ref = agentbiz.AttemptRef{ProjectID: ctx.Vars().Get("projectId"), RunID: ctx.Vars().Get("runId"), Attempt: int(n)}
		}
		return run(ctx, cmd, ref)
	}
	return Route{Entry: entry, Handler: handler}
}

type runtimeMetadata struct {
	RequestID  string    `json:"requestId"`
	ServerTime time.Time `json:"serverTime"`
}

func (h *Handler) runtimeResponse(ctx kratoshttp.Context, requestID string, value any, err error) error {
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	meta := runtimeMetadata{RequestID: requestID, ServerTime: time.Now().UTC()}
	switch v := value.(type) {
	case agentbiz.Registration:
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			agentbiz.Registration
		}{meta, v})
	case agentbiz.HeartbeatResult:
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			agentbiz.HeartbeatResult
		}{meta, v})
	case *agentbiz.ClaimResult:
		if v == nil {
			ctx.Response().Header().Set("Date", meta.ServerTime.Format(http.TimeFormat))
			ctx.Response().Header().Set("Retry-After", strconv.Itoa(h.repo.PollRetrySeconds()))
			ctx.Response().WriteHeader(http.StatusNoContent)
			return nil
		}
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			*agentbiz.ClaimResult
		}{meta, v})
	case agentbiz.ActionResult:
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			agentbiz.ActionResult
		}{meta, v})
	case agentbiz.Execution:
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			agentbiz.Execution
		}{meta, v})
	case agentbiz.AttemptStatus:
		return ctx.JSON(http.StatusOK, struct {
			runtimeMetadata
			agentbiz.AttemptStatus
		}{meta, v})
	default:
		return h.hooks.HandleError(ctx, requestID, errors.New("unknown runtime response"))
	}
}
