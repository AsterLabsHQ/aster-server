package definition

import (
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) SpacePermissionGroupUsage(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	query, ok := h.readSpacePermissionGroupUsageQuery(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := h.service.SpacePermissionGroupUsage(ctx, actor, vars.Get("spaceId"), vars.Get("groupId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []definitionbiz.PermissionGroupUsageSource{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) SpacePermissionGroupHistoricalUsage(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	query, ok := h.readSpacePermissionGroupHistoricalUsageQuery(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := h.service.SpacePermissionGroupHistoricalUsage(ctx, actor, vars.Get("spaceId"), vars.Get("groupId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []definitionbiz.PermissionGroupHistoricalReference{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) readSpacePermissionGroupHistoricalUsageQuery(ctx kratoshttp.Context) (definitionbiz.PermissionGroupHistoricalUsageQuery, bool) {
	var query definitionbiz.PermissionGroupHistoricalUsageQuery
	values, err := routeauth.Query(ctx)
	if err != nil {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid historical permission group usage parameters")
		return query, false
	}
	for name, entries := range values {
		if len(entries) == 1 && (name == "projectId" || name == "limit" || name == "cursor" || name == "includeAudit") {
			continue
		}
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated historical permission group usage query parameter")
		return query, false
	}
	query.ProjectID = values.Get("projectId")
	if !h.hooks.ValidIdentifier(query.ProjectID) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_project", "supply a valid projectId")
		return query, false
	}
	query.Limit = 20
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
			return query, false
		}
		query.Limit = limit
	}
	query.Cursor = values.Get("cursor")
	if values.Has("cursor") && (query.Cursor == "" || len(query.Cursor) > 2048) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous historical permission group usage page")
		return query, false
	}
	includeAudit := values.Get("includeAudit")
	if values.Has("includeAudit") && includeAudit != "true" && includeAudit != "false" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "includeAudit must be true or false")
		return query, false
	}
	query.IncludeAudit = includeAudit == "true"
	return query, true
}

func (h *Handler) readSpacePermissionGroupUsageQuery(ctx kratoshttp.Context) (definitionbiz.PermissionGroupUsageQuery, bool) {
	var query definitionbiz.PermissionGroupUsageQuery
	values, err := routeauth.Query(ctx)
	if err != nil {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid permission group usage parameters")
		return query, false
	}
	for name, entries := range values {
		if len(entries) == 1 && (name == "sourceKind" || name == "limit" || name == "cursor") {
			continue
		}
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated permission group usage query parameter")
		return query, false
	}
	query.SourceKind = values.Get("sourceKind")
	if values.Has("sourceKind") && query.SourceKind != "project" && query.SourceKind != "template" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_permission_group_usage_filter", "sourceKind must be space, project or template")
		return query, false
	}
	query.Limit = 20
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 50 {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 50")
			return query, false
		}
		query.Limit = limit
	}
	query.Cursor = values.Get("cursor")
	if values.Has("cursor") && (query.Cursor == "" || len(query.Cursor) > 512) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous permission group usage page")
		return query, false
	}
	return query, true
}
