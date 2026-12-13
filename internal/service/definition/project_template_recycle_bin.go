package definition

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (h *Handler) TemplateRecycleBin(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	query, ok := h.hooks.ReadRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := h.service.TemplateRecycleBin(ctx, actor, query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []definitionbiz.TemplateRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) DeleteTemplate(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	revision, ok := h.hooks.ReadLifecycleDeleteRevision(ctx, "template")
	if !ok {
		return nil
	}
	entry, err := h.service.DeleteTemplate(ctx, actor, ctx.Vars().Get("templateId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *Handler) RestoreTemplateFromRecycleBin(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	revision, ok := h.hooks.ReadRecycleBinRestoreRevision(ctx, "template lifecycle")
	if !ok {
		return nil
	}
	entry, err := h.service.RestoreTemplateFromRecycleBin(ctx, actor, ctx.Vars().Get("templateId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}
