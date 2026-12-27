package workitem

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// MyWork handles GET /open/v1/my-work.
func (h *Handler) MyWork(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "请提供有效的查询参数")
	}
	for _, name := range []string{"limit", "cursor", "sort", "includeCompleted", "dueDateFrom", "dueDateTo"} {
		if len(values[name]) > 1 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "分页、排序、完成状态和起止日期参数各只能提供一次")
		}
	}
	input := workitembiz.MyWorkQuery{
		Limit:          50,
		Cursor:         values.Get("cursor"),
		HandlingStates: values["handlingStates"],
		ProjectIDs:     values["projectIds"],
		TypeIDs:        values["typeIds"],
		DueDateFrom:    values.Get("dueDateFrom"),
		DueDateTo:      values.Get("dueDateTo"),
	}
	if values.Has("dueDateFrom") && input.DueDateFrom == "" || values.Has("dueDateTo") && input.DueDateTo == "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "截止日期筛选条件不能为空")
	}
	if len(input.Cursor) > 512 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "待办分页标识无效")
	}
	switch values.Get("sort") {
	case "project":
	case "dueDate":
		input.ByDueDate = true
	default:
		if values.Has("sort") {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "排序方式须为 project 或 dueDate")
		}
	}
	switch values.Get("includeCompleted") {
	case "true":
		input.IncludeCompleted = true
	case "false":
	default:
		if values.Has("includeCompleted") {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "includeCompleted 须为 true 或 false")
		}
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_limit", "每页工作项数量须为 1 至 100")
		}
		input.Limit = limit
	}
	if h.projects == nil {
		return h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	page, err := h.projects.MyWork(ctx, actor, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	type myWorkItemSnapshot struct {
		workitembiz.MyWorkItem
		Record workitembiz.WorkItemSnapshot `json:"record"`
	}
	type myWorkPageSnapshot struct {
		Items      []myWorkItemSnapshot        `json:"items"`
		DueDates   []workitembiz.MyWorkDueDate `json:"dueDates,omitempty"`
		NextCursor string                      `json:"nextCursor,omitempty"`
		Summary    *workitembiz.MyWorkSummary  `json:"summary,omitempty"`
	}
	items := make([]myWorkItemSnapshot, len(page.Items))
	for i, item := range page.Items {
		items[i] = myWorkItemSnapshot{
			MyWorkItem: item,
			Record:     workitembiz.WorkItemSnapshot{Record: item.Record, Revision: item.Record.WorkItemRevision},
		}
	}
	return ctx.JSON(http.StatusOK, myWorkPageSnapshot{Items: items, DueDates: page.DueDates, NextCursor: page.NextCursor, Summary: page.Summary})
}

// Workspace handles GET /open/v1/projects/{projectId}/workspace.
func (h *Handler) Workspace(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.Workspace(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// Record handles GET /open/v1/projects/{projectId}/records/{recordId}.
func (h *Handler) Record(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	result, err := h.service.Record(ctx, actor, vars.Get("projectId"), vars.Get("recordId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	files := result.Attachments
	if files == nil {
		files = []workitembiz.RecordAttachment{}
	}
	return ctx.JSON(http.StatusOK, struct {
		workitembiz.WorkItemSnapshot
		Attachments []workitembiz.RecordAttachment `json:"attachments"`
	}{workitembiz.WorkItemSnapshot{Record: result, Revision: result.WorkItemRevision}, files})
}

// ProjectRecordSchema handles GET /open/v1/projects/{projectId}/record-schema.
func (h *Handler) ProjectRecordSchema(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.ProjectRecordSchema(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// CreateRecordForm handles GET /open/v1/projects/{projectId}/record-types/{typeId}/create-form.
func (h *Handler) CreateRecordForm(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, typeID := ctx.Vars().Get("projectId"), ctx.Vars().Get("typeId")
	if !h.hooks.ValidIdentifier(projectID) || !h.hooks.ValidIdentifier(typeID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or record type identifier")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.CreateRecordForm(ctx, actor, projectID, typeID)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// RecordDetailForm handles GET /open/v1/projects/{projectId}/records/{recordId}/detail-form.
func (h *Handler) RecordDetailForm(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, recordID := ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId")
	if !h.hooks.ValidIdentifier(projectID) || !h.hooks.ValidIdentifier(recordID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or record identifier")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.RecordDetailForm(ctx, actor, projectID, recordID)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// RecordRollups handles GET /open/v1/projects/{projectId}/records/{recordId}/rollups.
func (h *Handler) RecordRollups(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, recordID := ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId")
	if !h.hooks.ValidIdentifier(projectID) || !h.hooks.ValidIdentifier(recordID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or record identifier")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.RecordRollups(ctx, actor, projectID, recordID)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// ArchivedRecords handles GET /open/v1/projects/{projectId}/records/archived.
func (h *Handler) ArchivedRecords(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := h.hooks.ReadRecordPage(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	page, err := h.service.ArchivedRecords(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	type archivedItem struct {
		workitembiz.WorkItemSnapshot
		ArchivedByMemberID string `json:"archivedByMemberId,omitempty"`
	}
	items := make([]archivedItem, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, archivedItem{
			WorkItemSnapshot:   workitembiz.WorkItemSnapshot{Record: item.Record, Revision: item.WorkItemRevision},
			ArchivedByMemberID: item.ArchivedByMemberID,
		})
	}
	return ctx.JSON(http.StatusOK, struct {
		Items      []archivedItem `json:"items"`
		NextCursor string         `json:"nextCursor,omitempty"`
	}{Items: items, NextCursor: page.NextCursor})
}

// RecordHistory handles GET /open/v1/projects/{projectId}/records/{recordId}/history.
func (h *Handler) RecordHistory(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := h.hooks.ReadRecordPage(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	page, err := h.service.RecordHistory(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []workitembiz.RecordHistoryEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

// QueryRecordHistory handles POST /open/v1/projects/{projectId}/records:query-history.
func (h *Handler) QueryRecordHistory(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitemquery.RecordHistoryQueryInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.validateQueryRecordHistoryJSON(raw)
	})
	if !ok {
		return nil
	}
	if h.projects == nil {
		return h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	page, err := h.projects.QueryRecordHistory(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []workitemquery.RecordHistoryQueryEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func validateUniqueStringList(raw json.RawMessage, minLen, maxLen int, valid func(string) bool) error {
	var items []string
	if json.Unmarshal(raw, &items) != nil || len(items) < minLen || len(items) > maxLen {
		return errors.New("invalid list length")
	}
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if !valid(item) {
			return errors.New("invalid list element")
		}
		if _, dup := seen[item]; dup {
			return errors.New("duplicate list element")
		}
		seen[item] = struct{}{}
	}
	return nil
}

func (h *Handler) validateQueryRecordHistoryJSON(raw []byte) error {
	var fromTime, toTime *time.Time
	err := h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "recordIds":
			return validateUniqueStringList(value, 1, workitemquery.MaxRecordHistoryQueryRecords, workitembiz.ValidWorkItemID)
		case "memberIds":
			return validateUniqueStringList(value, 1, workitemquery.MaxRecordHistoryQueryMembers, h.hooks.ValidIdentifier)
		case "eventTypes":
			return validateUniqueStringList(value, 1, workitemquery.MaxRecordHistoryQueryEventTypes, func(s string) bool { return s != "" })
		case "from", "to":
			var text string
			if json.Unmarshal(value, &text) != nil {
				return errors.New(name + " must be an RFC 3339 timestamp string")
			}
			parsed, parseErr := time.Parse(time.RFC3339Nano, text)
			if parseErr != nil {
				return errors.New(name + " must be an RFC 3339 timestamp string")
			}
			if name == "from" {
				fromTime = &parsed
			} else {
				toTime = &parsed
			}
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 || limit > 100 {
				return errors.New("limit must be between 1 and 100")
			}
		case "cursor":
			var cursor string
			if json.Unmarshal(value, &cursor) != nil || len(cursor) > 512 {
				return errors.New("invalid cursor")
			}
		default:
			return errors.New("unknown record history query property")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if fromTime != nil && toTime != nil {
		if toTime.Before(*fromTime) || toTime.Sub(*fromTime) > workitemquery.MaxRecordHistoryQueryDays*24*time.Hour {
			return errors.New("from and to must be ordered and at most 366 days apart")
		}
	}
	return nil
}
