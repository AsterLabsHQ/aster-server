package api

import (
	"net/http"
	"net/url"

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
		case "viewId", "sourceId", "search":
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
	pagination, ok := readRecordPageValues(ctx, values, 4096)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.ListRecordLinkCandidates(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), store.RecordLinkCandidateQuery{
		ViewID: values.Get("viewId"), SourceID: values.Get("sourceId"), Search: values.Get("search"), Limit: pagination.Limit, Cursor: pagination.Cursor,
	})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}
