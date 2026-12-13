package automation

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

func (h *Handler) listProjectAutomationTemplates(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	result, err := h.service.ListProjectAutomationTemplates(ctx, subject, requestID, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) listProjectAutomationExecutors(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	items, err := h.service.ListProjectAutomationExecutors(ctx, subject, requestID, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []automationmodel.ProjectAutomationExecutor `json:"items"`
	}{Items: items})
}

func (h *Handler) activateProjectAutomationTemplate(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	var input automationmodel.ActivateProjectAutomationTemplateInput
	if !h.hooks.ReadJSON(ctx, &input, func(raw []byte) error {
		return h.authoring.ValidateObjectProperties(raw, "expectedConfigRevision", "installationId")
	}) {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.ActivateProjectAutomationTemplate(ctx, subject, requestID, vars.Get("projectId"), vars.Get("presetId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
