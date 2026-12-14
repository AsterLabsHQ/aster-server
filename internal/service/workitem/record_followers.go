package workitem

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) RecordFollowers(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	query, ok := h.readFollowerPage(ctx, false)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	page, err := h.service.RecordFollowers(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), query.RecordPageQuery)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []workitembiz.RecordFollower{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) FollowedRecords(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	query, ok := h.readFollowerPage(ctx, true)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	page, err := h.service.FollowedRecords(ctx, actor, query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []workitembiz.FollowedRecord{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) readFollowerPage(ctx kratoshttp.Context, projectFilter bool) (workitembiz.FollowedRecordQuery, bool) {
	var query workitembiz.FollowedRecordQuery
	values, err := routeauth.Query(ctx)
	if err != nil {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid follower query parameters")
		return query, false
	}
	for key, entries := range values {
		if len(entries) == 1 && (key == "limit" || key == "cursor" || (projectFilter && key == "projectId")) {
			continue
		}
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated follower query parameter")
		return query, false
	}
	page, ok := h.hooks.ReadRecordPageValues(ctx, values, 512)
	if !ok {
		return query, false
	}
	query.RecordPageQuery = page
	if values.Has("cursor") && query.Cursor == "" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous follower page")
		return query, false
	}
	query.ProjectID = values.Get("projectId")
	if values.Has("projectId") && !h.hooks.ValidIdentifier(query.ProjectID) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid project identifier")
		return query, false
	}
	return query, true
}

func (h *Handler) FollowRecord(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.setRecordFollower(ctx, actor, true)
}

func (h *Handler) UnfollowRecord(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.setRecordFollower(ctx, actor, false)
}

func (h *Handler) setRecordFollower(ctx kratoshttp.Context, actor workitembiz.Actor, following bool) error {
	request := ctx.Request()
	if request.URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "changing a follow relationship takes no query parameters")
	}
	if h.hooks.RequestHasBody(request) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "changing a follow relationship takes no request body")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	memberID := vars.Get("memberId")
	if memberID == "me" {
		memberID = actor.MemberID()
	}
	if err := h.service.SetRecordFollower(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), memberID, following); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
