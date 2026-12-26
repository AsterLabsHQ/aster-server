package definition

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (h *Handler) SpaceSettings(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	settings, err := h.service.SpaceSettings(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, settings)
}

func (h *Handler) UpdateSpaceSettings(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.UpdateSpaceSettingsInput](h, ctx, h.hooks.JSONBodyLimit, h.validateSpaceSettingsJSON)
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current space settings revision")
	}
	settings, err := h.service.UpdateSpaceSettings(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, settings)
}

func (h *Handler) validateSpaceSettingsJSON(raw []byte) error {
	required := [...]string{"name", "iconKey", "baseTimeZone", "showLateNodes", "expectedRevision"}
	count := 0
	if err := h.hooks.ValidateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
		if !slices.Contains(required[:], name) {
			return errors.New("unknown space settings field")
		}
		count++
		return nil
	}); err != nil {
		return err
	}
	if count != len(required) {
		return errors.New("supply all space settings fields and the current revision")
	}
	return nil
}

func (h *Handler) ProjectSettings(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	settings, err := h.service.ProjectSettings(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, settings)
}

func (h *Handler) UpdateProjectSettings(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.UpdateProjectSettingsInput](h, ctx, h.hooks.JSONBodyLimit, h.validateProjectSettingsJSON)
	if !ok {
		return nil
	}
	settings, err := h.service.UpdateProjectSettings(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, settings)
}

func (h *Handler) validateProjectSettingsJSON(raw []byte) error {
	required := [...]string{"name", "expectedName"}
	count := 0
	if err := h.hooks.ValidateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
		if !slices.Contains(required[:], name) {
			return errors.New("unknown project settings field")
		}
		count++
		return nil
	}); err != nil {
		return err
	}
	if count != len(required) {
		return errors.New("supply all project settings fields and the expected current name")
	}
	return nil
}
