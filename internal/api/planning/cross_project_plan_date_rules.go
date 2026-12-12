package planning

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/planningcontract"
	domainplanning "ones.local/backend/internal/domain/planning"
)

func (h *Handler) listCrossProjectPlanDateRules(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !planningcontract.ValidWorkItemID(rootID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	paging, ok := h.readCrossProjectPlanPage(ctx)
	if !ok {
		return nil
	}
	if h.crossProjectPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("cross-project plan service not configured"))
	}
	query := domainplanning.CrossProjectPlanDateRuleQuery{Limit: paging.Limit, Cursor: paging.Cursor}
	result, err := h.crossProjectPlan.ListCrossProjectPlanDateRules(ctx, actor, projectID, rootID, query)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) updateCrossProjectPlanDateRule(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !planningcontract.ValidWorkItemID(rootID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input domainplanning.UpdateCrossProjectPlanDateRuleInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, validateCrossProjectPlanDateRuleJSON, &input) {
		return nil
	}
	if h.crossProjectPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("cross-project plan service not configured"))
	}
	result, err := h.crossProjectPlan.UpdateCrossProjectPlanDateRule(ctx, actor, projectID, rootID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) applyRecordPlanCrossProjectDateRulePresets(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !planningcontract.ValidWorkItemID(rootID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input domainplanning.ApplyRecordPlanCrossProjectDateRulePresetsInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, validateApplyRecordPlanCrossProjectDateRulePresetsJSON, &input) {
		return nil
	}
	if h.crossProjectPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("cross-project plan service not configured"))
	}
	result, err := h.crossProjectPlan.ApplyRecordPlanCrossProjectDateRulePresets(ctx, actor, projectID, rootID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) applyRecordPlanPendingDateRules(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !planningcontract.ValidWorkItemID(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	type pendingDateRuleInput struct {
		Revision domainplanning.PendingDateRuleRevision `json:"revision"`
	}
	var input pendingDateRuleInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, func(raw []byte) error {
		if err := validateObjectProperties(raw, "revision"); err != nil {
			return err
		}
		var parsed pendingDateRuleInput
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return err
		}
		if !parsed.Revision.Valid() {
			return errors.New("a valid pending date rule revision is required")
		}
		return nil
	}, &input) {
		return nil
	}
	if h.crossProjectPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("cross-project plan service not configured"))
	}
	if err := h.crossProjectPlan.ApplyRecordPlanPendingDateRules(ctx, actor, projectID, recordID, input.Revision); err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func validateCrossProjectScheduleActivity(endpoint planningcontract.CrossProjectPlanEndpoint) error {
	if !validIdentifier(endpoint.ProjectID) || !planningcontract.ValidWorkItemID(endpoint.RootRecordID) || !ValidPlanActivityID(endpoint.ActivityID) {
		return errors.New("valid cross-project activity endpoint is required")
	}
	return nil
}

func validateApplyRecordPlanCrossProjectDateRulePresetsJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "bindings", "plans"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var input domainplanning.ApplyRecordPlanCrossProjectDateRulePresetsInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if !input.Revision.Valid() || len(input.Bindings) == 0 || len(input.Plans) < 2 {
		return errors.New("supply a revision, at least one peer binding and at least two plan roots")
	}
	for _, binding := range input.Bindings {
		if !validIdentifier(binding.Key) || !binding.Revision.Valid() {
			return errors.New("peer bindings require a valid key and positive activity owner revision")
		}
		if err := validateCrossProjectScheduleActivity(binding.CrossProjectPlanEndpoint); err != nil {
			return err
		}
	}
	if err := ValidateRecordPlanArray(fields["bindings"], 16, func(raw json.RawMessage) error {
		return validateObjectProperties(raw, "key", "projectId", "rootRecordId", "activityId", "revision")
	}); err != nil {
		return err
	}
	for _, plan := range input.Plans {
		if !validIdentifier(plan.ProjectID) || !planningcontract.ValidWorkItemID(plan.RecordID) {
			return errors.New("valid plan root identifiers are required")
		}
	}
	return ValidateRecordPlanArray(fields["plans"], 8, func(raw json.RawMessage) error {
		return validateObjectProperties(raw, "projectId", "recordId")
	})
}

func validateCrossProjectPlanDateRuleJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "targetId", "source", "revision", "sourceDate", "targetDate", "offsetWorkdays", "remove", "plans"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if err := validateObjectProperties(fields["source"], "projectId", "rootRecordId", "activityId"); err != nil {
		return err
	}
	var input domainplanning.UpdateCrossProjectPlanDateRuleInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if err := validateCrossProjectScheduleActivity(input.Source); err != nil {
		return err
	}
	if !input.Revision.Valid() || !ValidPlanActivityID(input.TargetID) {
		return errors.New("target activity and revision are required")
	}
	if (input.SourceDate != "start" && input.SourceDate != "finish") || (input.TargetDate != "start" && input.TargetDate != "finish") {
		return errors.New("date rule endpoints must be start or finish")
	}
	if input.Remove {
		if fields["offsetWorkdays"] != nil || fields["plans"] != nil {
			return errors.New("date rule removal does not take an offset or plan scope")
		}
		return nil
	}
	if input.OffsetWorkdays == nil || *input.OffsetWorkdays < -366 || *input.OffsetWorkdays > 366 {
		return errors.New("an offset from -366 to 366 workdays is required")
	}
	if len(input.Plans) < 2 {
		return errors.New("at least two plan roots are required")
	}
	for _, plan := range input.Plans {
		if !validIdentifier(plan.ProjectID) || !planningcontract.ValidWorkItemID(plan.RecordID) {
			return errors.New("valid plan root identifiers are required")
		}
	}
	return ValidateRecordPlanArray(fields["plans"], 8, func(raw json.RawMessage) error {
		return validateObjectProperties(raw, "projectId", "recordId")
	})
}
