package definition

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (h *Handler) SpaceUserGroups(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	directory, err := h.service.SpaceUserGroups(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, directory)
}

func (h *Handler) SpaceUserGroup(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	vars := ctx.Vars()
	group, err := h.service.SpaceUserGroup(ctx, actor, vars.Get("spaceId"), vars.Get("groupId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, group)
}

func (h *Handler) CreateSpaceUserGroup(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := h.hooks.ReadPermissionGroupCreate(ctx)
	if !ok {
		return nil
	}
	group, err := h.service.CreateSpaceUserGroup(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, group)
}

func (h *Handler) UpdateSpaceUserGroup(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := h.hooks.ReadPermissionGroupUpdate(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	group, err := h.service.UpdateSpaceUserGroup(ctx, actor, vars.Get("spaceId"), vars.Get("groupId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, group)
}

func (h *Handler) SpacePermissionGroups(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.SpacePermissionGroups(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}
