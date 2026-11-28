package api

import (
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) spacePermissionGroupUsage(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readSpacePermissionGroupUsageQuery(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.SpacePermissionGroupUsage(ctx, actor, vars.Get("spaceId"), vars.Get("groupId"), query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.PermissionGroupUsageSource{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) spacePermissionGroupHistoricalUsage(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readSpacePermissionGroupHistoricalUsageQuery(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.SpacePermissionGroupHistoricalUsage(ctx, actor, vars.Get("spaceId"), vars.Get("groupId"), query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.PermissionGroupHistoricalReference{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func readSpacePermissionGroupHistoricalUsageQuery(ctx kratoshttp.Context) (store.PermissionGroupHistoricalUsageQuery, bool) {
	var query store.PermissionGroupHistoricalUsageQuery
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid historical permission group usage parameters")
		return query, false
	}
	for name, entries := range values {
		if len(entries) == 1 && (name == "projectId" || name == "limit" || name == "cursor" || name == "includeAudit") {
			continue
		}
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated historical permission group usage query parameter")
		return query, false
	}
	query.ProjectID = values.Get("projectId")
	if !validIdentifier(query.ProjectID) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_project", "supply a valid projectId")
		return query, false
	}
	query.Limit = 20
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
			return query, false
		}
		query.Limit = limit
	}
	query.Cursor = values.Get("cursor")
	if values.Has("cursor") && (query.Cursor == "" || len(query.Cursor) > 2048) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous historical permission group usage page")
		return query, false
	}
	includeAudit := values.Get("includeAudit")
	if values.Has("includeAudit") && includeAudit != "true" && includeAudit != "false" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "includeAudit must be true or false")
		return query, false
	}
	query.IncludeAudit = includeAudit == "true"
	return query, true
}

func readSpacePermissionGroupUsageQuery(ctx kratoshttp.Context) (store.PermissionGroupUsageQuery, bool) {
	var query store.PermissionGroupUsageQuery
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid permission group usage parameters")
		return query, false
	}
	for name, entries := range values {
		if len(entries) == 1 && (name == "sourceKind" || name == "limit" || name == "cursor") {
			continue
		}
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated permission group usage query parameter")
		return query, false
	}
	query.SourceKind = values.Get("sourceKind")
	if values.Has("sourceKind") && query.SourceKind != "space" && query.SourceKind != "project" && query.SourceKind != "template" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_permission_group_usage_filter", "sourceKind must be space, project or template")
		return query, false
	}
	query.Limit = 20
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 50 {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 50")
			return query, false
		}
		query.Limit = limit
	}
	query.Cursor = values.Get("cursor")
	if values.Has("cursor") && (query.Cursor == "" || len(query.Cursor) > 512) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous permission group usage page")
		return query, false
	}
	return query, true
}
