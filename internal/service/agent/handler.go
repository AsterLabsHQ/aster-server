// Package agent adapts the agent administration and run APIs to the domain.
package agent

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identitypb "github.com/AsterLabsHQ/aster-proto/business/identity/v1"
	controlpb "github.com/AsterLabsHQ/aster-proto/business/support/agent/identity/v1"
	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// Caller contains the identity and origin verified by the server.
type Caller struct {
	Subject      authz.Subject
	RequestID    string
	Origin       string
	RuntimeEpoch int64
}

// Hooks apply the common transport and JSON validation rules to agent routes.
type Hooks struct {
	ReadJSON                 func(kratoshttp.Context, int64, func([]byte) error, any) bool
	JSONBodyLimit            int64
	ConfigBodyLimit          int64
	RequestHasBody           func(*http.Request) bool
	RecordBodyLimit          int64
	ReadIdempotencyKey       func(kratoshttp.Context) (string, bool)
	ValidateObjectProperties func([]byte, ...string) error
	ValidIdentifier          func(string) bool
	NonnegativeRevision      func(json.RawMessage) bool
	SecureTransport          func(*http.Request) bool
	WriteError               func(kratoshttp.Context, int, string, string) error
	HandleError              func(kratoshttp.Context, string, error) error
}

type Route struct {
	Entry   routeauth.HTTPEntry
	Handler func(kratoshttp.Context, Caller) error
}

type Handler struct {
	repo  agentbiz.Repo
	hooks Hooks
}

func NewHandler(repo agentbiz.Repo, hooks Hooks) *Handler {
	return &Handler{repo: repo, hooks: hooks}
}

type runtimeRevision struct {
	ExpectedRevision int64 `json:"expectedRevision"`
}

func (h *Handler) Routes() []Route {
	type read func(kratoshttp.Context, authz.Subject) (any, error)
	get := func(binding routeauth.Binding, load read) Route {
		return Route{
			Entry: routeauth.HTTPEntry{Binding: binding, Credentials: authz.MemberCredentials},
			Handler: func(ctx kratoshttp.Context, caller Caller) error {
				if h.repo == nil {
					return h.hooks.HandleError(ctx, caller.RequestID, errors.New("agent service unavailable"))
				}
				value, err := load(ctx, caller.Subject)
				if err != nil {
					return h.hooks.HandleError(ctx, caller.RequestID, err)
				}
				return ctx.JSON(http.StatusOK, value)
			},
		}
	}
	routes := []Route{
		h.startRunRoute(),
		h.runAction(routeauth.HTTP(controlpb.OperationControlAgentsAPIAskAgentRunQuestion), "ask", authz.CredentialAgentRun, "question"),
		h.runAction(routeauth.HTTP(identitypb.OperationAgentsAPIAnswerAgentRunQuestion), "answer", authz.MemberCredentials, "expectedRevision", "answer"),
		h.runAction(routeauth.HTTP(identitypb.OperationAgentsAPICancelAgentRun), "cancel", authz.MemberCredentials, "expectedRevision"),
		h.runAction(routeauth.HTTP(identitypb.OperationAgentsAPISuspendAgentRun), "suspend", authz.MemberCredentials, "expectedRevision"),
		h.runAction(routeauth.HTTP(identitypb.OperationAgentsAPIResumeAgentRun), "resume", authz.MemberCredentials, "expectedRevision"),
		h.runAction(routeauth.HTTP(identitypb.OperationAgentsAPIConfirmStoppedAgentAttempt), "confirm-stopped", authz.CredentialMemberSession, "expectedRevision", "reason"),
		get(routeauth.HTTP(identitypb.OperationAgentsAPIListAgentRuns), h.listRuns),
		get(routeauth.HTTP(identitypb.OperationAgentsAPIGetAgentRun), func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			return h.repo.Run(ctx, subject, ctx.Vars().Get("projectId"), ctx.Vars().Get("runId"))
		}),
		get(routeauth.HTTP(identitypb.OperationAgentsAPIListAgentRunActivities), h.runActivities),
		get(routeauth.HTTP(identitypb.OperationAgentsAPIListAgentRuntimes), func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			items, err := h.repo.ListRuntimes(ctx, subject)
			return map[string]any{"items": items}, err
		}),
		get(routeauth.HTTP(identitypb.OperationAgentsAPIGetAgentRuntime), func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			return h.repo.Runtime(ctx, subject, ctx.Vars().Get("runtimeId"))
		}),
		get(routeauth.HTTP(identitypb.OperationAgentsAPIListAgentConfigurations), func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			items, err := h.repo.ListAgents(ctx, subject)
			return map[string]any{"items": items}, err
		}),
		get(routeauth.HTTP(identitypb.OperationAgentsAPIGetAgentConfiguration), func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			return h.repo.Agent(ctx, subject, ctx.Vars().Get("agentId"))
		}),
		get(routeauth.HTTP(identitypb.OperationAgentsAPIGetAgentLimits), func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			return h.repo.Limits(ctx, subject)
		}),
		command(h, routeauth.HTTP(identitypb.OperationAgentsAPIIssueAgentRuntime), http.StatusCreated, true, h.agentFields("name"),
			func(ctx kratoshttp.Context, cmd agentbiz.Command, input agentbiz.IssueInput) (agentbiz.IssuedRuntime, error) {
				return h.repo.IssueRuntime(ctx, cmd, input)
			}),
		command(h, routeauth.HTTP(identitypb.OperationAgentsAPIRotateAgentRuntime), http.StatusOK, true, h.runtimeRevisionBody,
			func(ctx kratoshttp.Context, cmd agentbiz.Command, input runtimeRevision) (agentbiz.IssuedRuntime, error) {
				return h.repo.RotateRuntime(ctx, cmd, ctx.Vars().Get("runtimeId"), input.ExpectedRevision)
			}),
		command(h, routeauth.HTTP(identitypb.OperationAgentsAPIRevokeAgentRuntime), http.StatusOK, false, h.runtimeRevisionBody,
			func(ctx kratoshttp.Context, cmd agentbiz.Command, input runtimeRevision) (agentbiz.Result, error) {
				return h.repo.RevokeRuntime(ctx, cmd, ctx.Vars().Get("runtimeId"), input.ExpectedRevision)
			}),
		command(h, routeauth.HTTP(identitypb.OperationAgentsAPIPublishAgentConfiguration), http.StatusOK, false, h.validateAgentConfig,
			func(ctx kratoshttp.Context, cmd agentbiz.Command, input agentbiz.ConfigInput) (agentbiz.Result, error) {
				return h.repo.Publish(ctx, cmd, ctx.Vars().Get("agentId"), input)
			}),
		command(h, routeauth.HTTP(identitypb.OperationAgentsAPIUpdateAgentLimits), http.StatusOK, false, h.agentFields("expectedRevision", "maxParallel", "maxSeconds"),
			func(ctx kratoshttp.Context, cmd agentbiz.Command, input agentbiz.LimitsInput) (agentbiz.Result, error) {
				return h.repo.SetLimits(ctx, cmd, input)
			}),
	}
	return append(routes, h.runtimeRoutes()...)
}

func command[T, R any](h *Handler, binding routeauth.Binding, status int, returnsSecret bool, validateBody func([]byte) error,
	run func(kratoshttp.Context, agentbiz.Command, T) (R, error),
) Route {
	entry := routeauth.HTTPEntry{Binding: binding, Credentials: authz.CredentialMemberSession}
	handler := func(ctx kratoshttp.Context, caller Caller) error {
		origins := ctx.Request().Header.Values("Origin")
		if len(origins) != 1 || origins[0] != caller.Origin {
			return h.hooks.WriteError(ctx, http.StatusForbidden, "invalid_origin", "send the current organization origin")
		}
		if returnsSecret && !h.hooks.SecureTransport(ctx.Request()) {
			return h.hooks.WriteError(ctx, http.StatusForbidden, "https_required", "runtime credentials require HTTPS")
		}
		key, ok := h.hooks.ReadIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		if key == "" {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply one Idempotency-Key")
		}
		var input T
		if !h.hooks.ReadJSON(ctx, h.hooks.RecordBodyLimit, validateBody, &input) {
			return nil
		}
		if h.repo == nil {
			return h.hooks.HandleError(ctx, caller.RequestID, errors.New("agent service unavailable"))
		}
		value, err := run(ctx, agentbiz.Command{Subject: caller.Subject, RequestID: caller.RequestID, IdempotencyKey: key}, input)
		if err != nil {
			return h.hooks.HandleError(ctx, caller.RequestID, err)
		}
		return ctx.JSON(status, value)
	}
	return Route{Entry: entry, Handler: handler}
}

var errInvalidAgentBody = errors.New("invalid agent request body")

// The standard JSON decoder also accepts case-insensitive aliases. Require
// exact keys and reject nulls or duplicate properties at each object boundary.
func (h *Handler) agentFields(names ...string) func([]byte) error {
	return func(raw []byte) error {
		if !validate.ValidFieldJSON(raw) || h.hooks.ValidateObjectProperties(raw, names...) != nil {
			return errInvalidAgentBody
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil || len(obj) != len(names) {
			return errInvalidAgentBody
		}
		return nil
	}
}

func (h *Handler) runtimeRevisionBody(raw []byte) error {
	var input runtimeRevision
	if h.agentFields("expectedRevision")(raw) != nil || json.Unmarshal(raw, &input) != nil || input.ExpectedRevision <= 0 {
		return errInvalidAgentBody
	}
	return nil
}

func (h *Handler) validateAgentConfig(raw []byte) error {
	if !validate.ValidFieldJSON(raw) || h.hooks.ValidateObjectProperties(raw, "expectedRevision", "enabled", "profile",
		"model", "instructions", "runtimeId", "skills", "mcp", "maxParallel", "maxSeconds") != nil {
		return errInvalidAgentBody
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || !h.hooks.NonnegativeRevision(obj["expectedRevision"]) || obj["enabled"] == nil {
		return errInvalidAgentBody
	}
	for _, name := range []string{"maxParallel", "maxSeconds"} {
		var n int
		if obj[name] != nil && (json.Unmarshal(obj[name], &n) != nil || n < 1) {
			return errInvalidAgentBody
		}
	}
	var skills []json.RawMessage
	if json.Unmarshal(obj["skills"], &skills) != nil || h.agentFields("tools")(obj["mcp"]) != nil {
		return errInvalidAgentBody
	}
	checkSkill := h.agentFields("id", "version", "sha256", "markdown")
	for _, skill := range skills {
		if err := checkSkill(skill); err != nil {
			return err
		}
	}
	return nil
}
