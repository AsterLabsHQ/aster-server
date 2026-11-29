package api

import (
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) readRecordRelatedView(ctx kratoshttp.Context, actor store.Principal) error {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key := range values {
		if key != "limit" && key != "cursor" {
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown detail related view query parameter")
		}
	}
	vars := ctx.Vars()
	if !validIdentifier(vars.Get("viewId")) {
		return writeError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId")
	}
	input, ok := readRecordPageValues(ctx, values, 2048)
	if !ok {
		return nil
	}
	page, err := s.storage.ReadRecordRelatedView(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}
