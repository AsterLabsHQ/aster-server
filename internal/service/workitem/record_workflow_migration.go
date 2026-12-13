package workitem

import (
	"encoding/json"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

type recordWorkflowMigrationRequest struct {
	workitembiz.RecordWorkflowMigrationInput
	PreviewHash string `json:"previewHash"`
}

// PreviewRecordWorkflowMigration handles POST /open/v1/projects/{projectId}/records/workflow-migrations:preview.
func (h *Handler) PreviewRecordWorkflowMigration(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := h.readRecordWorkflowMigration(ctx, false)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	preview, err := h.service.PreviewRecordWorkflowMigration(ctx, actor, ctx.Vars().Get("projectId"), input.RecordWorkflowMigrationInput)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

// ApplyRecordWorkflowMigration handles POST /open/v1/projects/{projectId}/records/workflow-migrations:apply.
func (h *Handler) ApplyRecordWorkflowMigration(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := h.readRecordWorkflowMigration(ctx, true)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.ApplyRecordWorkflowMigration(ctx, actor, ctx.Vars().Get("projectId"), input.RecordWorkflowMigrationInput, input.PreviewHash)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	items := make([]workitembiz.WorkItemSnapshot, 0, len(result.Items))
	for _, item := range result.Items {
		items = append(items, workitembiz.WorkItemSnapshot{Record: item, Revision: item.WorkItemRevision})
	}
	return ctx.JSON(http.StatusOK, struct {
		Items    []workitembiz.WorkItemSnapshot               `json:"items"`
		Outcomes []workitembiz.RecordWorkflowMigrationOutcome `json:"outcomes"`
	}{Items: items, Outcomes: result.Outcomes})
}

func (h *Handler) readRecordWorkflowMigration(ctx kratoshttp.Context, apply bool) (recordWorkflowMigrationRequest, bool) {
	input, ok := readJSON[recordWorkflowMigrationRequest](h, ctx, h.hooks.ConfigJSONBodyLimit, func(raw []byte) error {
		if err := h.hooks.ValidateConfigurationJSON(raw); err != nil {
			return err
		}
		fields := []string{"expectedConfigRevision", "records", "groupMappings"}
		if apply {
			fields = append(fields, "previewHash")
		}
		if err := h.hooks.ValidateObjectProperties(raw, fields...); err != nil {
			return err
		}
		return h.hooks.ValidateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
			var validate func(json.RawMessage) error
			switch key {
			case "records":
				validate = h.validateRecordWorkflowMigrationProperties
			case "groupMappings":
				validate = func(item json.RawMessage) error {
					return h.hooks.ValidateObjectProperties(item, "groupId", "targetId", "complete")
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
	if !h.hooks.ValidIdentifier(ctx.Vars().Get("projectId")) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid project identifier")
		return input, false
	}
	if input.ExpectedConfigRevision < 1 {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current project configuration revision")
		return input, false
	}
	for _, record := range input.Records {
		if (apply || record.ExpectedRevision != "") && !record.ExpectedRevision.Valid() {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_workflow_migration_record", "supply a valid current work item revision")
			return input, false
		}
	}
	return input, true
}

func (h *Handler) validateRecordWorkflowMigrationProperties(raw json.RawMessage) error {
	if err := h.hooks.ValidateObjectProperties(raw, "recordId", "expectedRevision", "targetWorkflowId", "targetStatusId", "nodeMappings", "completeNodeIds", "roleMappings"); err != nil {
		return err
	}
	return h.hooks.ValidateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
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
			if err := h.hooks.ValidateObjectProperties(item, fields...); err != nil {
				return err
			}
		}
		return nil
	})
}
