package definition

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

type projectTemplateImportRequest struct {
	definitionbiz.ProjectTemplateImportInput
	PreviewHash string `json:"previewHash"`
}

func (h *Handler) PreviewProjectTemplateImport(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := h.readProjectTemplateImport(ctx, false)
	if !ok {
		return nil
	}
	result, err := h.service.PreviewProjectTemplateImport(ctx, actor, ctx.Vars().Get("templateId"), input.ProjectTemplateImportInput)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) ImportProjectTemplate(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := h.readProjectTemplateImport(ctx, true)
	if !ok {
		return nil
	}
	result, err := h.service.ImportProjectTemplate(ctx, actor, ctx.Vars().Get("templateId"), input.ProjectTemplateImportInput, input.PreviewHash)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) readProjectTemplateImport(ctx kratoshttp.Context, commit bool) (projectTemplateImportRequest, bool) {
	input, ok := readJSONWithValidator[projectTemplateImportRequest](h, ctx, h.hooks.ConfigJSONBodyLimit, func(raw []byte) error {
		return h.ValidateTemplateImportJSON(raw, commit)
	})
	if !ok {
		return input, false
	}
	if !h.hooks.ValidIdentifier(ctx.Vars().Get("templateId")) || !h.hooks.ValidIdentifier(input.SourceTemplateID) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid target and source template identifier")
		return input, false
	}
	if input.ExpectedDraftRevision < 1 || input.SourceTemplateRevision < 1 {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the source release and current target draft revision")
		return input, false
	}
	const componentLimit = definitionbiz.MaxProjectTemplateComponents
	if len(input.Selections) == 0 || len(input.Selections) > componentLimit || len(input.Renames) > componentLimit {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_project_template_import", "select at least one component and stay within the configuration limits")
		return input, false
	}
	if commit {
		if len(input.PreviewHash) != 64 || strings.ToLower(input.PreviewHash) != input.PreviewHash {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_import_preview", "supply a valid preview hash")
			return input, false
		}
		if _, err := hex.DecodeString(input.PreviewHash); err != nil {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_import_preview", "supply a valid preview hash")
			return input, false
		}
	}
	return input, true
}

func (h *Handler) ValidateTemplateImportJSON(raw []byte, commit bool) error {
	if err := h.hooks.ValidateConfigurationJSON(raw); err != nil {
		return err
	}
	allowed := []string{"sourceTemplateId", "sourceTemplateRevision", "expectedDraftRevision", "selections", "renames"}
	if commit {
		allowed = append(allowed, "previewHash")
	}
	if err := h.hooks.ValidateObjectProperties(raw, allowed...); err != nil {
		return err
	}
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		var keys []string
		switch name {
		case "selections":
			keys = []string{"kind", "id"}
		case "renames":
			keys = []string{"kind", "id", "targetKey", "targetName"}
		default:
			return nil
		}
		var items []json.RawMessage
		if err := json.Unmarshal(value, &items); err != nil {
			return err
		}
		for _, item := range items {
			if err := h.hooks.ValidateObjectProperties(item, keys...); err != nil {
				return err
			}
			if name != "renames" {
				continue
			}
			var rename struct {
				Kind      string  `json:"kind"`
				TargetKey *string `json:"targetKey"`
			}
			if err := json.Unmarshal(item, &rename); err != nil {
				return err
			}
			unkeyed := false
			switch rename.Kind {
			case "relation", "hierarchyTree", "rollup", "module", "sharedView", "taskTemplate", "automationTemplate":
				unkeyed = true
			case "reviewElement":
				if rename.TargetKey == nil {
					return errors.New("a review element rename requires a target key")
				}
			}
			if rename.TargetKey != nil && (unkeyed || !h.hooks.ValidIdentifier(*rename.TargetKey)) {
				return errors.New("invalid target key")
			}
		}
		return nil
	})
}
