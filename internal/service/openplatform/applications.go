package openplatform

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
)

func (h *Handler) applications(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	items, err := h.service.Applications(ctx, actor.Subject)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if items == nil {
		items = []openplatformbiz.Application{}
	}
	return ctx.JSON(http.StatusOK, itemList[openplatformbiz.Application]{Items: items})
}

func (h *Handler) createApplication(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	input, ok := readJSON[openplatformbiz.CreateApplicationInput](h, ctx)
	if !ok {
		return nil
	}
	application, err := h.service.CreateApplication(ctx, actor.Subject, requestID, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusCreated, application)
}

func (h *Handler) applicationInstallations(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	items, err := h.service.ApplicationInstallations(ctx, actor.Subject)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if items == nil {
		items = []openplatformbiz.ApplicationInstallation{}
	}
	return ctx.JSON(http.StatusOK, itemList[openplatformbiz.ApplicationInstallation]{Items: items})
}

func (h *Handler) installApplication(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	input, ok := readJSON[openplatformbiz.InstallApplicationInput](h, ctx)
	if !ok {
		return nil
	}
	if !h.hooks.ValidIdentifier(input.ApplicationID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply an application identifier")
	}
	credential, err := h.service.InstallApplication(ctx, actor.Subject, requestID, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	ctx.Response().Header().Set("Pragma", "no-cache")
	return ctx.JSON(http.StatusCreated, credential)
}

func (h *Handler) rotateApplicationSecret(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	credential, err := h.service.RotateApplicationSecret(ctx, actor.Subject, requestID, ctx.Vars().Get("installationId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	ctx.Response().Header().Set("Pragma", "no-cache")
	return ctx.JSON(http.StatusOK, credential)
}

func (h *Handler) uninstallApplication(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	if err := h.service.UninstallApplication(ctx, actor.Subject, requestID, ctx.Vars().Get("installationId")); err != nil {
		return h.handleError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) applicationProjectGrants(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	items, err := h.service.ApplicationProjectGrants(ctx, actor.Subject, ctx.Vars().Get("installationId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if items == nil {
		items = []openplatformbiz.ApplicationProjectGrant{}
	}
	return ctx.JSON(http.StatusOK, itemList[openplatformbiz.ApplicationProjectGrant]{Items: items})
}

func (h *Handler) setApplicationProjectGrant(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	body, ok := readJSON[struct {
		Role             string `json:"role"`
		AutomationAssign *bool  `json:"automationAssign"`
	}](h, ctx)
	if !ok {
		return nil
	}
	if body.Role == "" || body.AutomationAssign == nil {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_json", "expected one JSON object matching the operation schema")
	}
	input := openplatformbiz.SetApplicationProjectGrantInput{Role: body.Role, AutomationAssign: *body.AutomationAssign}
	vars := ctx.Vars()
	grant, err := h.service.PutApplicationProjectGrant(ctx, actor.Subject, requestID, vars.Get("installationId"), vars.Get("projectId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, grant)
}

func (h *Handler) removeApplicationProjectGrant(ctx kratoshttp.Context, actor openplatformbiz.EventActor, requestID string) error {
	vars := ctx.Vars()
	if err := h.service.RemoveApplicationProjectGrant(ctx, actor.Subject, requestID, vars.Get("installationId"), vars.Get("projectId")); err != nil {
		return h.handleError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
