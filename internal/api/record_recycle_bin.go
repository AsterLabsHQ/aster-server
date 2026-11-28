package api

import (
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) deleteRecord(ctx kratoshttp.Context, actor store.Principal) error {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current work item revision")
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive work item revision")
	}
	if requestHasBody(ctx.Request()) {
		return writeError(ctx, http.StatusBadRequest, "unexpected_request_body", "deleting a work item takes no request body")
	}
	vars := ctx.Vars()
	if err := s.storage.DeleteRecord(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) recordRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.RecordRecycleBin(ctx, actor, ctx.Vars().Get("projectId"), query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.RecordRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) restoreRecordFromRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readRecycleBinRestoreRevision(ctx, "work item")
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	entry, err := s.storage.RestoreRecordFromRecycleBin(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}
