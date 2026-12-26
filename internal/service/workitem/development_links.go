package workitem

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func (h *Handler) DevelopmentLinks(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	links, err := h.service.DevelopmentLinks(ctx, actor, vars.Get("projectId"), vars.Get("recordId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []workitembiz.DevelopmentLink `json:"items"`
	}{Items: links})
}

func (h *Handler) ReportDevelopmentLink(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.DevelopmentLinkInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "kind", "url", "title", "state", "displayCodes", "recordIds")
	})
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	report, err := h.service.ReportDevelopmentLink(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, report)
}

func (h *Handler) DeleteDevelopmentLink(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	linkID := vars.Get("linkId")
	if !workitembiz.ValidWorkItemID(linkID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "请选择有效的开发链接标识")
	}
	if err := h.service.DeleteDevelopmentLink(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), linkID); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
