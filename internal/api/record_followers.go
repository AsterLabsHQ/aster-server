package api

import (
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) recordFollowers(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readFollowerPage(ctx, false)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.RecordFollowers(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), query.RecordPageQuery)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.RecordFollower{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) followedRecords(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readFollowerPage(ctx, true)
	if !ok {
		return nil
	}
	page, err := s.storage.FollowedRecords(ctx, actor, query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.FollowedRecord{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func readFollowerPage(ctx kratoshttp.Context, projectFilter bool) (store.FollowedRecordQuery, bool) {
	var query store.FollowedRecordQuery
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid follower query parameters")
		return query, false
	}
	for key, entries := range values {
		if len(entries) == 1 && (key == "limit" || key == "cursor" || (projectFilter && key == "projectId")) {
			continue
		}
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated follower query parameter")
		return query, false
	}
	page, ok := readRecordPageValues(ctx, values, 512)
	if !ok {
		return query, false
	}
	query.RecordPageQuery = page
	if values.Has("cursor") && query.Cursor == "" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous follower page")
		return query, false
	}
	query.ProjectID = values.Get("projectId")
	if values.Has("projectId") && !validIdentifier(query.ProjectID) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid project identifier")
		return query, false
	}
	return query, true
}

func (s service) setRecordFollower(following bool) func(kratoshttp.Context, store.Principal) error {
	return func(ctx kratoshttp.Context, actor store.Principal) error {
		request := ctx.Request()
		if request.URL.RawQuery != "" {
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "changing a follow relationship takes no query parameters")
		}
		if requestHasBody(request) {
			return writeError(ctx, http.StatusBadRequest, "unexpected_request_body", "changing a follow relationship takes no request body")
		}
		vars := ctx.Vars()
		memberID := vars.Get("memberId")
		if memberID == "me" {
			memberID = actor.MemberID
		}
		if err := s.storage.SetRecordFollower(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), memberID, following); err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		ctx.Response().WriteHeader(http.StatusNoContent)
		return nil
	}
}
