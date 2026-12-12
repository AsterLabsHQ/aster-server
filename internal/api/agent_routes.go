package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/agent"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/workitemkit"
)

const (
	agentRuntimesPath = "/open/v1/tenant/agent-runtimes"
	agentRuntimePath  = agentRuntimesPath + "/{runtimeId}"
	agentsPath        = "/open/v1/tenant/agents"
	agentPath         = agentsPath + "/{agentId}"
	agentLimitsPath   = "/open/v1/tenant/agent-limits"
	agentPolicyPath   = "/open/v1/projects/{projectId}/agents/{agentId}/policy"
)

type runtimeRevision struct {
	ExpectedRevision int64 `json:"expectedRevision"`
}

func (s service) agentRoutes() []authorizationHTTPBinding {
	type read func(kratoshttp.Context, authz.Subject) (any, error)
	get := func(path string, load read) authorizationHTTPBinding {
		entry := authz.HTTPEntry{Method: http.MethodGet, Path: path, Credentials: authz.MemberCredentials}
		return authorizationHTTPBinding{entry: entry, handler: s.authorizeAuthenticated(entry,
			func(ctx kratoshttp.Context, request authenticatedHTTPRequest, subject authz.Subject) error {
				if s.agents == nil {
					return s.storeError(ctx, request.requestID, errors.New("agent service unavailable"))
				}
				value, err := load(ctx, subject)
				if err != nil {
					return s.storeError(ctx, request.requestID, err)
				}
				return ctx.JSON(http.StatusOK, value)
			})}
	}
	return []authorizationHTTPBinding{
		s.startAgentRunRoute(),
		s.agentMCPRoute(),
		get(agentPolicyPath, func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			if ctx.Request().URL.RawQuery != "" || requestHasBody(ctx.Request()) {
				return nil, errs.Invalid("invalid_query", "policy lookup accepts only path parameters")
			}
			return s.agents.ProjectPolicy(ctx, subject, ctx.Vars().Get("projectId"), ctx.Vars().Get("agentId"))
		}),
		agentCommand(s, http.MethodPut, agentPolicyPath, http.StatusOK, false, validateAgentPolicy,
			func(ctx kratoshttp.Context, cmd agent.Command, input agentPolicyInput) (agent.ProjectPolicy, error) {
				if ctx.Request().URL.RawQuery != "" {
					return agent.ProjectPolicy{}, errs.Invalid("invalid_query", "query parameters are not accepted")
				}
				return s.agents.SetProjectPolicy(ctx, cmd, ctx.Vars().Get("projectId"), ctx.Vars().Get("agentId"), agent.ProjectPolicy{
					Revision: input.ExpectedRevision, WriteGroups: input.WriteGroups, Edges: input.Edges,
				})
			}),
		s.runAction(agentQuestionsPath, "ask", authz.CredentialAgentRun, "question"),
		s.runAction(agentQuestionsPath+"/{seq}:answer", "answer", authz.MemberCredentials, "expectedRevision", "answer"),
		s.runAction(agentRunPath+":cancel", "cancel", authz.MemberCredentials, "expectedRevision"),
		s.runAction(agentRunPath+":suspend", "suspend", authz.MemberCredentials, "expectedRevision"),
		s.runAction(agentRunPath+":resume", "resume", authz.MemberCredentials, "expectedRevision"),
		s.runAction(agentRunPath+"/attempts/{attempt}:confirm-stopped", "confirm-stopped", authz.CredentialMemberSession, "expectedRevision", "reason"),
		get(agentRunsPath, s.listAgentRuns),
		get(agentRunPath, func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			return s.agents.Run(ctx, subject, ctx.Vars().Get("projectId"), ctx.Vars().Get("runId"))
		}),
		get(agentRunPath+"/activities", s.agentRunActivities),
		get(agentRuntimesPath, func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			items, err := s.agents.ListRuntimes(ctx, subject)
			return map[string]any{"items": items}, err
		}),
		get(agentRuntimePath, func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			return s.agents.Runtime(ctx, subject, ctx.Vars().Get("runtimeId"))
		}),
		get(agentsPath, func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			items, err := s.agents.ListAgents(ctx, subject)
			return map[string]any{"items": items}, err
		}),
		get(agentPath, func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			return s.agents.Agent(ctx, subject, ctx.Vars().Get("agentId"))
		}),
		get(agentLimitsPath, func(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
			return s.agents.Limits(ctx, subject)
		}),
		agentCommand(s, http.MethodPost, agentRuntimesPath, http.StatusCreated, true, agentFields("name"),
			func(ctx kratoshttp.Context, cmd agent.Command, input agent.IssueInput) (agent.IssuedRuntime, error) {
				return s.agents.IssueRuntime(ctx, cmd, input)
			}),
		agentCommand(s, http.MethodPost, agentRuntimePath+":rotate", http.StatusOK, true, runtimeRevisionBody,
			func(ctx kratoshttp.Context, cmd agent.Command, input runtimeRevision) (agent.IssuedRuntime, error) {
				return s.agents.RotateRuntime(ctx, cmd, ctx.Vars().Get("runtimeId"), input.ExpectedRevision)
			}),
		agentCommand(s, http.MethodPost, agentRuntimePath+":revoke", http.StatusOK, false, runtimeRevisionBody,
			func(ctx kratoshttp.Context, cmd agent.Command, input runtimeRevision) (agent.Result, error) {
				return s.agents.RevokeRuntime(ctx, cmd, ctx.Vars().Get("runtimeId"), input.ExpectedRevision)
			}),
		agentCommand(s, http.MethodPut, agentPath, http.StatusOK, false, validateAgentConfig,
			func(ctx kratoshttp.Context, cmd agent.Command, input agent.ConfigInput) (agent.Result, error) {
				return s.agents.Publish(ctx, cmd, ctx.Vars().Get("agentId"), input)
			}),
		agentCommand(s, http.MethodPut, agentLimitsPath, http.StatusOK, false, agentFields("expectedRevision", "maxParallel", "maxSeconds"),
			func(ctx kratoshttp.Context, cmd agent.Command, input agent.LimitsInput) (agent.Result, error) {
				return s.agents.SetLimits(ctx, cmd, input)
			}),
	}
}

func agentCommand[T, R any](s service, method, path string, status int, returnsSecret bool, validateBody func([]byte) error,
	run func(kratoshttp.Context, agent.Command, T) (R, error),
) authorizationHTTPBinding {
	entry := authz.HTTPEntry{Method: method, Path: path, Credentials: authz.CredentialMemberSession}
	handler := s.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, request authenticatedHTTPRequest, subject authz.Subject) error {
		origins := ctx.Request().Header.Values("Origin")
		if len(origins) != 1 || origins[0] != request.origin {
			return writeError(ctx, http.StatusForbidden, "invalid_origin", "send the current organization origin")
		}
		if returnsSecret && !s.secureRuntimeTransport(ctx.Request()) {
			return writeError(ctx, http.StatusForbidden, "https_required", "runtime credentials require HTTPS")
		}
		key, ok := readIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		if key == "" {
			return writeError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply one Idempotency-Key")
		}
		var input T
		if !readJSONInto(ctx, maxRecordValueJSONBody, validateBody, &input) {
			return nil
		}
		if s.agents == nil {
			return s.storeError(ctx, request.requestID, errors.New("agent service unavailable"))
		}
		value, err := run(ctx, agent.Command{Subject: subject, RequestID: request.requestID, IdempotencyKey: key}, input)
		if err != nil {
			return s.storeError(ctx, request.requestID, err)
		}
		return ctx.JSON(status, value)
	})
	return authorizationHTTPBinding{entry: entry, handler: handler}
}

// Accept a TLS terminator only at the configured auth proxy boundary. Never
// infer transport security from the public Host or a client-supplied Origin.
func (s service) secureRuntimeTransport(request *http.Request) bool {
	if !s.secureCookies {
		return false
	}
	peer, err := netip.ParseAddrPort(request.RemoteAddr)
	if err == nil && slices.ContainsFunc(s.trustedAuthProxyCIDRs, func(prefix netip.Prefix) bool {
		return prefix.Contains(peer.Addr().Unmap())
	}) {
		return slices.Equal(request.Header.Values("X-Forwarded-Proto"), []string{"https"})
	}
	return request.TLS != nil
}

var errInvalidAgentBody = errors.New("invalid agent request body")

type agentPolicyInput struct {
	ExpectedRevision int64                  `json:"expectedRevision"`
	WriteGroups      map[string][]string    `json:"writeGroups"`
	Edges            []workitemkit.ToolEdge `json:"edges"`
}

func validateAgentPolicy(raw []byte) error {
	var in struct {
		ExpectedRevision int64
		WriteGroups      json.RawMessage
		Edges            []json.RawMessage
	}
	if agentFields("expectedRevision", "writeGroups", "edges")(raw) != nil ||
		json.Unmarshal(raw, &in) != nil || in.ExpectedRevision < 0 ||
		validateObjectProperties(in.WriteGroups, "comment", "fields", "transition") != nil {
		return errInvalidAgentBody
	}
	check := agentFields("typeId", "flowKey", "flowConfigRevision", "from", "to")
	for _, edge := range in.Edges {
		if check(edge) != nil {
			return errInvalidAgentBody
		}
	}
	return nil
}

// The standard JSON decoder also accepts case-insensitive aliases. Require
// exact keys and reject nulls or duplicate properties at each object boundary.
func agentFields(names ...string) func([]byte) error {
	return func(raw []byte) error {
		if !validate.ValidFieldJSON(raw) || validateObjectProperties(raw, names...) != nil {
			return errInvalidAgentBody
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil || len(obj) != len(names) {
			return errInvalidAgentBody
		}
		return nil
	}
}

func runtimeRevisionBody(raw []byte) error {
	var input runtimeRevision
	if agentFields("expectedRevision")(raw) != nil || json.Unmarshal(raw, &input) != nil || input.ExpectedRevision <= 0 {
		return errInvalidAgentBody
	}
	return nil
}

func validateAgentConfig(raw []byte) error {
	if !validate.ValidFieldJSON(raw) || validateObjectProperties(raw, "expectedRevision", "enabled", "profile",
		"model", "instructions", "runtimeId", "skills", "mcp", "maxParallel", "maxSeconds") != nil {
		return errInvalidAgentBody
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || !nonnegativeJSONRevision(obj["expectedRevision"]) || obj["enabled"] == nil {
		return errInvalidAgentBody
	}
	for _, name := range []string{"maxParallel", "maxSeconds"} {
		var n int
		if obj[name] != nil && (json.Unmarshal(obj[name], &n) != nil || n < 1) {
			return errInvalidAgentBody
		}
	}
	var skills []json.RawMessage
	if json.Unmarshal(obj["skills"], &skills) != nil || agentFields("tools")(obj["mcp"]) != nil {
		return errInvalidAgentBody
	}
	checkSkill := agentFields("id", "version", "sha256", "markdown")
	for _, skill := range skills {
		if err := checkSkill(skill); err != nil {
			return err
		}
	}
	return nil
}
