package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) previewRecordBatchTransition(ctx kratoshttp.Context, actor store.Principal) error {
	return s.recordBatchTransition(ctx, actor, false)
}

func (s service) applyRecordBatchTransition(ctx kratoshttp.Context, actor store.Principal) error {
	return s.recordBatchTransition(ctx, actor, true)
}

func (s service) recordBatchTransition(ctx kratoshttp.Context, actor store.Principal, apply bool) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSONWithValidator[store.RecordBatchTransitionInput](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateRecordBatchTransitionJSON(raw, apply)
	})
	if !ok {
		return nil
	}
	if input.ExpectedConfigRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_record_batch_transition", "expectedConfigRevision must be positive")
	}
	if len(input.Items) < 1 || len(input.Items) > 50 {
		return writeError(ctx, http.StatusBadRequest, "invalid_record_batch_transition", "supply 1 to 50 work items")
	}
	ids := make(map[string]struct{}, len(input.Items))
	for _, item := range input.Items {
		if _, duplicate := ids[item.ID]; duplicate || !validIdentifier(item.ID) || !item.Revision.Valid() || !validIdentifier(item.Status) {
			return writeError(ctx, http.StatusBadRequest, "invalid_record_batch_transition", "supply distinct work item identifiers with current work item revisions and valid target statuses")
		}
		if len(item.TransitionValues) > 80 {
			return writeError(ctx, http.StatusBadRequest, "invalid_fields", "supply at most 80 transition fields per work item")
		}
		ids[item.ID] = struct{}{}
	}
	if apply {
		if !validRecordPlanPreviewHash(input.PreviewHash) {
			return writeError(ctx, http.StatusConflict, "invalid_record_batch_preview", "supply a valid batch transition preview hash")
		}
		key, ok := readIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		input.IdempotencyKey = key
		result, err := s.storage.ApplyRecordBatchTransition(ctx, actor, projectID, input)
		if err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		return ctx.JSON(http.StatusOK, result)
	}
	result, err := s.storage.PreviewRecordBatchTransition(ctx, actor, projectID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateRecordBatchTransitionJSON(raw []byte, apply bool) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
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
				if err := validateObjectMembers(item, false, func(name string, value json.RawMessage) error {
					switch name {
					case "id", "revision", "status":
						return nil
					case "transitionValues":
						return validateFieldAssignmentsJSON(value)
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
