package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) projectLifecycle(ctx kratoshttp.Context, actor store.Principal) error {
	entry, err := s.storage.ProjectLifecycle(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) projectRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.ProjectRecycleBin(ctx, actor, query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.ProjectRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) deleteProject(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readLifecycleDeleteRevision(ctx, "project")
	if !ok {
		return nil
	}
	entry, err := s.storage.DeleteProject(ctx, actor, ctx.Vars().Get("projectId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) restoreProjectFromRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readRecycleBinRestoreRevision(ctx, "project lifecycle")
	if !ok {
		return nil
	}
	entry, err := s.storage.RestoreProjectFromRecycleBin(ctx, actor, ctx.Vars().Get("projectId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}
