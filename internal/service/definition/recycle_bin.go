package definition

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (h *Handler) SpaceLifecycle(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	entry, err := h.service.SpaceLifecycle(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *Handler) SpaceRecycleBin(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	query, ok := h.hooks.ReadRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := h.service.SpaceRecycleBin(ctx, actor, query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []definitionbiz.SpaceRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) RecycleSpace(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.DeleteSpaceInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "confirmName")
	})
	if !ok {
		return nil
	}
	entry, err := h.service.DeleteSpace(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *Handler) RestoreSpaceFromRecycleBin(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	revision, ok := h.hooks.ReadRecycleBinRestoreRevision(ctx, "space lifecycle")
	if !ok {
		return nil
	}
	entry, err := h.service.RestoreSpaceFromRecycleBin(ctx, actor, ctx.Vars().Get("spaceId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *Handler) ProjectLifecycle(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	entry, err := h.service.ProjectLifecycle(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *Handler) ProjectRecycleBin(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	query, ok := h.hooks.ReadRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := h.service.ProjectRecycleBin(ctx, actor, query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []definitionbiz.ProjectRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) DeleteProject(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	revision, ok := h.hooks.ReadLifecycleDeleteRevision(ctx, "project")
	if !ok {
		return nil
	}
	entry, err := h.service.DeleteProject(ctx, actor, ctx.Vars().Get("projectId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *Handler) RestoreProjectFromRecycleBin(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	revision, ok := h.hooks.ReadRecycleBinRestoreRevision(ctx, "project lifecycle")
	if !ok {
		return nil
	}
	entry, err := h.service.RestoreProjectFromRecycleBin(ctx, actor, ctx.Vars().Get("projectId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}
