package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) localRelatedViewCreateOptions(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "local related view creation options accept no query parameters")
	}
	vars := ctx.Vars()
	viewID, sourceID := vars.Get("viewId"), vars.Get("viewSourceId")
	if !validIdentifier(viewID) || !validIdentifier(sourceID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_record_link_view", "supply a valid view and source")
	}
	options, err := s.storage.LocalRelatedViewCreateOptions(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), viewID, sourceID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, options)
}
