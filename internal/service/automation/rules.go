package automation

import (
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) listAutomationRules(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	projectID := ctx.Vars().Get("projectId")
	items, err := h.service.ListAutomationRules(ctx, subject, requestID, projectID)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []automationmodel.AutomationRule `json:"items"`
	}{Items: items})
}

func (h *Handler) getAutomationRule(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	vars := ctx.Vars()
	result, err := h.service.GetAutomationRule(ctx, subject, requestID, vars.Get("projectId"), vars.Get("ruleId"))
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) getAutomationRuleRevision(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	vars := ctx.Vars()
	revision, err := strconv.ParseInt(vars.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive rule revision")
	}
	result, err := h.service.GetAutomationRuleRevision(ctx, subject, requestID, vars.Get("projectId"), vars.Get("ruleId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) putAutomationRule(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	var input struct {
		automationmodel.AutomationRuleInput
		Enabled *bool `json:"enabled"`
	}
	if !h.hooks.ReadRuleJSON(ctx, &input, h.authoring.rule) {
		return nil
	}
	if input.Enabled == nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_automation_definition", "specify whether the rule is enabled")
	}
	input.AutomationRuleInput.Enabled = *input.Enabled
	vars := ctx.Vars()
	result, err := h.service.PutAutomationRule(ctx, subject, requestID, vars.Get("projectId"), vars.Get("ruleId"), input.AutomationRuleInput)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) deleteAutomationRule(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	revision, ok := h.hooks.ReadDeleteRevision(ctx, "automation rule")
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	if err := h.service.DeleteAutomationRule(ctx, subject, requestID, vars.Get("projectId"), vars.Get("ruleId"), revision); err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) pauseAutomationRule(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	var input struct {
		ExpectedRevision int64 `json:"expectedRevision"`
	}
	if !h.hooks.ReadJSON(ctx, &input, h.hooks.ValidateObject) {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.PauseAutomationRule(ctx, subject, requestID, vars.Get("projectId"), vars.Get("ruleId"), input.ExpectedRevision)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) previewAutomationRule(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	var input struct {
		automationmodel.AutomationPreviewInput
		EventID  *string `json:"eventId"`
		RecordID *string `json:"recordId"`
		NodeID   *string `json:"nodeId"`
	}
	if !h.hooks.ReadJSON(ctx, &input, func(raw []byte) error {
		return h.authoring.ValidateObjectProperties(raw, "eventId", "recordId", "nodeId", "expectedRevision")
	}) {
		return nil
	}
	if input.EventID != nil && input.RecordID != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_automation_preview_selector", "supply either an event identifier or a work item identifier")
	}
	if input.NodeID != nil {
		if input.RecordID == nil {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_automation_preview_selector", "supply a work item identifier with the node identifier")
		}
		if !automationmodel.ValidIdentifier(*input.NodeID) {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_node_id", "supply a valid node identifier")
		}
		input.AutomationPreviewInput.NodeID = *input.NodeID
	}
	if input.EventID != nil {
		if *input.EventID == "" {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_event_id", "supply a valid event identifier")
		}
		input.AutomationPreviewInput.EventID = *input.EventID
	}
	if input.RecordID != nil {
		if *input.RecordID == "" {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_id", "supply a valid work item identifier")
		}
		input.AutomationPreviewInput.RecordID = *input.RecordID
	}
	vars := ctx.Vars()
	result, err := h.service.PreviewAutomationRule(ctx, subject, requestID, vars.Get("projectId"), vars.Get("ruleId"), input.AutomationPreviewInput)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) listAutomationRuns(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := h.hooks.ReadPage(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := h.service.ListAutomationRuns(ctx, subject, requestID, vars.Get("projectId"), vars.Get("ruleId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) previewAutomationCollection(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	query, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	var expectedRevision *int64
	if revisions := query["expectedRevision"]; len(revisions) != 0 {
		revision, err := strconv.ParseInt(revisions[0], 10, 64)
		if len(revisions) != 1 || err != nil || revision < 1 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply one positive expected rule revision")
		}
		expectedRevision = &revision
	}
	vars := ctx.Vars()
	result, err := h.service.PreviewAutomationCollection(ctx, subject, requestID, vars.Get("projectId"), vars.Get("ruleId"), expectedRevision)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) listAutomationCollectionBatches(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := h.hooks.ReadPage(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := h.service.ListAutomationCollectionBatches(ctx, subject, requestID, vars.Get("projectId"), vars.Get("ruleId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}
