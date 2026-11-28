package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) templateRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.TemplateRecycleBin(ctx, actor, query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.TemplateRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) deleteTemplate(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readLifecycleDeleteRevision(ctx, "template")
	if !ok {
		return nil
	}
	entry, err := s.storage.DeleteTemplate(ctx, actor, ctx.Vars().Get("templateId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) restoreTemplateFromRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readRecycleBinRestoreRevision(ctx, "template lifecycle")
	if !ok {
		return nil
	}
	entry, err := s.storage.RestoreTemplateFromRecycleBin(ctx, actor, ctx.Vars().Get("templateId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}
