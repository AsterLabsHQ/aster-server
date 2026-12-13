package definition

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (h *Handler) WorkItemTypeReuses(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.WorkItemTypeReuses(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, items)
}

func (h *Handler) IncomingWorkItemTypeReuses(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.IncomingWorkItemTypeReuses(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, items)
}

func (h *Handler) CreateWorkItemTypeReuse(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.CreateWorkItemTypeReuseInput](h, ctx, h.hooks.JSONBodyLimit, h.validateWorkItemTypeReuseJSON)
	if !ok {
		return nil
	}
	item, err := h.service.CreateWorkItemTypeReuse(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, item)
}

func (h *Handler) validateWorkItemTypeReuseJSON(raw []byte) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "sourceProjectId", "sourceTemplateId", "sourceTypeId":
			return nil
		case "groupMappings":
			return h.hooks.ValidateObjectMembers(value, false, nil)
		default:
			return errors.New("unknown work item type reuse property")
		}
	})
}

func (h *Handler) ApproveWorkItemTypeReuse(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	item, err := h.service.ApproveWorkItemTypeReuse(ctx, actor, ctx.Vars().Get("projectId"), ctx.Vars().Get("reuseId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (h *Handler) DetachWorkItemTypeReuse(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	item, err := h.service.DetachWorkItemTypeReuse(ctx, actor, ctx.Vars().Get("projectId"), ctx.Vars().Get("reuseId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}
