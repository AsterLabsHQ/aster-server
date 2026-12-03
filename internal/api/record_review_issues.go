package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) raiseRecordReviewIssue(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.RaiseRecordReviewIssueInput](ctx, maxRecordValueJSONBody, validateRaiseRecordReviewIssueJSON)
	if !ok {
		return nil
	}
	if !input.Revision.Valid() || input.Attempt < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_review_issue", "supply a review operation revision and a positive node attempt")
	}
	title := strings.TrimSpace(input.Title)
	if n := utf8.RuneCountInString(title); n < 1 || n > 200 || strings.ContainsRune(title, 0) {
		return writeError(ctx, http.StatusBadRequest, "invalid_title", "supply a title of 1 to 200 characters without NUL characters")
	}
	vars := ctx.Vars()
	result, err := s.storage.RaiseRecordReviewIssue(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func validateRaiseRecordReviewIssueJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "attempt", "title", "values", "assigneeIds", "elementRecordId"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
		switch key {
		case "values":
			if err := validateFieldAssignmentsJSON(value); err != nil {
				return err
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(value, &fields); err != nil || len(fields) > 80 {
				return errors.New("supply at most 80 review issue field values")
			}
		case "assigneeIds":
			var ids []string
			if err := json.Unmarshal(value, &ids); err != nil || !validUniqueIdentifiers(ids, 50) {
				return errors.New("invalid or repeated review issue assignee IDs")
			}
		case "elementRecordId":
			var id string
			if err := json.Unmarshal(value, &id); err != nil || !store.ValidWorkItemID(id) {
				return errors.New("invalid review element work item ID")
			}
		}
		return nil
	})
}

func (s service) listRecordReviewIssues(ctx kratoshttp.Context, actor store.Principal) error {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid review issue query parameters")
	}
	for key, entries := range values {
		if len(entries) != 1 || (key != "attempt" && key != "limit" && key != "cursor") {
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated review issue query parameter")
		}
	}
	attempt, err := strconv.Atoi(values.Get("attempt"))
	if err != nil || attempt < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_review_issue_attempt", "supply a positive node attempt")
	}
	paging, ok := readRecordPageValues(ctx, values, 512)
	if !ok {
		return nil
	}
	if values.Has("cursor") && paging.Cursor == "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous review issue page")
	}
	vars := ctx.Vars()
	page, err := s.storage.RecordReviewIssues(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), attempt, paging)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.RecordReviewIssue{}
	}
	return ctx.JSON(http.StatusOK, page)
}
