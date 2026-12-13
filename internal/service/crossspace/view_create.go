package crossspace

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

func (h *Handler) listCrossSpaceRelatedViewCreateOptions(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	query, input, ok := h.crossSpaceRecordQuery(ctx, false)
	if !ok {
		return nil
	}
	if !query.Has("viewId") || !h.hooks.ValidViewSource(query) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId and sourceId")
	}
	vars := ctx.Vars()
	result, err := h.service.ListCrossSpaceRelatedViewCreateOptions(ctx, subject, requestID, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (v JSONValidation) ValidateCreateRecordCrossSpaceViewJSON(raw json.RawMessage) error {
	if err := v.ObjectProperties(raw, "anchorProjectId", "anchorRecordId", "viewId", "sourceId", "snapshot",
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
