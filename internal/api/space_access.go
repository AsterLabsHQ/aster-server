package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) spaceAccessPolicy(ctx kratoshttp.Context, actor store.Principal) error {
	policy, err := s.storage.SpaceAccessPolicy(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, policy)
}

func (s service) replaceSpaceAccessPolicy(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ReplaceSpaceAccessPolicyInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateSpaceAccessProperties(raw, []string{"expectedRevision", "approverMemberIds"})
	})
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 0 || len(input.ApproverMemberIDs) > 50 || !validIdentifiers(input.ApproverMemberIDs) {
		return writeError(ctx, http.StatusBadRequest, "invalid_space_access_policy", "supply a nonnegative revision and up to 50 distinct approver member IDs")
	}
	seen := make(map[string]struct{}, len(input.ApproverMemberIDs))
	for _, id := range input.ApproverMemberIDs {
		if _, exists := seen[id]; exists {
			return writeError(ctx, http.StatusBadRequest, "invalid_space_access_policy", "supply distinct approver member IDs")
		}
		seen[id] = struct{}{}
	}
	policy, err := s.storage.ReplaceSpaceAccessPolicy(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, policy)
}

func (s service) spaceAccessRequests(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readSpaceAccessRequestQuery(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.SpaceAccessRequests(ctx, actor, ctx.Vars().Get("spaceId"), query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.SpaceAccessRequest{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) spaceAccessRequestDetail(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "access request detail takes no query parameters")
	}
	vars := ctx.Vars()
	request, err := s.storage.SpaceAccessRequestDetail(ctx, actor, vars.Get("spaceId"), vars.Get("requestId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, request)
}

func readSpaceAccessRequestQuery(ctx kratoshttp.Context) (store.SpaceAccessRequestQuery, bool) {
	var query store.SpaceAccessRequestQuery
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid access request parameters")
		return query, false
	}
	for key, entries := range values {
		if len(entries) == 1 && slices.Contains([]string{"view", "status", "limit", "cursor"}, key) {
			continue
		}
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated access request query parameter")
		return query, false
	}
	paging, ok := readRecordPageValues(ctx, values, 512)
	if !ok {
		return query, false
	}
	if values.Has("cursor") && paging.Cursor == "" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous access request page")
		return query, false
	}
	view, status := values.Get("view"), values.Get("status")
	if !values.Has("view") {
		view = "mine"
	}
	if view != "mine" && view != "review" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_space_access_request_filter", "view must be mine or review")
		return query, false
	}
	if values.Has("status") {
		switch status {
		case "pending", "approved", "rejected", "superseded":
		default:
			_ = writeError(ctx, http.StatusBadRequest, "invalid_space_access_request_filter", "supply a valid access request status")
			return query, false
		}
	} else if view == "review" {
		status = "pending"
	}
	return store.SpaceAccessRequestQuery{View: view, Status: status, Limit: paging.Limit, Cursor: paging.Cursor}, true
}

func (s service) submitSpaceAccessRequest(ctx kratoshttp.Context, actor store.Principal) error {
	key, ok := readIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if key == "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply an Idempotency-Key header")
	}
	input, ok := readJSONWithValidator[struct {
		Reason            string  `json:"reason"`
		ReplacesRequestID *string `json:"replacesRequestId"`
	}](ctx, maxJSONBody, func(raw []byte) error {
		return validateSpaceAccessProperties(raw, []string{"reason"}, "replacesRequestId")
	})
	if !ok {
		return nil
	}
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || strings.ContainsRune(reason, 0) || utf8.RuneCountInString(reason) > 500 ||
		(input.ReplacesRequestID != nil && !validIdentifier(*input.ReplacesRequestID)) {
		return writeError(ctx, http.StatusBadRequest, "invalid_space_access_request", "supply a reason of 1 to 500 characters and a valid optional replacement request ID")
	}
	request := store.SubmitSpaceAccessRequestInput{Reason: reason}
	if input.ReplacesRequestID != nil {
		request.ReplacesRequestID = *input.ReplacesRequestID
	}
	result, err := s.storage.SubmitSpaceAccessRequest(ctx, actor, ctx.Vars().Get("spaceId"), key, request)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (s service) decideSpaceAccessRequest(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.DecideSpaceAccessRequestInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateSpaceAccessProperties(raw, []string{"decision"})
	})
	if !ok {
		return nil
	}
	if input.Decision != "approve" && input.Decision != "reject" {
		return writeError(ctx, http.StatusBadRequest, "invalid_space_access_request_decision", "decision must be approve or reject")
	}
	vars := ctx.Vars()
	result, err := s.storage.DecideSpaceAccessRequest(ctx, actor, vars.Get("spaceId"), vars.Get("requestId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateSpaceAccessProperties(raw []byte, required []string, optional ...string) error {
	present := 0
	err := validateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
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
