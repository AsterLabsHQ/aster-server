package workitem

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// PreviewRecordBatchUpdate handles POST /open/v1/projects/{projectId}/records/batch-update:preview.
func (h *Handler) PreviewRecordBatchUpdate(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.recordBatchUpdate(ctx, actor, false)
}

// ApplyRecordBatchUpdate handles POST /open/v1/projects/{projectId}/records/batch-update:apply.
func (h *Handler) ApplyRecordBatchUpdate(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.recordBatchUpdate(ctx, actor, true)
}

func (h *Handler) recordBatchUpdate(ctx kratoshttp.Context, actor workitembiz.Actor, apply bool) error {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSON[workitembiz.RecordBatchUpdateInput](h, ctx, h.hooks.RecordRowsJSONBodyLimit, func(raw []byte) error {
		return h.validateRecordBatchUpdateJSON(raw, apply)
	})
	if !ok {
		return nil
	}
	if err := input.SharedChanges().ValidateChanges(); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	for _, item := range input.Items {
		if err := item.ValidateChanges(); err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	if apply {
		key, ok := h.hooks.ReadIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		input.IdempotencyKey = key
		result, err := h.service.ApplyRecordBatchUpdate(ctx, actor, projectID, input)
		if err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
		return ctx.JSON(http.StatusOK, result)
	}
	result, err := h.service.PreviewRecordBatchUpdate(ctx, actor, projectID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateRecordBatchUpdateJSON(raw []byte, apply bool) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "expectedConfigRevision", "sprintId":
			return nil
		case "previewHash":
			if apply {
				return nil
			}
		case "values":
			return h.validateBatchFields(value)
		case "assigneeIds":
			return h.hooks.ValidateObjectProperties(value, "set", "add", "remove")
		case "schedule":
			return h.hooks.ValidateObjectProperties(value, "startDate", "dueDate", "estimateMinutes")
		case "items":
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil {
				return err
			}
			for _, item := range items {
				if err := h.validateRecordBatchUpdateItemJSON(item); err != nil {
					return err
				}
			}
			return nil
		}
		return errors.New("unknown batch update property")
	}, "sprintId")
}

func (h *Handler) validateRecordBatchUpdateItemJSON(raw json.RawMessage) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "id", "revision", "title", "sprintId":
			return nil
		case "values":
			return h.validateBatchFields(value)
		case "assigneeIds":
			return h.hooks.ValidateObjectProperties(value, "set", "add", "remove")
		case "schedule":
			return h.hooks.ValidateObjectProperties(value, "startDate", "dueDate", "estimateMinutes")
		}
		return errors.New("unknown batch update item property")
	}, "sprintId")
}

func (h *Handler) validateBatchFields(raw json.RawMessage) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(id string, change json.RawMessage) error {
		if !h.hooks.ValidIdentifier(id) {
			return errors.New("invalid field identifier")
		}
		if err := h.hooks.ValidateObjectMembers(change, false, func(op string, _ json.RawMessage) error {
			switch op {
			case "set", "add", "remove":
				return nil
			}
			return errors.New("unknown field operation")
		}, "set"); err != nil {
			return err
		}
		return h.hooks.ValidateFieldAssignmentsJSON(change)
	})
}

// PreviewRecordBatchTransition handles POST /open/v1/projects/{projectId}/records/batch-transition:preview.
func (h *Handler) PreviewRecordBatchTransition(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.recordBatchTransition(ctx, actor, false)
}

// ApplyRecordBatchTransition handles POST /open/v1/projects/{projectId}/records/batch-transition:apply.
func (h *Handler) ApplyRecordBatchTransition(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.recordBatchTransition(ctx, actor, true)
}

func (h *Handler) recordBatchTransition(ctx kratoshttp.Context, actor workitembiz.Actor, apply bool) error {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSON[workitembiz.RecordBatchTransitionInput](h, ctx, h.hooks.RecordValueJSONBodyLimit, func(raw []byte) error {
		return h.validateRecordBatchTransitionJSON(raw, apply)
	})
	if !ok {
		return nil
	}
	if input.ExpectedConfigRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_batch_transition", "expectedConfigRevision must be positive")
	}
	if len(input.Items) < 1 || len(input.Items) > 50 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_batch_transition", "supply 1 to 50 work items")
	}
	ids := make(map[string]struct{}, len(input.Items))
	for _, item := range input.Items {
		if _, duplicate := ids[item.ID]; duplicate || !h.hooks.ValidIdentifier(item.ID) || !item.Revision.Valid() || !h.hooks.ValidIdentifier(item.Status) {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_batch_transition", "supply distinct work item identifiers with current work item revisions and valid target statuses")
		}
		if err := item.ValidateEdits(); err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
		ids[item.ID] = struct{}{}
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	if apply {
		if !h.hooks.ValidRecordPlanPreviewHash(input.PreviewHash) {
			return h.hooks.WriteError(ctx, http.StatusConflict, "invalid_record_batch_preview", "supply a valid batch transition preview hash")
		}
		key, ok := h.hooks.ReadIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		input.IdempotencyKey = key
		result, err := h.service.ApplyRecordBatchTransition(ctx, actor, projectID, input)
		if err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
		return ctx.JSON(http.StatusOK, result)
	}
	result, err := h.service.PreviewRecordBatchTransition(ctx, actor, projectID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateRecordBatchTransitionJSON(raw []byte, apply bool) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "expectedConfigRevision":
			return nil
		case "placement":
			return h.hooks.ValidateObjectProperties(value, "beforeId", "afterId")
		case "previewHash":
			if apply {
				return nil
			}
		case "items":
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil {
				return err
			}
			for _, item := range items {
				if err := h.hooks.ValidateObjectMembers(item, false, func(name string, value json.RawMessage) error {
					switch name {
					case "id", "revision", "status", "assigneeIds":
						return nil
					case "values", "transitionValues":
						return h.hooks.ValidateFieldAssignmentsJSON(value)
					}
					return errors.New("unknown batch transition item property")
				}); err != nil {
					return err
				}
			}
			return nil
		}
		return errors.New("unknown batch transition property")
	})
}

// RecordTransitionTargets handles POST /open/v1/projects/{projectId}/records/batch-transition:targets.
func (h *Handler) RecordTransitionTargets(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, recordIDs, err := h.readRecordSelection(ctx, actor, 50, "invalid_record_transition_targets")
	if err != nil || recordIDs == nil {
		return err
	}
	result, err := h.selection.RecordTransitionTargets(ctx, actor, projectID, recordIDs)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// RecordCapabilities handles POST /open/v1/projects/{projectId}/records:capabilities.
func (h *Handler) RecordCapabilities(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, recordIDs, err := h.readRecordSelection(ctx, actor, 100, "invalid_record_capabilities")
	if err != nil || recordIDs == nil {
		return err
	}
	result, err := h.selection.RecordCapabilities(ctx, actor, projectID, recordIDs)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// RecordAttachments handles POST /open/v1/projects/{projectId}/records:attachments.
func (h *Handler) RecordAttachments(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID, recordIDs, err := h.readRecordSelection(ctx, actor, 100, "invalid_record_attachments")
	if err != nil || recordIDs == nil {
		return err
	}
	items, err := h.selection.RecordAttachments(ctx, actor, projectID, recordIDs)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, map[string]any{"items": items})
}

// readRecordSelection reads a request that only names work items. It returns no
// IDs after it has written an error response.
func (h *Handler) readRecordSelection(ctx kratoshttp.Context, actor workitembiz.Actor, limit int, code string) (string, []string, error) {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return "", nil, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSON[struct {
		RecordIDs []string `json:"recordIds"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error { return h.hooks.ValidateObjectProperties(raw, "recordIds") })
	if !ok {
		return "", nil, nil
	}
	if !h.validSelection(input.RecordIDs, limit) {
		return "", nil, h.hooks.WriteError(ctx, http.StatusBadRequest, code, fmt.Sprintf("supply 1 to %d distinct work item identifiers", limit))
	}
	if h.selection == nil {
		return "", nil, h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	return projectID, input.RecordIDs, nil
}

func (h *Handler) validSelection(recordIDs []string, limit int) bool {
	seen := make(map[string]struct{}, len(recordIDs))
	for _, id := range recordIDs {
		seen[id] = struct{}{}
		if !h.hooks.ValidIdentifier(id) {
			return false
		}
	}
	return len(seen) > 0 && len(seen) <= limit && len(seen) == len(recordIDs)
}

// RankRecords handles POST /open/v1/projects/{projectId}/records:rank.
func (h *Handler) RankRecords(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSON[workitembiz.RecordRankInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			switch name {
			case "recordIds":
				return nil
			case "placement":
				return h.hooks.ValidateObjectProperties(value, "beforeId", "afterId")
			}
			return errors.New("unknown work item rank property")
		})
	})
	if !ok {
		return nil
	}
	if !h.validSelection(input.RecordIDs, 50) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_rank", "supply 1 to 50 distinct work item identifiers")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	if err := h.service.RankRecords(ctx, actor, projectID, input); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

// PreviewRecordBatchLifecycle handles POST /open/v1/projects/{projectId}/records/batch-lifecycle:preview.
func (h *Handler) PreviewRecordBatchLifecycle(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.recordBatchLifecycle(ctx, actor, false)
}

// ApplyRecordBatchLifecycle handles POST /open/v1/projects/{projectId}/records/batch-lifecycle:apply.
func (h *Handler) ApplyRecordBatchLifecycle(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.recordBatchLifecycle(ctx, actor, true)
}

func (h *Handler) recordBatchLifecycle(ctx kratoshttp.Context, actor workitembiz.Actor, apply bool) error {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSON[workitembiz.RecordBatchLifecycleInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.validateRecordBatchLifecycleJSON(raw, apply)
	})
	if !ok {
		return nil
	}
	switch input.Action {
	case "archive", "restore", "delete", "recover":
	default:
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_batch_lifecycle", "action must be archive, restore, delete, or recover")
	}
	if input.ExpectedConfigRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_batch_lifecycle", "expectedConfigRevision must be positive")
	}
	if len(input.Items) < 1 || len(input.Items) > 50 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_batch_lifecycle", "supply 1 to 50 work items")
	}
	ids := make(map[string]struct{}, len(input.Items))
	for _, item := range input.Items {
		if _, duplicate := ids[item.ID]; duplicate || !h.hooks.ValidIdentifier(item.ID) || !item.Revision.Valid() {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_batch_lifecycle", "supply distinct work item identifiers with current work item revisions")
		}
		ids[item.ID] = struct{}{}
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	if apply {
		if !h.hooks.ValidRecordPlanPreviewHash(input.PreviewHash) {
			return h.hooks.WriteError(ctx, http.StatusConflict, "invalid_record_batch_lifecycle_preview", "supply a valid batch lifecycle preview hash")
		}
		key, ok := h.hooks.ReadIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		input.IdempotencyKey = key
		result, err := h.service.ApplyRecordBatchLifecycle(ctx, actor, projectID, input)
		if err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
		return ctx.JSON(http.StatusOK, result)
	}
	result, err := h.service.PreviewRecordBatchLifecycle(ctx, actor, projectID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateRecordBatchLifecycleJSON(raw []byte, apply bool) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "action", "expectedConfigRevision":
			return nil
		case "previewHash":
			if apply {
				return nil
			}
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
		return errors.New("unknown batch lifecycle property")
	})
}

// PreviewRecordBatchNodeAction handles POST /open/v1/projects/{projectId}/records/batch-node-action:preview.
func (h *Handler) PreviewRecordBatchNodeAction(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.recordBatchNodeAction(ctx, actor, false)
}

// ApplyRecordBatchNodeAction handles POST /open/v1/projects/{projectId}/records/batch-node-action:apply.
func (h *Handler) ApplyRecordBatchNodeAction(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.recordBatchNodeAction(ctx, actor, true)
}

func (h *Handler) recordBatchNodeAction(ctx kratoshttp.Context, actor workitembiz.Actor, apply bool) error {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSON[workitembiz.RecordBatchNodeActionInput](h, ctx, h.hooks.RecordValueJSONBodyLimit, func(raw []byte) error {
		return h.validateRecordBatchNodeActionJSON(raw, apply)
	})
	if !ok {
		return nil
	}
	if input.ExpectedConfigRevision < 1 || len(input.Items) < 1 || len(input.Items) > 50 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_batch_node_action", "supply a positive configuration revision and 1 to 50 work items")
	}
	ids := make(map[string]struct{}, len(input.Items))
	for _, item := range input.Items {
		if _, duplicate := ids[item.ID]; duplicate || !h.hooks.ValidIdentifier(item.ID) || !h.hooks.ValidIdentifier(item.NodeID) {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_batch_node_action", "supply distinct work item identifiers and valid node identifiers")
		}
		if !item.Revision.Valid() || item.Attempt < 1 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_node_action", "supply the work item revision and a positive attempt number")
		}
		if len(item.Values) > 80 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_fields", "supply at most 80 node form fields per work item")
		}
		reason := strings.TrimSpace(item.Reason)
		switch item.Action {
		case "confirm":
		case "return":
			if !h.hooks.ValidIdentifier(item.TargetNodeID) || reason == "" || strings.ContainsRune(reason, 0) || utf8.RuneCountInString(reason) > 1000 || item.Values != nil {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_node_return", "supply a valid return target and a reason of up to 1000 characters, and omit form values")
			}
		default:
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_batch_node_action", "select confirm or return")
		}
		ids[item.ID] = struct{}{}
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	if apply {
		if !h.hooks.ValidRecordPlanPreviewHash(input.PreviewHash) {
			return h.hooks.WriteError(ctx, http.StatusConflict, "invalid_record_batch_preview", "supply a valid batch node action preview hash")
		}
		key, ok := h.readNodeIntentKey(ctx)
		if !ok {
			return nil
		}
		input.IdempotencyKey = key
		result, err := h.service.EnqueueRecordNodeIntentBatch(ctx, actor, projectID, input)
		if err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
		return ctx.JSON(http.StatusAccepted, result)
	}
	result, err := h.service.PreviewRecordNodeIntentBatch(ctx, actor, projectID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateRecordBatchNodeActionJSON(raw []byte, apply bool) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "expectedConfigRevision":
			return nil
		case "previewHash":
			if apply {
				return nil
			}
		case "items":
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil {
				return err
			}
			for _, item := range items {
				var action string
				var hasReturnMetadata bool
				if err := h.hooks.ValidateObjectMembers(item, false, func(name string, value json.RawMessage) error {
					switch name {
					case "id", "nodeId", "revision", "attempt":
						return nil
					case "action":
						return json.Unmarshal(value, &action)
					case "targetNodeId", "reason":
						hasReturnMetadata = true
						return nil
					case "values":
						return h.hooks.ValidateFieldAssignmentsJSON(value)
					}
					return errors.New("unknown batch node action item property")
				}); err != nil {
					return err
				}
				if action == "confirm" && hasReturnMetadata {
					return errors.New("omit the return target and reason when confirming a node")
				}
			}
			return nil
		}
		return errors.New("unknown batch node action property")
	})
}
