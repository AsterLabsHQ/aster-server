package workitem

import (
	"net/http"
	"net/url"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) ListRecordLinkCandidates(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, entries := range values {
		switch key {
		case "viewId", "sourceId", "search", "adjustable":
			if len(entries) != 1 {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply one value for "+key)
			}
		case "cursor", "limit":
		default:
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown link candidate query parameter")
		}
	}
	if !values.Has("viewId") || !h.validViewSourceQuery(values) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_link_candidate_query", "supply a valid viewId and sourceId")
	}
	adjustable, ok := h.readAdjustableLinkCandidateQuery(ctx, values)
	if !ok {
		return nil
	}
	pagination, ok := h.hooks.ReadRecordPageValues(ctx, values, 4096)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	page, err := h.service.ListRecordLinkCandidates(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), workitembiz.RecordLinkCandidateQuery{
		ViewID: values.Get("viewId"), SourceID: values.Get("sourceId"), Search: values.Get("search"), Adjustable: adjustable,
		Limit: pagination.Limit, Cursor: pagination.Cursor,
	})
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) readAdjustableLinkCandidateQuery(ctx kratoshttp.Context, values url.Values) (bool, bool) {
	if !values.Has("adjustable") || values.Get("adjustable") == "false" {
		return false, true
	}
	if values.Get("adjustable") != "true" || !values.Has("viewId") {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "adjustable must be a boolean and requires a configured view")
		return false, false
	}
	if strings.TrimSpace(values.Get("search")) == "" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_search", "supply a search term to find adjustable candidates")
		return false, false
	}
	return true, true
}
