package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listProjectAutomationTemplates(ctx kratoshttp.Context, actor store.Principal) error {
	result, err := s.storage.ListProjectAutomationTemplates(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) listProjectAutomationExecutors(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.ListProjectAutomationExecutors(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []store.ProjectAutomationExecutor `json:"items"`
	}{Items: items})
}

func (s service) activateProjectAutomationTemplate(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ActivateProjectAutomationTemplateInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "expectedConfigRevision", "installationId")
	})
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.ActivateProjectAutomationTemplate(ctx, actor, vars.Get("projectId"), vars.Get("presetId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
