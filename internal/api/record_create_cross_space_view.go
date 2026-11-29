package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listCrossSpaceRelatedViewCreateOptions(ctx kratoshttp.Context, actor store.Principal) error {
	query, input, ok := crossSpaceRecordQuery(ctx, false)
	if !ok {
		return nil
	}
	if !query.Has("viewId") || !validViewSourceQuery(query) {
		return writeError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId and sourceId")
	}
	vars := ctx.Vars()
	result, err := s.storage.ListCrossSpaceRelatedViewCreateOptions(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateCreateRecordCrossSpaceViewJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "anchorProjectId", "anchorRecordId", "viewId", "sourceId", "snapshot",
		"expectedConfigRevision", "expectedCrossSpaceFieldBindingsRevision", "expectedRelationRevision"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if len(fields) != 8 {
		return errors.New("cross-space view creation requires an anchor and all view guards")
	}
	return nil
}
