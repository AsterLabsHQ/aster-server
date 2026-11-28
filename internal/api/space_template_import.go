package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

type spaceTemplateImportRequest struct {
	store.SpaceTemplateImportInput
	PreviewHash string `json:"previewHash"`
}

func (s service) previewSpaceTemplateImport(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readSpaceTemplateImport(ctx, false)
	if !ok {
		return nil
	}
	result, err := s.storage.PreviewSpaceTemplateImport(ctx, actor, ctx.Vars().Get("spaceId"), input.SpaceTemplateImportInput)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) importSpaceTemplate(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readSpaceTemplateImport(ctx, true)
	if !ok {
		return nil
	}
	result, err := s.storage.ImportSpaceTemplate(ctx, actor, ctx.Vars().Get("spaceId"), input.SpaceTemplateImportInput, input.PreviewHash)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func readSpaceTemplateImport(ctx kratoshttp.Context, commit bool) (spaceTemplateImportRequest, bool) {
	input, ok := readJSONWithValidator[spaceTemplateImportRequest](ctx, maxConfigJSONBody, func(raw []byte) error {
		return validateTemplateImportJSON(raw, commit, false)
	})
	if !ok {
		return input, false
	}
	if !validIdentifier(ctx.Vars().Get("spaceId")) || !validIdentifier(input.SourceTemplateID) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid space and source template identifier")
		return input, false
	}
	if input.ExpectedDraftRevision < 1 || input.SourceTemplateRevision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the source release and current target draft revision")
		return input, false
	}
	return input, true
}

func validateTemplateImportJSON(raw []byte, commit, independentDraft bool) error {
	if err := validateConfigurationJSON(raw); err != nil {
		return err
	}
	allowed := []string{"sourceTemplateId", "sourceTemplateRevision", "expectedDraftRevision", "selections", "renames"}
	if !independentDraft {
		allowed = append(allowed, "followSource")
	}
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
			if name == "renames" {
				var rename struct {
					Kind      string  `json:"kind"`
					TargetKey *string `json:"targetKey"`
				}
				if err := json.Unmarshal(item, &rename); err != nil {
					return err
				}
				unkeyed := rename.Kind == "relation" || rename.Kind == "rollup"
				if independentDraft {
					switch rename.Kind {
					case "module", "sharedView", "taskTemplate", "automationTemplate":
						unkeyed = true
					}
				}
				if rename.TargetKey != nil && (unkeyed || !validIdentifier(*rename.TargetKey)) {
					return errors.New("invalid target key")
				}
			}
		}
		return nil
	})
}
