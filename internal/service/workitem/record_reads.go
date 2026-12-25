package workitem

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// MyWork handles GET /open/v1/my-work.
func (h *Handler) MyWork(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	values := ctx.Query()
	input := workitembiz.MyWorkQuery{Limit: 50, Cursor: values.Get("cursor")}
	for _, name := range []string{"limit", "cursor", "sort", "includeCompleted"} {
		if len(values[name]) > 1 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply each parameter once")
		}
	}
	if len(input.Cursor) > 512 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply a valid cursor")
	}
	switch values.Get("sort") {
	case "project":
	case "dueDate":
		input.ByDueDate = true
	default:
		if values.Has("sort") {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "sort must be project or dueDate")
		}
	}
	switch values.Get("includeCompleted") {
	case "true":
		input.IncludeCompleted = true
	case "false":
	default:
		if values.Has("includeCompleted") {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "includeCompleted must be true or false")
		}
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
		}
		input.Limit = limit
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	page, err := h.service.MyWork(ctx, actor, input)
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
	}
	items := make([]myWorkItemSnapshot, len(page.Items))
	for i, item := range page.Items {
		items[i] = myWorkItemSnapshot{
			MyWorkItem: item,
			Record:     workitembiz.WorkItemSnapshot{Record: item.Record, Revision: item.Record.WorkItemRevision},
		}
	}
	return ctx.JSON(http.StatusOK, myWorkPageSnapshot{Items: items, DueDates: page.DueDates, NextCursor: page.NextCursor})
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
	return ctx.JSON(http.StatusOK, workitembiz.WorkItemSnapshot{Record: result, Revision: result.WorkItemRevision})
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
	items := make([]workitembiz.WorkItemSnapshot, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, workitembiz.WorkItemSnapshot{Record: item, Revision: item.WorkItemRevision})
	}
	return ctx.JSON(http.StatusOK, struct {
		Items      []workitembiz.WorkItemSnapshot `json:"items"`
		NextCursor string                         `json:"nextCursor,omitempty"`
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
	input, ok := readJSON[workitembiz.RecordHistoryQueryInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.validateQueryRecordHistoryJSON(raw)
	})
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	page, err := h.service.QueryRecordHistory(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []workitembiz.RecordHistoryQueryEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) validateQueryRecordHistoryJSON(raw []byte) error {
	var fromTime, toTime *time.Time
	err := h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "recordIds":
			var ids []string
			if json.Unmarshal(value, &ids) != nil || len(ids) < 1 || len(ids) > workitemmodel.MaxRecordHistoryQueryRecords {
				return errors.New("recordIds must contain 1 to 50 valid work item IDs")
			}
			seen := make(map[string]struct{}, len(ids))
			for _, id := range ids {
				if !workitembiz.ValidWorkItemID(id) {
					return errors.New("invalid work item ID in recordIds")
				}
				if _, dup := seen[id]; dup {
					return errors.New("duplicate work item ID in recordIds")
				}
				seen[id] = struct{}{}
			}
		case "memberIds":
			var ids []string
			if json.Unmarshal(value, &ids) != nil || len(ids) < 1 || len(ids) > workitemmodel.MaxRecordHistoryQueryMembers {
				return errors.New("memberIds must contain 1 to 20 valid member IDs")
			}
			seen := make(map[string]struct{}, len(ids))
			for _, id := range ids {
				if !h.hooks.ValidIdentifier(id) {
					return errors.New("invalid member ID in memberIds")
				}
				if _, dup := seen[id]; dup {
					return errors.New("duplicate member ID in memberIds")
				}
				seen[id] = struct{}{}
			}
		case "eventTypes":
			var types []string
			if json.Unmarshal(value, &types) != nil || len(types) < 1 || len(types) > workitemmodel.MaxRecordHistoryQueryEventTypes {
				return errors.New("eventTypes must contain 1 to 50 event types")
			}
			seen := make(map[string]struct{}, len(types))
			for _, eventType := range types {
				if eventType == "" {
					return errors.New("invalid eventType")
				}
				if _, dup := seen[eventType]; dup {
					return errors.New("duplicate eventType")
				}
				seen[eventType] = struct{}{}
			}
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
		if toTime.Before(*fromTime) || toTime.Sub(*fromTime) > workitemmodel.MaxRecordHistoryQueryDays*24*time.Hour {
			return errors.New("from and to must be ordered and at most 366 days apart")
		}
	}
	return nil
}
