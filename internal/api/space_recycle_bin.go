package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) spaceLifecycle(ctx kratoshttp.Context, actor store.Principal) error {
	entry, err := s.storage.SpaceLifecycle(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) spaceRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.SpaceRecycleBin(ctx, actor, query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.SpaceRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) recycleSpace(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.DeleteSpaceInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "revision", "confirmName")
	})
	if !ok {
		return nil
	}
	entry, err := s.storage.DeleteSpace(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) restoreSpaceFromRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readRecycleBinRestoreRevision(ctx, "space lifecycle")
	if !ok {
		return nil
	}
	entry, err := s.storage.RestoreSpaceFromRecycleBin(ctx, actor, ctx.Vars().Get("spaceId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}
