package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) projectDefinitionDraft(ctx kratoshttp.Context, actor store.Principal) error {
	draft, err := s.storage.ProjectDefinitionDraft(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func (s service) saveProjectDefinitionDraft(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[struct {
		Revision            *int64                   `json:"revision"`
		BaseProjectRevision int64                    `json:"baseProjectRevision"`
		Configuration       store.SpaceConfiguration `json:"configuration"`
	}](ctx, maxConfigJSONBody, validateProjectDefinitionDraftJSON)
	if !ok {
		return nil
	}
	if input.Revision == nil || *input.Revision < 0 || input.BaseProjectRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the draft revision and a positive base project revision")
	}
	config := input.Configuration
	if config.Revision < 0 || config.Types == nil || config.Fields == nil || config.Roles == nil ||
		config.Relations == nil || config.Workflows == nil || config.Forms == nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_project_definition", "supply all definition collections and a nonnegative configuration revision if present")
	}
	draft, err := s.storage.SaveProjectDefinitionDraft(ctx, actor, ctx.Vars().Get("projectId"), store.SaveProjectDefinitionDraftInput{
		Revision: *input.Revision, BaseProjectRevision: input.BaseProjectRevision, Configuration: config,
	})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func validateProjectDefinitionDraftJSON(raw []byte) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "revision", "baseProjectRevision":
			return nil
		case "configuration":
			return validateConfigurationJSON(value)
		default:
			return errors.New("unknown project definition draft property")
		}
	})
}

func (s service) previewProjectDefinitionDraft(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PreviewProjectDefinitionDraftInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "revision", "baseProjectRevision", "autoUpgradeUnfinished")
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 || input.BaseProjectRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply positive draft and base project revisions")
	}
	preview, err := s.storage.PreviewProjectDefinitionDraft(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func (s service) simulateProjectDefinitionDraft(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ProjectDefinitionSimulationInput](ctx, maxConfigJSONBody, validateProjectDefinitionSimulationJSON)
	if !ok {
		return nil
	}
	if input.BaseProjectRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive base project revision")
	}
	result, err := s.storage.SimulateProjectDefinitionDraft(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) publishProjectDefinitionDraft(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PublishProjectDefinitionDraftInput](ctx, maxJSONBody, validateProjectDefinitionPublishJSON)
	if !ok {
		return nil
	}
	if input.Revision < 1 || input.BaseProjectRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply positive draft and base project revisions")
	}
	config, err := s.storage.PublishProjectDefinitionDraft(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, config)
}

func validateProjectDefinitionPublishJSON(raw []byte) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "revision", "baseProjectRevision", "autoUpgradeUnfinished":
			return nil
		case "previewHash":
			var hash string
			if json.Unmarshal(value, &hash) != nil || !validRecordPlanPreviewHash(hash) {
				return errors.New("invalid project definition preview hash")
			}
			return nil
		default:
			return errors.New("unknown project definition publish property")
		}
	})
}
