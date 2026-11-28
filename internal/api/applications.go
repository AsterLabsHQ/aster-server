package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) applications(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.Applications(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.Application{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.Application]{Items: items})
}

func (s service) createApplication(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[store.CreateApplicationInput](ctx)
	if !ok {
		return nil
	}
	application, err := s.storage.CreateApplication(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, application)
}

func (s service) applicationInstallations(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.ApplicationInstallations(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.ApplicationInstallation{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.ApplicationInstallation]{Items: items})
}

func (s service) installApplication(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[store.InstallApplicationInput](ctx)
	if !ok {
		return nil
	}
	if !validIdentifier(input.ApplicationID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply an application identifier")
	}
	credential, err := s.storage.InstallApplication(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Pragma", "no-cache")
	return ctx.JSON(http.StatusCreated, credential)
}

func (s service) rotateApplicationSecret(ctx kratoshttp.Context, actor store.Principal) error {
	credential, err := s.storage.RotateApplicationSecret(ctx, actor, ctx.Vars().Get("installationId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Pragma", "no-cache")
	return ctx.JSON(http.StatusOK, credential)
}

func (s service) uninstallApplication(ctx kratoshttp.Context, actor store.Principal) error {
	if err := s.storage.UninstallApplication(ctx, actor, ctx.Vars().Get("installationId")); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) applicationProjectGrants(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.ApplicationProjectGrants(ctx, actor, ctx.Vars().Get("installationId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.ApplicationProjectGrant{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.ApplicationProjectGrant]{Items: items})
}

func (s service) setApplicationProjectGrant(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[struct {
		Role string `json:"role"`
	}](ctx)
	if !ok {
		return nil
	}
	if input.Role != "viewer" && input.Role != "editor" {
		return writeError(ctx, http.StatusBadRequest, "invalid_application_project_role", "select viewer or editor")
	}
	vars := ctx.Vars()
	grant, err := s.storage.SetApplicationProjectGrant(ctx, actor, vars.Get("installationId"), vars.Get("projectId"), input.Role)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, grant)
}

func (s service) removeApplicationProjectGrant(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	if err := s.storage.RemoveApplicationProjectGrant(ctx, actor, vars.Get("installationId"), vars.Get("projectId")); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
