package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) trimRecordReviewElement(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.TrimRecordReviewElementInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "revision", "attempt", "deliverableId")
	})
	if !ok {
		return nil
	}
	if !input.Revision.Valid() || input.Attempt < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_review_element_action", "supply a review operation revision and a positive node attempt")
	}
	if !store.ValidWorkItemID(input.DeliverableID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_review_element_record", "supply the deliverable work item ID")
	}
	vars := ctx.Vars()
	result, err := s.storage.TrimRecordReviewElement(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) addRecordReviewElement(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.AddRecordReviewElementInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "revision", "attempt", "elementKey")
	})
	if !ok {
		return nil
	}
	if !input.Revision.Valid() || input.Attempt < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_review_element_action", "supply a review operation revision and a positive node attempt")
	}
	if !validIdentifier(input.ElementKey) {
		return writeError(ctx, http.StatusBadRequest, "invalid_review_element_key", "supply the library element key")
	}
	vars := ctx.Vars()
	result, err := s.storage.AddRecordReviewElement(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
