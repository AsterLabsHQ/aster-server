package definition

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) SpaceAccessPolicy(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	policy, err := h.service.SpaceAccessPolicy(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, policy)
}

func (h *Handler) ReplaceSpaceAccessPolicy(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.ReplaceSpaceAccessPolicyInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.validateAccessProperties(raw, []string{"expectedRevision", "approverMemberIds"})
	})
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 0 || len(input.ApproverMemberIDs) > 50 || !h.hooks.ValidIdentifiers(input.ApproverMemberIDs) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_space_access_policy", "supply a nonnegative revision and up to 50 distinct approver member IDs")
	}
	seen := make(map[string]struct{}, len(input.ApproverMemberIDs))
	for _, id := range input.ApproverMemberIDs {
		if _, exists := seen[id]; exists {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_space_access_policy", "supply distinct approver member IDs")
		}
		seen[id] = struct{}{}
	}
	policy, err := h.service.ReplaceSpaceAccessPolicy(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, policy)
}

func (h *Handler) SpaceAccessRequests(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	query, ok := h.readSpaceAccessRequestQuery(ctx)
	if !ok {
		return nil
	}
	page, err := h.service.SpaceAccessRequests(ctx, actor, ctx.Vars().Get("spaceId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []definitionbiz.SpaceAccessRequest{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) SpaceAccessAvailability(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	availability, err := h.service.SpaceAccessAvailability(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, availability)
}

func (h *Handler) SpaceAccessRequestDetail(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "access request detail takes no query parameters")
	}
	vars := ctx.Vars()
	request, err := h.service.SpaceAccessRequestDetail(ctx, actor, vars.Get("spaceId"), vars.Get("requestId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, request)
}

func (h *Handler) readAccessRequestPage(ctx kratoshttp.Context) (url.Values, definitionbiz.RecordPageQuery, bool) {
	values, err := routeauth.Query(ctx)
	if err != nil {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "请提供有效的访问申请查询参数")
		return nil, definitionbiz.RecordPageQuery{}, false
	}
	for key, entries := range values {
		if len(entries) == 1 && slices.Contains([]string{"view", "status", "limit", "cursor"}, key) {
			continue
		}
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "访问申请查询参数未知或重复")
		return nil, definitionbiz.RecordPageQuery{}, false
	}
	paging, ok := h.hooks.ReadRecordPageValues(ctx, values, 512)
	if !ok {
		return nil, definitionbiz.RecordPageQuery{}, false
	}
	if values.Has("cursor") && paging.Cursor == "" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_cursor", "请使用上一页返回的访问申请分页标识")
		return nil, definitionbiz.RecordPageQuery{}, false
	}
	return values, paging, true
}

func (h *Handler) readSpaceAccessRequestQuery(ctx kratoshttp.Context) (definitionbiz.SpaceAccessRequestQuery, bool) {
	var query definitionbiz.SpaceAccessRequestQuery
	values, paging, ok := h.readAccessRequestPage(ctx)
	if !ok {
		return query, false
	}
	view, status := values.Get("view"), values.Get("status")
	if !values.Has("view") {
		view = "mine"
	}
	if view != "mine" && view != "review" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_space_access_request_filter", "view must be mine or review")
		return query, false
	}
	if values.Has("status") {
		switch status {
		case "pending", "approved", "rejected", "superseded":
		default:
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_space_access_request_filter", "supply a valid access request status")
			return query, false
		}
	} else if view == "review" {
		status = "pending"
	}
	return definitionbiz.SpaceAccessRequestQuery{View: view, Status: status, Limit: paging.Limit, Cursor: paging.Cursor}, true
}

func (h *Handler) SubmitSpaceAccessRequest(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if key == "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply an Idempotency-Key header")
	}
	input, ok := readJSONWithValidator[struct {
		Reason            string  `json:"reason"`
		ReplacesRequestID *string `json:"replacesRequestId"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.validateAccessProperties(raw, []string{"reason"}, "replacesRequestId")
	})
	if !ok {
		return nil
	}
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || strings.ContainsRune(reason, 0) || utf8.RuneCountInString(reason) > 500 ||
		(input.ReplacesRequestID != nil && !h.hooks.ValidIdentifier(*input.ReplacesRequestID)) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_space_access_request", "supply a reason of 1 to 500 characters and a valid optional replacement request ID")
	}
	request := definitionbiz.SubmitSpaceAccessRequestInput{Reason: reason}
	if input.ReplacesRequestID != nil {
		request.ReplacesRequestID = *input.ReplacesRequestID
	}
	result, err := h.service.SubmitSpaceAccessRequest(ctx, actor, ctx.Vars().Get("spaceId"), key, request)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (h *Handler) DecideSpaceAccessRequest(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.DecideSpaceAccessRequestInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.validateAccessProperties(raw, []string{"decision"})
	})
	if !ok {
		return nil
	}
	if input.Decision != "approve" && input.Decision != "reject" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_space_access_request_decision", "decision must be approve or reject")
	}
	vars := ctx.Vars()
	result, err := h.service.DecideSpaceAccessRequest(ctx, actor, vars.Get("spaceId"), vars.Get("requestId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateAccessProperties(raw []byte, required []string, optional ...string) error {
	present := 0
	err := h.hooks.ValidateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
		if slices.Contains(required, name) {
			present++
			return nil
		}
		if slices.Contains(optional, name) {
			return nil
		}
		return errors.New("unknown access configuration property")
	})
	if err == nil && present != len(required) {
		return errors.New("missing required access configuration property")
	}
	return err
}
