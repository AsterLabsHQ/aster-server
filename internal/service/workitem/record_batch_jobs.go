package workitem

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// CreateRecordBatch handles POST /open/v1/projects/{projectId}/record-batches.
func (h *Handler) CreateRecordBatch(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, ok, err := h.recordBatchProject(ctx, actor)
	if !ok {
		return err
	}
	input, ok := readJSON[workitembiz.RecordBatchInput](h, ctx, h.hooks.RecordRowsJSONBodyLimit, h.validateRecordBatchJSON)
	if !ok {
		return nil
	}
	result, err := h.batches.CreateRecordBatch(ctx, actor, projectID, input)
	return respondRecordBatch(h, ctx, actor, http.StatusAccepted, result, err)
}

// PreviewMemberHandover handles POST /open/v1/projects/{projectId}/member-handovers:preview.
func (h *Handler) PreviewMemberHandover(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.memberHandover(ctx, actor, false)
}

// CreateMemberHandover handles POST /open/v1/projects/{projectId}/member-handovers.
func (h *Handler) CreateMemberHandover(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.memberHandover(ctx, actor, true)
}

func (h *Handler) memberHandover(ctx kratoshttp.Context, actor workitembiz.Actor, create bool) error {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "项目标识无效")
	}
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "成员交接不接受查询参数")
	}
	if create && h.batches == nil || !create && h.projects == nil {
		return h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	fields := []string{"memberId", "successorId", "kinds", "typeIds"}
	if create {
		fields = append(fields, "previewHash")
	}
	input, ok := readJSON[workitembiz.MemberHandoverInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, fields...)
	})
	if !ok {
		return nil
	}
	if create {
		batch, err := h.batches.CreateMemberHandover(ctx, actor, projectID, input)
		return respondRecordBatch(h, ctx, actor, http.StatusAccepted, batch, err)
	}
	preview, err := h.projects.PreviewMemberHandover(ctx, actor, projectID, input)
	return respondRecordBatch(h, ctx, actor, http.StatusOK, preview, err)
}

// RecordBatches handles GET /open/v1/projects/{projectId}/record-batches.
func (h *Handler) RecordBatches(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, ok, err := h.recordBatchProject(ctx, actor)
	if !ok {
		return err
	}
	result, err := h.batches.RecordBatches(ctx, actor, projectID)
	return respondRecordBatch(h, ctx, actor, http.StatusOK, result, err)
}

// RecordBatch handles GET /open/v1/projects/{projectId}/record-batches/{batchId}.
func (h *Handler) RecordBatch(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, ok, err := h.recordBatchProject(ctx, actor)
	if !ok {
		return err
	}
	result, err := h.batches.RecordBatch(ctx, actor, projectID, ctx.Vars().Get("batchId"))
	return respondRecordBatch(h, ctx, actor, http.StatusOK, result, err)
}

// RecordBatchRejections handles GET /open/v1/projects/{projectId}/record-batches/{batchId}/rejections.
func (h *Handler) RecordBatchRejections(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, ok, err := h.recordBatchProject(ctx, actor)
	if !ok {
		return err
	}
	result, err := h.batches.RecordBatchRejections(ctx, actor, projectID, ctx.Vars().Get("batchId"))
	return respondRecordBatch(h, ctx, actor, http.StatusOK, result, err)
}

// CancelRecordBatch handles POST /open/v1/projects/{projectId}/record-batches/{batchId}:cancel.
func (h *Handler) CancelRecordBatch(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, ok, err := h.recordBatchProject(ctx, actor)
	if !ok {
		return err
	}
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_body", "cancel does not accept a request body")
	}
	result, err := h.batches.CancelRecordBatch(ctx, actor, projectID, ctx.Vars().Get("batchId"))
	return respondRecordBatch(h, ctx, actor, http.StatusOK, result, err)
}

func (h *Handler) recordBatchProject(ctx kratoshttp.Context, actor workitembiz.Actor) (string, bool, error) {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return "", false, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	if ctx.Request().URL.RawQuery != "" {
		return "", false, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "record batches do not accept query parameters")
	}
	if h.batches == nil {
		return "", false, h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	return projectID, true, nil
}

func respondRecordBatch[T any](h *Handler, ctx kratoshttp.Context, actor workitembiz.Actor, status int, result T, err error) error {
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(status, result)
}

func (h *Handler) validateRecordBatchJSON(raw []byte) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "action", "expectedConfigRevision", "sprintId", "status":
			return nil
		case "values":
			return h.validateBatchFields(value)
		case "assigneeIds":
			return h.hooks.ValidateObjectProperties(value, "set", "add", "remove")
		case "transitionValues":
			return h.hooks.ValidateFieldAssignmentsJSON(value)
		case "schedule":
			return h.hooks.ValidateObjectProperties(value, "startDate", "dueDate", "estimateMinutes")
		case "items":
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil {
				return err
			}
			for _, item := range items {
				if err := h.hooks.ValidateObjectProperties(item, "id", "revision"); err != nil {
					return err
				}
			}
			return nil
		}
		return errors.New("unknown record batch property")
	}, "sprintId")
}
