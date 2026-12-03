package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

type projectTemplateImportRequest struct {
	store.ProjectTemplateImportInput
	PreviewHash string `json:"previewHash"`
}

func (s service) previewProjectTemplateImport(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readProjectTemplateImport(ctx, false)
	if !ok {
		return nil
	}
	result, err := s.storage.PreviewProjectTemplateImport(ctx, actor, ctx.Vars().Get("templateId"), input.ProjectTemplateImportInput)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) importProjectTemplate(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readProjectTemplateImport(ctx, true)
	if !ok {
		return nil
	}
	result, err := s.storage.ImportProjectTemplate(ctx, actor, ctx.Vars().Get("templateId"), input.ProjectTemplateImportInput, input.PreviewHash)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func readProjectTemplateImport(ctx kratoshttp.Context, commit bool) (projectTemplateImportRequest, bool) {
	input, ok := readJSONWithValidator[projectTemplateImportRequest](ctx, maxConfigJSONBody, func(raw []byte) error {
		return validateTemplateImportJSON(raw, commit)
	})
	if !ok {
		return input, false
	}
	if !validIdentifier(ctx.Vars().Get("templateId")) || !validIdentifier(input.SourceTemplateID) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid target and source template identifier")
		return input, false
	}
	if input.ExpectedDraftRevision < 1 || input.SourceTemplateRevision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the source release and current target draft revision")
		return input, false
	}
	const componentLimit = store.MaxProjectTemplateComponents
	if len(input.Selections) == 0 || len(input.Selections) > componentLimit || len(input.Renames) > componentLimit {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_project_template_import", "select at least one component and stay within the configuration limits")
		return input, false
	}
	if commit {
		if len(input.PreviewHash) != 64 || strings.ToLower(input.PreviewHash) != input.PreviewHash {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_import_preview", "supply a valid preview hash")
			return input, false
		}
		if _, err := hex.DecodeString(input.PreviewHash); err != nil {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_import_preview", "supply a valid preview hash")
			return input, false
		}
	}
	return input, true
}

func validateTemplateImportJSON(raw []byte, commit bool) error {
	if err := validateConfigurationJSON(raw); err != nil {
		return err
	}
	allowed := []string{"sourceTemplateId", "sourceTemplateRevision", "expectedDraftRevision", "selections", "renames"}
	if commit {
		allowed = append(allowed, "previewHash")
	}
	if err := validateObjectProperties(raw, allowed...); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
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
			if err := validateObjectProperties(item, keys...); err != nil {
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
			if rename.TargetKey != nil && (unkeyed || !validIdentifier(*rename.TargetKey)) {
				return errors.New("invalid target key")
			}
		}
		return nil
	})
}
