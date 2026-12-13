package workitem

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func (h *Handler) LocalRelatedViewCreateOptions(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "local related view creation options accept no query parameters")
	}
	vars := ctx.Vars()
	viewID, sourceID := vars.Get("viewId"), vars.Get("viewSourceId")
	if !h.hooks.ValidIdentifier(viewID) || !h.hooks.ValidIdentifier(sourceID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_link_view", "supply a valid view and source")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	options, err := h.service.LocalRelatedViewCreateOptions(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), viewID, sourceID)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, options)
}
