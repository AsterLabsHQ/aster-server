package agent

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const (
	agentRunsPath = "/open/v1/projects/{projectId}/agent-runs"
	agentRunPath  = agentRunsPath + "/{runId}"
)

func (h *Handler) startRunRoute() Route {
	entry := routeauth.HTTPEntry{
		Method: http.MethodPost, Path: "/open/v1/projects/{projectId}/records/{recordId}/agent-runs",
		Credentials: authz.MemberCredentials,
	}
	handler := func(ctx kratoshttp.Context, caller Caller) error {
		key, ok := h.hooks.ReadIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		if key == "" {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply one Idempotency-Key")
		}
		var input agentbiz.StartRunInput
		if !h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, h.validateRunInput, &input) {
			return nil
		}
		if h.repo == nil {
			return h.hooks.HandleError(ctx, caller.RequestID, errors.New("agent service unavailable"))
		}
		cmd := agentbiz.Command{Subject: caller.Subject, RequestID: caller.RequestID, IdempotencyKey: key}
		run, err := h.repo.StartRun(ctx, cmd, ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId"), input)
		if err != nil {
			return h.hooks.HandleError(ctx, caller.RequestID, err)
		}
		return ctx.JSON(http.StatusAccepted, run)
	}
	return Route{Entry: entry, Handler: handler}
}

func (h *Handler) validateRunInput(raw []byte) error {
	if !validate.ValidFieldJSON(raw) || h.hooks.ValidateObjectProperties(raw, "agentId", "instruction", "mode") != nil {
		return errInvalidAgentBody
	}
	var fields map[string]string
	if json.Unmarshal(raw, &fields) != nil || !h.hooks.ValidIdentifier(fields["agentId"]) || fields["instruction"] == "" {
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

func (h *Handler) listRuns(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
	q, limit, err := runPageParams(ctx.Request().URL.RawQuery, "recordId", "agentId", "sourceCommentId", "triggeredBy", "status", "cursor")
	if err != nil {
		return nil, err
	}
	if !workitemmodel.ValidWorkItemID(q.Get("recordId")) || q.Has("cursor") && !platformid.IsValidUUIDv7(q.Get("cursor")) ||
		q.Has("sourceCommentId") && !workitemmodel.ValidRecordCommentID(q.Get("sourceCommentId")) ||
		q.Has("agentId") && !h.hooks.ValidIdentifier(q.Get("agentId")) || q.Has("triggeredBy") && !h.hooks.ValidIdentifier(q.Get("triggeredBy")) {
		return nil, errs.Invalid("invalid_query", "supply a recordId and valid run filters")
	}
	return h.repo.ListRuns(ctx, subject, ctx.Vars().Get("projectId"), agentbiz.RunFilter{
		RecordID: q.Get("recordId"), AgentID: q.Get("agentId"), SourceCommentID: q.Get("sourceCommentId"),
		TriggeredBy: q.Get("triggeredBy"), Status: q.Get("status"), Cursor: q.Get("cursor"), Limit: limit,
	})
}

func (h *Handler) runActivities(ctx kratoshttp.Context, subject authz.Subject) (any, error) {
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
	return h.repo.Activities(ctx, subject, ctx.Vars().Get("projectId"), ctx.Vars().Get("runId"), int64(after), limit)
}
