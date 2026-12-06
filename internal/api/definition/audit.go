package definition

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	domain "ones.local/backend/internal/domain/definition"
)

func (h *Handler) SpaceAudit(ctx kratoshttp.Context, actor domain.Actor) error {
	input, ok := h.hooks.ReadSpaceAuditQuery(ctx)
	if !ok {
		return nil
	}
	page, err := h.service.SpaceAudit(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []domain.SpaceAuditEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) SpaceAuditEvent(ctx kratoshttp.Context, actor domain.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "configuration audit event detail takes no query parameters")
	}
	vars := ctx.Vars()
	event, err := h.service.SpaceAuditEvent(ctx, actor, vars.Get("spaceId"), vars.Get("eventId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, event)
}
