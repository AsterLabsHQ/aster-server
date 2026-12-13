package definition

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

const maxBusinessLineDirectoryJSONBody = 2 << 20

func (h *Handler) SpaceBusinessLines(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	id := ctx.Vars().Get("spaceId")
	result, err := h.service.SpaceBusinessLines(ctx, actor, id)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) ReplaceSpaceBusinessLines(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	var input definitionbiz.ReplaceBusinessLineDirectoryInput
	if !h.hooks.ReadJSON(ctx, maxBusinessLineDirectoryJSONBody, h.validateBusinessLineDirectoryJSON, &input) {
		return nil
	}
	id := ctx.Vars().Get("spaceId")
	result, err := h.service.ReplaceSpaceBusinessLines(ctx, actor, id, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) ProjectBusinessLines(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	id := ctx.Vars().Get("projectId")
	result, err := h.service.ProjectBusinessLines(ctx, actor, id)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateBusinessLineDirectoryJSON(raw []byte) error {
	if err := h.hooks.ValidateObjectProperties(raw, "revision", "items"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if !h.hooks.NonnegativeJSONRevision(fields["revision"]) {
		return errors.New("supply a nonnegative directory revision")
	}
	var items []json.RawMessage
	if json.Unmarshal(fields["items"], &items) != nil || items == nil || len(items) > 2000 {
		return errors.New("supply an array of up to 2000 business lines")
	}
	for _, item := range items {
		if err := h.validateBusinessLineJSON(item); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) validateBusinessLineJSON(raw json.RawMessage) error {
	if err := h.hooks.ValidateObjectProperties(raw, "id", "name", "parentId", "routingKey", "position", "active"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields["id"] == nil || fields["name"] == nil || fields["active"] == nil {
		return errors.New("id, name, and active are required for each business line")
	}
	if rawParent := fields["parentId"]; rawParent != nil {
		var parentID string
		if json.Unmarshal(rawParent, &parentID) != nil || !h.hooks.ValidIdentifier(parentID) {
			return errors.New("invalid parent business line identifier")
		}
	}
	if rawRoutingKey := fields["routingKey"]; rawRoutingKey != nil {
		var routingKey string
		if json.Unmarshal(rawRoutingKey, &routingKey) != nil || !h.hooks.ValidIdentifier(routingKey) {
			return errors.New("invalid business line routing key")
		}
	}
	var position int
	if json.Unmarshal(fields["position"], &position) != nil || position < 0 || position > 1000000 {
		return errors.New("supply a business line position from 0 to 1000000")
	}
	return nil
}
