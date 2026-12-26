package workitem

import (
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// ListProjectSprints handles GET /open/v1/projects/{projectId}/sprints.
func (h *Handler) ListProjectSprints(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, entries := range values {
		switch key {
		case "typeId", "state", "limit", "cursor":
			if len(entries) > 1 {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply each query parameter at most once")
			}
		default:
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown sprint query parameter")
		}
	}
	query := workitemquery.ProjectSprintQuery{
		TypeID: values.Get("typeId"),
		State:  values.Get("state"),
		Cursor: values.Get("cursor"),
	}
	if query.TypeID != "" && !h.hooks.ValidIdentifier(query.TypeID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid work item type identifier")
	}
	switch query.State {
	case "", "planned", "active", "completed":
	default:
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_sprint_query", "state must be planned, active or completed")
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
		}
		query.Limit = limit
	}
	if len(query.Cursor) > 512 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_cursor", "invalid sprint cursor")
	}
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	if h.projects == nil {
		return h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	page, err := h.projects.ListProjectSprints(ctx, actor, projectID, query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []workitemquery.SprintSummary{}
	}
	return ctx.JSON(http.StatusOK, page)
}

// GetSprintReport handles GET /open/v1/projects/{projectId}/records/{recordId}/sprint-report.
func (h *Handler) GetSprintReport(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !h.hooks.ValidIdentifier(projectID) || !workitembiz.ValidWorkItemID(recordID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "项目或工作项标识无效")
	}
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "请提供有效的查询参数")
	}
	var query workitemquery.SprintReportQuery
	for key, entries := range values {
		if key != "includeDailyTrend" || len(entries) != 1 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "迭代报告仅支持提供一次 includeDailyTrend 参数")
		}
		switch entries[0] {
		case "true":
			query.IncludeDailyTrend = true
		case "false":
		default:
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "includeDailyTrend 须为 true 或 false")
		}
	}
	if h.projects == nil {
		return h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	report, err := h.projects.GetSprintReport(ctx, actor, projectID, recordID, query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if report.Items == nil {
		report.Items = []workitemquery.SprintReportItem{}
	}
	return ctx.JSON(http.StatusOK, report)
}

// MoveSprintItems handles POST /open/v1/projects/{projectId}/records/{recordId}:move-sprint-items.
func (h *Handler) MoveSprintItems(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !h.hooks.ValidIdentifier(projectID) || !workitembiz.ValidWorkItemID(recordID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or record identifier")
	}
	input, ok := readJSON[workitembiz.MoveSprintItemsInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "targetSprintId", "recordIds")
	})
	if !ok {
		return nil
	}
	if !input.Revision.Valid() {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current sprint revision")
	}
	if input.TargetSprintID != "" && !workitembiz.ValidWorkItemID(input.TargetSprintID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid target sprint identifier")
	}
	if input.RecordIDs != nil {
		ids := *input.RecordIDs
		if len(ids) == 0 || len(ids) > 200 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_sprint_items", "supply 1 to 200 work item identifiers")
		}
		seen := make(map[string]bool, len(ids))
		for _, id := range ids {
			if !workitembiz.ValidWorkItemID(id) || seen[id] {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_sprint_items", "supply unique valid work item identifiers")
			}
			seen[id] = true
		}
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.MoveSprintItems(ctx, actor, projectID, recordID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if result.Moved == nil {
		result.Moved = []string{}
	}
	if result.Skipped == nil {
		result.Skipped = []workitembiz.MoveSprintItemsSkipped{}
	}
	return ctx.JSON(http.StatusOK, result)
}
