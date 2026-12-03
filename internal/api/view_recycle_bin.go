package api

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) viewRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.ViewRecycleBin(ctx, actor, ctx.Vars().Get("projectId"), query)
	return s.writeViewRecycleBinPage(ctx, actor, page, err)
}

func (s service) panoramaViewRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.PanoramaViewRecycleBin(ctx, actor, ctx.Vars().Get("spaceId"), query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.PanoramaViewRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) writeViewRecycleBinPage(ctx kratoshttp.Context, actor store.Principal, page store.ViewRecycleBinPage, err error) error {
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.ViewRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func readRecycleBinPage(ctx kratoshttp.Context) (store.RecordPageQuery, bool) {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
		return store.RecordPageQuery{}, false
	}
	for key := range values {
		if key != "limit" && key != "cursor" {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown recycle bin query parameter")
			return store.RecordPageQuery{}, false
		}
	}
	return readRecordPageValues(ctx, values, 512)
}

func (s service) restoreViewFromRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[struct {
		Revision *store.ProjectViewLifecycleRevision `json:"revision"`
	}](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "revision")
	})
	if !ok {
		return nil
	}
	if input.Revision == nil {
		writeJSONError(ctx, errors.New("revision is required"))
		return nil
	}
	if !store.ValidProjectViewLifecycleRevision(*input.Revision) {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current deleted view revision")
	}
	vars := ctx.Vars()
	entry, err := s.storage.RestoreViewFromRecycleBin(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), *input.Revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) restorePanoramaViewFromRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[struct {
		Revision *store.PanoramaRecycleRevision `json:"revision"`
	}](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "revision")
	})
	if !ok {
		return nil
	}
	if input.Revision == nil {
		writeJSONError(ctx, errors.New("revision is required"))
		return nil
	}
	if !store.ValidPanoramaRecycleRevision(*input.Revision) {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current deleted view revision")
	}
	vars := ctx.Vars()
	entry, err := s.storage.RestorePanoramaViewFromRecycleBin(ctx, actor, vars.Get("spaceId"), vars.Get("viewId"), *input.Revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func readRecycleBinRestoreRevision(ctx kratoshttp.Context, resource string) (int64, bool) {
	input, ok := readJSONWithValidator[struct {
		Revision *int64 `json:"revision"`
	}](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "revision")
	})
	if !ok {
		return 0, false
	}
	if input.Revision == nil {
		writeJSONError(ctx, errors.New("revision is required"))
		return 0, false
	}
	if *input.Revision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current deleted "+resource+" revision")
		return 0, false
	}
	return *input.Revision, true
}

func readLifecycleDeleteRevision(ctx kratoshttp.Context, resource string) (int64, bool) {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil || len(values) != 1 || len(values["revision"]) != 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current "+resource+" lifecycle revision")
		return 0, false
	}
	revision, err := strconv.ParseInt(values.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "invalid "+resource+" lifecycle revision")
		return 0, false
	}
	if requestHasBody(ctx.Request()) {
		_ = writeError(ctx, http.StatusBadRequest, "unexpected_request_body", "deleting a "+resource+" takes no request body")
		return 0, false
	}
	return revision, true
}
