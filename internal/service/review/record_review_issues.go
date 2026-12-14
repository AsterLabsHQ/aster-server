package review

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) raiseRecordReviewIssue(ctx kratoshttp.Context, actor reviewbiz.Actor) error {
	input, ok := readJSON[reviewbiz.RaiseRecordReviewIssueInput](h, ctx, maxRecordValueJSONBody, h.validateRaiseRecordReviewIssueJSON)
	if !ok {
		return nil
	}
	if !input.Revision.Valid() || input.Attempt < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_review_issue", "supply a review operation revision and a positive node attempt")
	}
	title := strings.TrimSpace(input.Title)
	if n := utf8.RuneCountInString(title); n < 1 || n > 200 || strings.ContainsRune(title, 0) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_title", "supply a title of 1 to 200 characters without NUL characters")
	}
	vars := ctx.Vars()
	result, err := h.service.RaiseRecordReviewIssue(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (h *Handler) validateRaiseRecordReviewIssueJSON(raw []byte) error {
	if err := h.hooks.ValidateObjectProperties(raw, "revision", "attempt", "title", "values", "assigneeIds", "elementRecordId"); err != nil {
		return err
	}
	return h.hooks.ValidateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
		switch key {
		case "values":
			if err := h.hooks.ValidateFieldAssignments(value); err != nil {
				return err
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(value, &fields); err != nil || len(fields) > 80 {
				return errors.New("supply at most 80 review issue field values")
			}
		case "assigneeIds":
			var ids []string
			if err := json.Unmarshal(value, &ids); err != nil || !h.hooks.ValidUniqueIdentifiers(ids, 50) {
				return errors.New("invalid or repeated review issue assignee IDs")
			}
		case "elementRecordId":
			var id string
			if err := json.Unmarshal(value, &id); err != nil || !h.hooks.ValidWorkItemID(id) {
				return errors.New("invalid review element work item ID")
			}
		}
		return nil
	})
}

func (h *Handler) listRecordReviewIssues(ctx kratoshttp.Context, actor reviewbiz.Actor) error {
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid review issue query parameters")
	}
	for key, entries := range values {
		if len(entries) != 1 || (key != "attempt" && key != "limit" && key != "cursor") {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated review issue query parameter")
		}
	}
	attempt, err := strconv.Atoi(values.Get("attempt"))
	if err != nil || attempt < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_review_issue_attempt", "supply a positive node attempt")
	}
	paging, ok := h.readRecordPageValues(ctx, values, 512)
	if !ok {
		return nil
	}
	if values.Has("cursor") && paging.Cursor == "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous review issue page")
	}
	vars := ctx.Vars()
	page, err := h.service.RecordReviewIssues(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), attempt, paging)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []reviewbiz.RecordReviewIssue{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) readRecordPageValues(ctx kratoshttp.Context, values url.Values, cursorLimit int) (reviewbiz.RecordReviewIssueQuery, bool) {
	input := reviewbiz.RecordReviewIssueQuery{Limit: 50, Cursor: values.Get("cursor")}
	if len(values["limit"]) > 1 || len(values["cursor"]) > 1 || len(input.Cursor) > cursorLimit {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply a single limit and cursor")
		return input, false
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
			return input, false
		}
		input.Limit = limit
	}
	return input, true
}
