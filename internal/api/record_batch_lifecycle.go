package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) previewRecordBatchLifecycle(ctx kratoshttp.Context, actor store.Principal) error {
	return s.recordBatchLifecycle(ctx, actor, false)
}

func (s service) applyRecordBatchLifecycle(ctx kratoshttp.Context, actor store.Principal) error {
	return s.recordBatchLifecycle(ctx, actor, true)
}

func (s service) recordBatchLifecycle(ctx kratoshttp.Context, actor store.Principal, apply bool) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSONWithValidator[store.RecordBatchLifecycleInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateRecordBatchLifecycleJSON(raw, apply)
	})
	if !ok {
		return nil
	}
	switch input.Action {
	case "archive", "restore", "delete", "recover":
	default:
		return writeError(ctx, http.StatusBadRequest, "invalid_record_batch_lifecycle", "action must be archive, restore, delete, or recover")
	}
	if input.ExpectedConfigRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_record_batch_lifecycle", "expectedConfigRevision must be positive")
	}
	if len(input.Items) < 1 || len(input.Items) > 50 {
		return writeError(ctx, http.StatusBadRequest, "invalid_record_batch_lifecycle", "supply 1 to 50 work items")
	}
	ids := make(map[string]struct{}, len(input.Items))
	for _, item := range input.Items {
		if _, duplicate := ids[item.ID]; duplicate || !validIdentifier(item.ID) || !item.Revision.Valid() {
			return writeError(ctx, http.StatusBadRequest, "invalid_record_batch_lifecycle", "supply distinct work item identifiers with current work item revisions")
		}
		ids[item.ID] = struct{}{}
	}
	if apply {
		if !validRecordPlanPreviewHash(input.PreviewHash) {
			return writeError(ctx, http.StatusConflict, "invalid_record_batch_lifecycle_preview", "supply a valid batch lifecycle preview hash")
		}
		key, ok := readIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		input.IdempotencyKey = key
		result, err := s.storage.ApplyRecordBatchLifecycle(ctx, actor, projectID, input)
		if err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		return ctx.JSON(http.StatusOK, result)
	}
	result, err := s.storage.PreviewRecordBatchLifecycle(ctx, actor, projectID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateRecordBatchLifecycleJSON(raw []byte, apply bool) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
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
				if err := validateObjectProperties(item, "id", "revision"); err != nil {
					return err
				}
			}
			return nil
		}
		return errors.New("unknown batch lifecycle property")
	})
}
