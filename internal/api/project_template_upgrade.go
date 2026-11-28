package api

import (
	"encoding/json"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

type projectTemplateUpgradeRequest struct {
	store.ProjectTemplateUpgradeInput
	PreviewHash string `json:"previewHash"`
}

func (s service) previewProjectTemplateUpgrade(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readProjectTemplateUpgrade(ctx, false)
	if !ok {
		return nil
	}
	result, err := s.storage.PreviewProjectTemplateUpgrade(ctx, actor, ctx.Vars().Get("projectId"), input.ProjectTemplateUpgradeInput)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) applyProjectTemplateUpgrade(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readProjectTemplateUpgrade(ctx, true)
	if !ok {
		return nil
	}
	result, err := s.storage.ApplyProjectTemplateUpgrade(ctx, actor, ctx.Vars().Get("projectId"), input.ProjectTemplateUpgradeInput, input.PreviewHash)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func readProjectTemplateUpgrade(ctx kratoshttp.Context, apply bool) (projectTemplateUpgradeRequest, bool) {
	input, ok := readJSONWithValidator[projectTemplateUpgradeRequest](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		if err := validateConfigurationJSON(raw); err != nil {
			return err
		}
		fields := []string{"templateRevision", "expectedRevision", "sections", "resolutions"}
		if apply {
			fields = append(fields, "previewHash")
		}
		if err := validateObjectProperties(raw, fields...); err != nil {
			return err
		}
		return validateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
			if key != "resolutions" {
				return nil
			}
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil {
				return err
			}
			for _, item := range items {
				if err := validateObjectProperties(item, "section", "id", "choice"); err != nil {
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
	if input.TemplateRevision < 1 || input.ExpectedRevision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a template release and the current project revision")
		return input, false
	}
	return input, true
}
