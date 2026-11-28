package api

import (
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func readRecordPage(ctx kratoshttp.Context) (store.RecordPageQuery, bool) {
	values, queryErr := url.ParseQuery(ctx.Request().URL.RawQuery)
	if queryErr != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
		return store.RecordPageQuery{}, false
	}
	return readRecordPageValues(ctx, values, 512)
}

func readRecordPageValues(ctx kratoshttp.Context, values url.Values, cursorLimit int) (store.RecordPageQuery, bool) {
	input := store.RecordPageQuery{Limit: 50, Cursor: values.Get("cursor")}
	if len(values["limit"]) > 1 || len(values["cursor"]) > 1 || len(input.Cursor) > cursorLimit {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a single limit and cursor")
		return input, false
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
			return input, false
		}
		input.Limit = limit
	}
	return input, true
}

func (s service) archivedRecords(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readRecordPage(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.ArchivedRecords(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.Record{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) setRecordArchived(archived bool) func(kratoshttp.Context, store.Principal) error {
	return func(ctx kratoshttp.Context, actor store.Principal) error {
		input, ok := readJSON[struct {
			Revision int64 `json:"revision"`
		}](ctx)
		if !ok {
			return nil
		}
		if input.Revision < 1 {
			return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current record revision")
		}
		vars := ctx.Vars()
		record, err := s.storage.SetRecordArchived(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input.Revision, archived)
		if err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		return ctx.JSON(http.StatusOK, record)
	}
}

func (s service) recordHistory(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readRecordPage(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.RecordHistory(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.RecordHistoryEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}
