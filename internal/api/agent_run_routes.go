package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/agent"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/validate"
)

const (
	agentRunsPath = "/open/v1/projects/{projectId}/agent-runs"
	agentRunPath  = agentRunsPath + "/{runId}"
)

func (s service) startAgentRunRoute() authorizationHTTPBinding {
	entry := authz.HTTPEntry{
		Method: http.MethodPost, Path: "/open/v1/projects/{projectId}/records/{recordId}/agent-runs",
		Credentials: authz.MemberCredentials,
	}
	handler := s.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, req authenticatedHTTPRequest, subject authz.Subject) error {
		key, ok := readIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		if key == "" {
			return writeError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply one Idempotency-Key")
		}
		var input agent.StartRunInput
		if !readJSONInto(ctx, maxJSONBody, validateRunInput, &input) {
			return nil
		}
		if s.agents == nil {
			return s.storeError(ctx, req.requestID, errors.New("agent service unavailable"))
		}
		cmd := agent.Command{Subject: subject, RequestID: req.requestID, IdempotencyKey: key}
		run, err := s.agents.StartRun(ctx, cmd, ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId"), input)
		if err != nil {
			return s.storeError(ctx, req.requestID, err)
		}
		return ctx.JSON(http.StatusAccepted, run)
	})
	return authorizationHTTPBinding{entry: entry, handler: handler}
}

func validateRunInput(raw []byte) error {
	if !validate.ValidFieldJSON(raw) || validateObjectProperties(raw, "agentId", "instruction", "mode") != nil {
		return errInvalidAgentBody
	}
	var fields map[string]string
	if json.Unmarshal(raw, &fields) != nil || !validIdentifier(fields["agentId"]) || fields["instruction"] == "" {
		return errInvalidAgentBody
	}
	if mode, ok := fields["mode"]; ok && mode != "consult" && mode != "execute" {
		return errInvalidAgentBody
	}
	return nil
}

func runPageParams(raw string, allowed ...string) (url.Values, int, error) {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return nil, 0, errs.Invalid("invalid_query", "supply valid query parameters")
	}
	for name, values := range query {
		if len(values) != 1 || values[0] == "" || name != "limit" && !slices.Contains(allowed, name) {
			return nil, 0, errs.Invalid("invalid_query", "use each supported parameter at most once with a nonempty value")
		}
	}
	limit := 50
	if query.Has("limit") {
		limit, err = strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 || limit > 200 {
			return nil, 0, errs.Invalid("invalid_limit", "limit must be between 1 and 200")
		}
	}
	return query, limit, nil
}

func (s service) listAgentRuns(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
	q, limit, err := runPageParams(ctx.Request().URL.RawQuery, "recordId", "agentId", "sourceCommentId", "triggeredBy", "status", "cursor")
	if err != nil {
		return nil, err
	}
	if !workitemcontract.ValidWorkItemID(q.Get("recordId")) || q.Has("cursor") && !platformid.IsValidUUIDv7(q.Get("cursor")) ||
		q.Has("sourceCommentId") && !workitemcontract.ValidRecordCommentID(q.Get("sourceCommentId")) ||
		q.Has("agentId") && !validIdentifier(q.Get("agentId")) || q.Has("triggeredBy") && !validIdentifier(q.Get("triggeredBy")) {
		return nil, errs.Invalid("invalid_query", "supply a recordId and valid run filters")
	}
	return s.agents.ListRuns(ctx, subject, ctx.Vars().Get("projectId"), agent.RunFilter{
		RecordID: q.Get("recordId"), AgentID: q.Get("agentId"), SourceCommentID: q.Get("sourceCommentId"),
		TriggeredBy: q.Get("triggeredBy"), Status: q.Get("status"), Cursor: q.Get("cursor"), Limit: limit,
	})
}

func (s service) agentRunActivities(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
	q, limit, err := runPageParams(ctx.Request().URL.RawQuery, "after")
	if err != nil {
		return nil, err
	}
	var after uint64
	if q.Has("after") {
		after, err = strconv.ParseUint(q.Get("after"), 10, 63)
		if err != nil {
			return nil, errs.Invalid("invalid_query", "after must be a nonnegative sequence number")
		}
	}
	return s.agents.Activities(ctx, subject, ctx.Vars().Get("projectId"), ctx.Vars().Get("runId"), int64(after), limit)
}
