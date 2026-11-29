package api

import (
	"net/http"
	"net/url"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listRecordLinkCandidates(ctx kratoshttp.Context, actor store.Principal) error {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, entries := range values {
		switch key {
		case "viewId", "sourceId", "search", "adjustable":
			if len(entries) != 1 {
				return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply one value for "+key)
			}
		case "cursor", "limit":
		default:
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown link candidate query parameter")
		}
	}
	if !values.Has("viewId") || !validViewSourceQuery(values) {
		return writeError(ctx, http.StatusBadRequest, "invalid_record_link_candidate_query", "supply a valid viewId and sourceId")
	}
	adjustable, ok := readAdjustableLinkCandidateQuery(ctx, values)
	if !ok {
		return nil
	}
	pagination, ok := readRecordPageValues(ctx, values, 4096)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.ListRecordLinkCandidates(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), store.RecordLinkCandidateQuery{
		ViewID: values.Get("viewId"), SourceID: values.Get("sourceId"), Search: values.Get("search"), Adjustable: adjustable,
		Limit: pagination.Limit, Cursor: pagination.Cursor,
	})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func readAdjustableLinkCandidateQuery(ctx kratoshttp.Context, values url.Values) (bool, bool) {
	if !values.Has("adjustable") || values.Get("adjustable") == "false" {
		return false, true
	}
	if values.Get("adjustable") != "true" || !values.Has("viewId") {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "adjustable must be a boolean and requires a configured view")
		return false, false
	}
	if strings.TrimSpace(values.Get("search")) == "" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_search", "supply a search term to find adjustable candidates")
		return false, false
	}
	return true, true
}
