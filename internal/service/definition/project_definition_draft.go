package definition

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (h *Handler) ProjectDefinitionDraft(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	draft, err := h.service.ProjectDefinitionDraft(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func (h *Handler) SaveProjectDefinitionDraft(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[struct {
		Revision            *int64                          `json:"revision"`
		BaseProjectRevision int64                           `json:"baseProjectRevision"`
		Configuration       definitionbiz.ProjectDefinition `json:"configuration"`
	}](h, ctx, h.hooks.ConfigJSONBodyLimit, h.ValidateProjectDefinitionDraftJSON)
	if !ok {
		return nil
	}
	if input.Revision == nil || *input.Revision < 0 || input.BaseProjectRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the draft revision and a positive base project revision")
	}
	config := input.Configuration
	if config.Revision < 0 || config.Types == nil || config.Fields == nil || config.Roles == nil ||
		config.Relations == nil || config.Workflows == nil || config.Forms == nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_project_definition", "supply all definition collections and a nonnegative configuration revision if present")
	}
	draft, err := h.service.SaveProjectDefinitionDraft(ctx, actor, ctx.Vars().Get("projectId"), definitionbiz.SaveProjectDefinitionDraftInput{
		Revision: *input.Revision, BaseProjectRevision: input.BaseProjectRevision, Configuration: config,
	})
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func (h *Handler) ValidateProjectDefinitionDraftJSON(raw []byte) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "revision", "baseProjectRevision":
			return nil
		case "configuration":
			return h.hooks.ValidateConfigurationJSON(value)
		default:
			return errors.New("unknown project definition draft property")
		}
	})
}

func (h *Handler) PreviewProjectDefinitionDraft(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.PreviewProjectDefinitionDraftInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "baseProjectRevision", "autoUpgradeUnfinished")
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 || input.BaseProjectRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply positive draft and base project revisions")
	}
	preview, err := h.service.PreviewProjectDefinitionDraft(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func (h *Handler) SimulateProjectDefinitionDraft(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.ProjectDefinitionSimulationInput](h, ctx, h.hooks.ConfigJSONBodyLimit, h.validateProjectDefinitionSimulationJSON)
	if !ok {
		return nil
	}
	if input.BaseProjectRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive base project revision")
	}
	result, err := h.service.SimulateProjectDefinitionDraft(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) PublishProjectDefinitionDraft(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.PublishProjectDefinitionDraftInput](h, ctx, h.hooks.JSONBodyLimit, h.validateProjectDefinitionPublishJSON)
	if !ok {
		return nil
	}
	if input.Revision < 1 || input.BaseProjectRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply positive draft and base project revisions")
	}
	config, err := h.service.PublishProjectDefinitionDraft(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, config)
}

func (h *Handler) validateProjectDefinitionPublishJSON(raw []byte) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "revision", "baseProjectRevision", "autoUpgradeUnfinished":
			return nil
		case "previewHash":
			var hash string
			if json.Unmarshal(value, &hash) != nil || !h.hooks.ValidRecordPlanPreviewHash(hash) {
				return errors.New("invalid project definition preview hash")
			}
			return nil
		default:
			return errors.New("unknown project definition publish property")
		}
	})
}
