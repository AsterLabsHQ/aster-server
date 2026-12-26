package agent

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	controlpb "github.com/AsterLabsHQ/aster-proto/business/support/agent/identity/v1"
	toolspb "github.com/AsterLabsHQ/aster-proto/business/support/agent/workitem/v1"
	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// AllowsRunBearer identifies the only routes that accept a run credential.
func AllowsRunBearer(entry routeauth.HTTPEntry) bool {
	return entry.Credentials == authz.CredentialAgentRun &&
		(entry.Binding == routeauth.HTTP(controlpb.OperationControlAgentsAPIAskAgentRunQuestion) ||
			entry.Binding == routeauth.HTTP(toolspb.OperationControlAgentToolsAPICallAgentRunTools))
}

func (h *Handler) runAction(binding routeauth.Binding, action string, credentials authz.CredentialSet, fields ...string) Route {
	entry := routeauth.HTTPEntry{Binding: binding, Credentials: credentials}
	handler := func(ctx kratoshttp.Context, caller Caller) error {
		subject := caller.Subject
		if ctx.Request().URL.RawQuery != "" {
			return h.hooks.WriteError(ctx, 400, "invalid_query", "query parameters are not accepted")
		}
		key, ok := h.hooks.ReadIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		if key == "" {
			return h.hooks.WriteError(ctx, 400, "invalid_idempotency_key", "supply one Idempotency-Key")
		}
		project, run := ctx.Vars().Get("projectId"), ctx.Vars().Get("runId")
		if AllowsRunBearer(entry) {
			if subject.ProjectID() != project || subject.RunID() != run {
				return h.hooks.WriteError(ctx, 404, "agent_run_not_found", "run not found")
			}
			var input agentbiz.AskInput
			ok = h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, h.agentFields(fields...), &input)
			if !ok {
				return nil
			}
			// Pass the original proof for a second check inside the write transaction.
			_, token, _ := strings.Cut(ctx.Header().Get("Authorization"), " ")
			out, err := h.repo.Ask(ctx, subject, token, key, project, run, input)
			return h.runtimeResponse(ctx, caller.RequestID, out, err)
		}
		if credentials == authz.CredentialMemberSession {
			origins := ctx.Request().Header.Values("Origin")
			if len(origins) != 1 || origins[0] != caller.Origin {
				return h.hooks.WriteError(ctx, 403, "invalid_origin", "send the current organization origin")
			}
		}
		var input agentbiz.ActionInput
		ok = h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, h.agentFields(fields...), &input)
		if !ok {
			return nil
		}
		if action == "answer" || action == "confirm-stopped" {
			name, bits := "seq", 64
			if action == "confirm-stopped" {
				name, bits = "attempt", 32
			}
			raw := ctx.Vars().Get(name)
			n, err := strconv.ParseInt(raw, 10, bits)
			if err != nil || n < 1 || strconv.FormatInt(n, 10) != raw {
				return h.hooks.WriteError(ctx, 400, "invalid_path", "expected a positive sequence or attempt number")
			}
			if name == "seq" {
				input.QuestionSeq = n
			} else {
				input.Attempt = int(n)
			}
		}
		if h.repo == nil {
			return h.hooks.HandleError(ctx, caller.RequestID, errors.New("agent service unavailable"))
		}
		cmd := agentbiz.Command{Subject: subject, RequestID: caller.RequestID, IdempotencyKey: key}
		out, err := h.repo.ActOnRun(ctx, cmd, project, run, action, input)
		if err != nil {
			return h.hooks.HandleError(ctx, caller.RequestID, err)
		}
		return ctx.JSON(http.StatusOK, out)
	}
	return Route{Entry: entry, Handler: handler}
}

func (h *Handler) validateActivities(raw []byte) error {
	var report struct{ Items []json.RawMessage }
	if h.agentFields("items")(raw) != nil || json.Unmarshal(raw, &report) != nil {
		return errInvalidAgentBody
	}
	activity, plan, summarized := h.agentFields("kind", "summary"), h.agentFields("kind", "steps"), h.agentFields("kind", "steps", "summary")
	step := h.agentFields("id", "title", "status")
	for _, item := range report.Items {
		if activity(item) == nil {
			continue
		}
		var planned struct{ Steps []json.RawMessage }
		if plan(item) != nil && summarized(item) != nil || json.Unmarshal(item, &planned) != nil || len(planned.Steps) == 0 {
			return errInvalidAgentBody
		}
		for _, raw := range planned.Steps {
			if err := step(raw); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h *Handler) validateUsage(raw []byte) error {
	var sample map[string]json.RawMessage
	if json.Unmarshal(raw, &sample) != nil {
		return errInvalidAgentBody
	}
	required := []string{"sampleNo", "inputTokens", "outputTokens"}
	if sample["costMicros"] != nil || sample["currency"] != nil {
		required = append(required, "costMicros", "currency")
	}
	return h.agentFields(required...)(raw)
}

func (h *Handler) validateFinish(raw []byte) error {
	var fields map[string]json.RawMessage
	if h.hooks.ValidateObjectProperties(raw, "status", "reason", "summary", "usage") != nil || json.Unmarshal(raw, &fields) != nil || fields["status"] == nil {
		return errInvalidAgentBody
	}
	if usage := fields["usage"]; usage != nil {
		return h.validateUsage(usage)
	}
	return nil
}
