package review

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
)

func (h *Handler) trimRecordReviewElement(ctx kratoshttp.Context, actor reviewbiz.Actor) error {
	input, ok := readJSON[reviewbiz.TrimRecordReviewElementInput](h, ctx, maxJSONBody, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "attempt", "deliverableId")
	})
	if !ok {
		return nil
	}
	if !input.Revision.Valid() || input.Attempt < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_review_element_action", "supply a review operation revision and a positive node attempt")
	}
	if !h.hooks.ValidWorkItemID(input.DeliverableID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_review_element_record", "supply the deliverable work item ID")
	}
	vars := ctx.Vars()
	result, err := h.service.TrimRecordReviewElement(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) addRecordReviewElement(ctx kratoshttp.Context, actor reviewbiz.Actor) error {
	input, ok := readJSON[reviewbiz.AddRecordReviewElementInput](h, ctx, maxJSONBody, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "attempt", "elementKey")
	})
	if !ok {
		return nil
	}
	if !input.Revision.Valid() || input.Attempt < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_review_element_action", "supply a review operation revision and a positive node attempt")
	}
	if !h.hooks.ValidIdentifier(input.ElementKey) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_review_element_key", "supply the library element key")
	}
	vars := ctx.Vars()
	result, err := h.service.AddRecordReviewElement(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
