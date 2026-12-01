package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listRecordPlanBaselines(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	list, err := s.storage.ListRecordPlanBaselines(ctx, actor, projectID, recordID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, list)
}

func (s service) recordPlanBaseline(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID, baselineID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("baselineId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) || !validIdentifier(baselineID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or baseline identifier")
	}
	baseline, err := s.storage.RecordPlanBaseline(ctx, actor, projectID, recordID, baselineID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, baseline)
}

func (s service) createRecordPlanBaseline(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[store.CreateRecordPlanBaselineInput](ctx, maxJSONBody, validateCreatePlanBaselineJSON)
	if !ok {
		return nil
	}
	summary, err := s.storage.CreateRecordPlanBaseline(ctx, actor, projectID, recordID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, summary)
}

func (s service) updateRecordPlanBaseline(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID, baselineID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("baselineId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) || !validIdentifier(baselineID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or baseline identifier")
	}
	input, ok := readJSONWithValidator[store.UpdateRecordPlanBaselineInput](ctx, maxJSONBody, validateUpdatePlanBaselineJSON)
	if !ok {
		return nil
	}
	summary, err := s.storage.UpdateRecordPlanBaseline(ctx, actor, projectID, recordID, baselineID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, summary)
}

func (s service) deleteRecordPlanBaseline(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID, baselineID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("baselineId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) || !validIdentifier(baselineID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or baseline identifier")
	}
	if err := s.storage.DeleteRecordPlanBaseline(ctx, actor, projectID, recordID, baselineID); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) batchCreateRecordPlanBaselines(ctx kratoshttp.Context, actor store.Principal) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSONWithValidator[store.BatchCreateRecordPlanBaselinesInput](ctx, maxJSONBody, validateBatchCreatePlanBaselinesJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.BatchCreateRecordPlanBaselines(ctx, actor, projectID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) compareRecordPlanBaselines(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[store.CompareRecordPlanBaselinesInput](ctx, maxJSONBody, validateComparePlanBaselinesJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.CompareRecordPlanBaselines(ctx, actor, projectID, recordID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateComparePlanBaselinesJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "baselineId", "targetBaselineId", "changedOnly", "minVarianceWorkdays", "rowKinds"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var baselineID string
	if json.Unmarshal(fields["baselineId"], &baselineID) != nil || !store.ValidWorkItemID(baselineID) {
		return errors.New("baselineId must be a valid UUIDv7")
	}
	if rawTarget, ok := fields["targetBaselineId"]; ok {
		var targetID string
		if json.Unmarshal(rawTarget, &targetID) != nil || !store.ValidWorkItemID(targetID) {
			return errors.New("targetBaselineId must be a valid UUIDv7")
		}
	}
	if rawChangedOnly, ok := fields["changedOnly"]; ok {
		var changedOnly *bool
		if json.Unmarshal(rawChangedOnly, &changedOnly) != nil || changedOnly == nil {
			return errors.New("changedOnly must be a boolean")
		}
	}
	if rawMin, ok := fields["minVarianceWorkdays"]; ok {
		var minVar *int
		if json.Unmarshal(rawMin, &minVar) != nil || minVar == nil || *minVar < 0 {
			return errors.New("minVarianceWorkdays must be a non-negative integer")
		}
	}
	if rawKinds, ok := fields["rowKinds"]; ok {
		var kinds []string
		if json.Unmarshal(rawKinds, &kinds) != nil || kinds == nil || len(kinds) > 4 {
			return errors.New("rowKinds must be a bounded string array")
		}
		for _, kind := range kinds {
			switch kind {
			case "work_item", "node", "task", "milestone":
			default:
				return errors.New("invalid row kind filter")
			}
		}
	}
	return nil
}

func validateDefinitionBaselinePolicyJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "enabled", "editorRoleIds"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var enabled *bool
	if json.Unmarshal(fields["enabled"], &enabled) != nil || enabled == nil {
		return errors.New("baseline policy requires a boolean enabled field")
	}
	if rawRoles, ok := fields["editorRoleIds"]; ok {
		var roles []string
		if json.Unmarshal(rawRoles, &roles) != nil || roles == nil || len(roles) > 80 {
			return errors.New("baseline editorRoleIds must be a bounded string array")
		}
		for _, id := range roles {
			if !validIdentifier(id) {
				return errors.New("invalid role identifier in baseline editorRoleIds")
			}
		}
	}
	return nil
}

func validateCreatePlanBaselineJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "name", "description"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var name *string
	if json.Unmarshal(fields["name"], &name) != nil || name == nil {
		return errors.New("plan baseline requires a name")
	}
	if rawDesc, ok := fields["description"]; ok {
		var desc *string
		if json.Unmarshal(rawDesc, &desc) != nil || desc == nil {
			return errors.New("plan baseline description must be a string")
		}
	}
	return nil
}

func validateUpdatePlanBaselineJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "name", "description"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if len(fields) == 0 {
		return errors.New("update plan baseline requires name or description")
	}
	if rawName, ok := fields["name"]; ok {
		var name *string
		if json.Unmarshal(rawName, &name) != nil || name == nil {
			return errors.New("plan baseline name must be a string")
		}
	}
	if rawDesc, ok := fields["description"]; ok {
		var desc *string
		if json.Unmarshal(rawDesc, &desc) != nil || desc == nil {
			return errors.New("plan baseline description must be a string")
		}
	}
	return nil
}

func validateBatchCreatePlanBaselinesJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "recordIds", "name", "description"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var ids []string
	if json.Unmarshal(fields["recordIds"], &ids) != nil || len(ids) == 0 || len(ids) > 50 {
		return errors.New("recordIds must contain 1 to 50 work item identifiers")
	}
	for _, id := range ids {
		if !store.ValidWorkItemID(id) {
			return errors.New("invalid work item identifier in recordIds")
		}
	}
	var name *string
	if json.Unmarshal(fields["name"], &name) != nil || name == nil {
		return errors.New("plan baseline requires a name")
	}
	if rawDesc, ok := fields["description"]; ok {
		var desc *string
		if json.Unmarshal(rawDesc, &desc) != nil || desc == nil {
			return errors.New("plan baseline description must be a string")
		}
	}
	return nil
}
