package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) previewRecordBatchNodeAction(ctx kratoshttp.Context, actor store.Principal) error {
	return s.recordBatchNodeAction(ctx, actor, false)
}

func (s service) applyRecordBatchNodeAction(ctx kratoshttp.Context, actor store.Principal) error {
	return s.recordBatchNodeAction(ctx, actor, true)
}

func (s service) recordBatchNodeAction(ctx kratoshttp.Context, actor store.Principal, apply bool) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSONWithValidator[store.RecordBatchNodeActionInput](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateRecordBatchNodeActionJSON(raw, apply)
	})
	if !ok {
		return nil
	}
	if input.ExpectedConfigRevision < 1 || len(input.Items) < 1 || len(input.Items) > 50 {
		return writeError(ctx, http.StatusBadRequest, "invalid_record_batch_node_action", "supply a positive configuration revision and 1 to 50 work items")
	}
	ids := make(map[string]struct{}, len(input.Items))
	for _, item := range input.Items {
		if _, duplicate := ids[item.ID]; duplicate || !validIdentifier(item.ID) || !validIdentifier(item.NodeID) {
			return writeError(ctx, http.StatusBadRequest, "invalid_record_batch_node_action", "supply distinct work item identifiers and valid node identifiers")
		}
		if !item.Revision.Valid() || item.Attempt < 1 {
			return writeError(ctx, http.StatusBadRequest, "invalid_node_action", "supply the work item revision and a positive attempt number")
		}
		if len(item.Values) > 80 {
			return writeError(ctx, http.StatusBadRequest, "invalid_fields", "supply at most 80 node form fields per work item")
		}
		reason := strings.TrimSpace(item.Reason)
		switch item.Action {
		case "confirm":
		case "return":
			if !validIdentifier(item.TargetNodeID) || reason == "" || strings.ContainsRune(reason, 0) || utf8.RuneCountInString(reason) > 1000 || item.Values != nil {
				return writeError(ctx, http.StatusBadRequest, "invalid_node_return", "supply a valid return target and a reason of up to 1000 characters, and omit form values")
			}
		default:
			return writeError(ctx, http.StatusBadRequest, "invalid_record_batch_node_action", "select confirm or return")
		}
		ids[item.ID] = struct{}{}
	}
	if apply {
		if !validRecordPlanPreviewHash(input.PreviewHash) {
			return writeError(ctx, http.StatusConflict, "invalid_record_batch_preview", "supply a valid batch node action preview hash")
		}
		key, ok := readNodeIntentKey(ctx)
		if !ok {
			return nil
		}
		input.IdempotencyKey = key
		result, err := s.storage.EnqueueRecordNodeIntentBatch(ctx, actor, projectID, input)
		if err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		return ctx.JSON(http.StatusAccepted, result)
	}
	result, err := s.storage.PreviewRecordNodeIntentBatch(ctx, actor, projectID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateRecordBatchNodeActionJSON(raw []byte, apply bool) error {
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
				var action string
				var hasReturnMetadata bool
				if err := validateObjectMembers(item, false, func(name string, value json.RawMessage) error {
					switch name {
					case "id", "nodeId", "revision", "attempt":
						return nil
					case "action":
						return json.Unmarshal(value, &action)
					case "targetNodeId", "reason":
						hasReturnMetadata = true
						return nil
					case "values":
						return validateFieldAssignmentsJSON(value)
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
