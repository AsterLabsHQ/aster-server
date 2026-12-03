package api

import (
	"encoding/json"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

type recordWorkflowMigrationRequest struct {
	store.RecordWorkflowMigrationInput
	PreviewHash string `json:"previewHash"`
}

func (s service) previewRecordWorkflowMigration(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readRecordWorkflowMigration(ctx, false)
	if !ok {
		return nil
	}
	preview, err := s.storage.PreviewRecordWorkflowMigration(ctx, actor, ctx.Vars().Get("projectId"), input.RecordWorkflowMigrationInput)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func (s service) applyRecordWorkflowMigration(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readRecordWorkflowMigration(ctx, true)
	if !ok {
		return nil
	}
	result, err := s.storage.ApplyRecordWorkflowMigration(ctx, actor, ctx.Vars().Get("projectId"), input.RecordWorkflowMigrationInput, input.PreviewHash)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	items := make([]store.WorkItemSnapshot, 0, len(result.Items))
	for _, item := range result.Items {
		items = append(items, store.WorkItemSnapshot{Record: item, Revision: item.WorkItemRevision})
	}
	return ctx.JSON(http.StatusOK, struct {
		Items    []store.WorkItemSnapshot               `json:"items"`
		Outcomes []store.RecordWorkflowMigrationOutcome `json:"outcomes"`
	}{Items: items, Outcomes: result.Outcomes})
}

func readRecordWorkflowMigration(ctx kratoshttp.Context, apply bool) (recordWorkflowMigrationRequest, bool) {
	input, ok := readJSONWithValidator[recordWorkflowMigrationRequest](ctx, maxConfigJSONBody, func(raw []byte) error {
		if err := validateConfigurationJSON(raw); err != nil {
			return err
		}
		fields := []string{"expectedConfigRevision", "records", "groupMappings"}
		if apply {
			fields = append(fields, "previewHash")
		}
		if err := validateObjectProperties(raw, fields...); err != nil {
			return err
		}
		return validateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
			var validate func(json.RawMessage) error
			switch key {
			case "records":
				validate = validateRecordWorkflowMigrationProperties
			case "groupMappings":
				validate = func(item json.RawMessage) error {
					return validateObjectProperties(item, "groupId", "targetId", "complete")
				}
			default:
				return nil
			}
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil {
				return err
			}
			for _, item := range items {
				if err := validate(item); err != nil {
					return err
				}
			}
			return nil
		})
	})
	if !ok {
		return input, false
	}
	if !validIdentifier(ctx.Vars().Get("projectId")) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid project identifier")
		return input, false
	}
	if input.ExpectedConfigRevision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current project configuration revision")
		return input, false
	}
	for _, record := range input.Records {
		if (apply || record.ExpectedRevision != "") && !record.ExpectedRevision.Valid() {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_workflow_migration_record", "supply a valid current work item revision")
			return input, false
		}
	}
	return input, true
}

func validateRecordWorkflowMigrationProperties(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "recordId", "expectedRevision", "targetWorkflowId", "targetStatusId", "nodeMappings", "completeNodeIds", "roleMappings"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
		var fields []string
		switch key {
		case "nodeMappings":
			fields = []string{"sourceNodeId", "targetNodeId"}
		case "roleMappings":
			fields = []string{"sourceRoleId", "targetRoleId"}
		default:
			return nil
		}
		var items []json.RawMessage
		if err := json.Unmarshal(value, &items); err != nil {
			return err
		}
		for _, item := range items {
			if err := validateObjectProperties(item, fields...); err != nil {
				return err
			}
		}
		return nil
	})
}
