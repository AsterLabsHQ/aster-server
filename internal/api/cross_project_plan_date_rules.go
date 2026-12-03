package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listCrossProjectPlanDateRules(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !store.ValidWorkItemID(rootID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	paging, ok := readCrossProjectPlanPage(ctx)
	if !ok {
		return nil
	}
	query := store.CrossProjectPlanDateRuleQuery{Limit: paging.Limit, Cursor: paging.Cursor}
	result, err := s.storage.ListCrossProjectPlanDateRules(ctx, actor, projectID, rootID, query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) updateCrossProjectPlanDateRule(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !store.ValidWorkItemID(rootID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[store.UpdateCrossProjectPlanDateRuleInput](ctx, maxJSONBody, validateCrossProjectPlanDateRuleJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.UpdateCrossProjectPlanDateRule(ctx, actor, projectID, rootID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) applyRecordPlanCrossProjectDateRulePresets(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !store.ValidWorkItemID(rootID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[store.ApplyRecordPlanCrossProjectDateRulePresetsInput](ctx, maxJSONBody, validateApplyRecordPlanCrossProjectDateRulePresetsJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.ApplyRecordPlanCrossProjectDateRulePresets(ctx, actor, projectID, rootID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) applyRecordPlanPendingDateRules(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !store.ValidWorkItemID(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	type pendingDateRuleInput struct {
		Revision store.PendingDateRuleRevision `json:"revision"`
	}
	input, ok := readJSONWithValidator[pendingDateRuleInput](ctx, maxJSONBody, func(raw []byte) error {
		if err := validateObjectProperties(raw, "revision"); err != nil {
			return err
		}
		var input pendingDateRuleInput
		if err := json.Unmarshal(raw, &input); err != nil {
			return err
		}
		if !input.Revision.Valid() {
			return errors.New("a valid pending date rule revision is required")
		}
		return nil
	})
	if !ok {
		return nil
	}
	if err := s.storage.ApplyRecordPlanPendingDateRules(ctx, actor, projectID, recordID, input.Revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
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
	var input store.ApplyRecordPlanCrossProjectDateRulePresetsInput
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
	if err := validateRecordPlanArray(fields["bindings"], 16, func(raw json.RawMessage) error {
		return validateObjectProperties(raw, "key", "projectId", "rootRecordId", "activityId", "revision")
	}); err != nil {
		return err
	}
	for _, plan := range input.Plans {
		if !validIdentifier(plan.ProjectID) || !store.ValidWorkItemID(plan.RecordID) {
			return errors.New("valid plan root identifiers are required")
		}
	}
	return validateRecordPlanArray(fields["plans"], 8, func(raw json.RawMessage) error {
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
	var input store.UpdateCrossProjectPlanDateRuleInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if err := validateCrossProjectScheduleActivity(input.Source); err != nil {
		return err
	}
	if !input.Revision.Valid() || !validPlanActivityID(input.TargetID) {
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
		if !validIdentifier(plan.ProjectID) || !store.ValidWorkItemID(plan.RecordID) {
			return errors.New("valid plan root identifiers are required")
		}
	}
	return validateRecordPlanArray(fields["plans"], 8, func(raw json.RawMessage) error {
		return validateObjectProperties(raw, "projectId", "recordId")
	})
}
