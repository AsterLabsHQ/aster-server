package identity

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/kernel/authz"
)

func (h *Handler) tenantProfile(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	profile, err := h.service.TenantProfile(ctx, actor)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, profile)
}
