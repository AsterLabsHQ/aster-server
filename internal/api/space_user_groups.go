package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	identityapi "ones.local/backend/internal/api/identity"
	"ones.local/backend/internal/store"
)

func (s service) spaceUserGroups(ctx kratoshttp.Context, actor store.Principal) error {
	directory, err := s.storage.SpaceUserGroups(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, directory)
}

func (s service) spaceUserGroup(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	group, err := s.storage.SpaceUserGroup(ctx, actor, vars.Get("spaceId"), vars.Get("groupId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, group)
}

func (s service) createSpaceUserGroup(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := identityapi.ReadPermissionGroupCreate(ctx, readPermissionGroupJSON, writeError)
	if !ok {
		return nil
	}
	group, err := s.storage.CreateSpaceUserGroup(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, group)
}

func (s service) updateSpaceUserGroup(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := identityapi.ReadPermissionGroupUpdate(ctx, readPermissionGroupJSON, writeError)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	group, err := s.storage.UpdateSpaceUserGroup(ctx, actor, vars.Get("spaceId"), vars.Get("groupId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, group)
}
