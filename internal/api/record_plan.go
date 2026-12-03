package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) recordPlan(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	query := ctx.Request().URL.Query()
	var options store.RecordPlanOptions
	for key, values := range query {
		switch key {
		case "criticalPath":
			if len(values) != 1 || (values[0] != "true" && values[0] != "false") {
				return writeError(ctx, http.StatusBadRequest, "invalid_query", "criticalPath must be true or false")
			}
			options.CriticalPath = values[0] == "true"
		case "baselineId":
			if len(values) != 1 || !store.ValidWorkItemID(values[0]) {
				return writeError(ctx, http.StatusBadRequest, "invalid_query", "baselineId must be a valid UUIDv7")
			}
			options.BaselineID = values[0]
		default:
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "unsupported query parameter")
		}
	}
	var plan store.RecordPlan
	var err error
	if options.CriticalPath || options.BaselineID != "" {
		plan, err = s.storage.RecordPlanWithOptions(ctx, actor, projectID, recordID, options)
	} else {
		plan, err = s.storage.RecordPlan(ctx, actor, projectID, recordID)
	}
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, plan)
}

func (s service) recordPlanActivityRevision(ctx kratoshttp.Context, actor store.Principal) error {
	projectID, rootID := ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId")
	if !validIdentifier(projectID) || !store.ValidWorkItemID(rootID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	query := ctx.Request().URL.Query()
	id := query["activityId"]
	if len(query) != 1 || len(id) != 1 || !validPlanActivityID(id[0]) {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "activityId must be a valid plan activity")
	}
	result, err := s.storage.RecordPlanActivityRevision(ctx, actor, projectID, rootID, id[0])
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) updateRecordPlan(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[store.UpdateRecordPlanInput](ctx, maxRecordValueJSONBody, validateRecordPlanJSON)
	if !ok {
		return nil
	}
	settings, err := s.storage.UpdateRecordPlan(ctx, actor, projectID, recordID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, settings)
}

func (s service) updateRecordPlanTaskDependencies(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, rootID, taskID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("taskId")
	if !validIdentifier(projectID) || !validIdentifier(rootID) || !validIdentifier(taskID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or task identifier")
	}
	input, ok := readJSONWithValidator[store.UpdateRecordPlanTaskDependenciesInput](ctx, maxJSONBody, validateTaskDependencyPatchJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.UpdateRecordPlanTaskDependencies(ctx, actor, projectID, rootID, taskID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) updateRecordPlanActivityDependencies(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(rootID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[store.UpdateRecordPlanActivityDependenciesInput](ctx, maxJSONBody, validateActivityDependencyPatchJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.UpdateRecordPlanActivityDependencies(ctx, actor, projectID, rootID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validPlanActivityID(value string) bool {
	kind, id, ok := strings.Cut(value, ":")
	if !ok {
		return false
	}
	switch kind {
	case "record":
		return store.ValidWorkItemID(id)
	case "node":
		recordID, nodeID, ok := strings.Cut(id, ":")
		return ok && store.ValidWorkItemID(recordID) && validIdentifier(nodeID)
	default:
		return false
	}
}

func validateActivityDependencyPatchJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "targetId", "set", "remove"); err != nil {
		return err
	}
	var input struct {
		Revision store.PlanActivityRevision `json:"revision"`
		TargetID string                     `json:"targetId"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if !input.Revision.Valid() || !validPlanActivityID(input.TargetID) {
		return errors.New("activity row identifier and revision are required")
	}
	return validateDependencyPatchArrays(raw, validPlanActivityID)
}

func validateTaskDependencyPatchJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "set", "remove"); err != nil {
		return err
	}
	var fields struct {
		Revision store.PlanActivityRevision `json:"revision"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if !fields.Revision.Valid() {
		return errors.New("task revision is required")
	}
	return validateDependencyPatchArrays(raw, validIdentifier)
}

func validateDependencyPatchArrays(raw []byte, validateID func(string) bool) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "set":
			return validateRecordPlanArray(value, 100, func(raw json.RawMessage) error {
				return validatePlanDependencyJSON(raw, validateID)
			})
		case "remove":
			return validateRecordPlanArray(value, 100, func(raw json.RawMessage) error {
				var id string
				if json.Unmarshal(raw, &id) != nil || !validateID(id) {
					return errors.New("invalid dependency identifier")
				}
				return nil
			})
		}
		return nil
	})
}

func validatePlanDependencyJSON(raw json.RawMessage, validateID func(string) bool) error {
	if err := validateObjectProperties(raw, "predecessorId", "kind", "scheduleLinked"); err != nil {
		return err
	}
	var edge store.TaskDependency
	if json.Unmarshal(raw, &edge) != nil || !validateID(edge.PredecessorID) ||
		(edge.Kind != "finish_to_start" && edge.Kind != "finish_to_finish") {
		return errors.New("invalid dependency endpoint or kind")
	}
	return nil
}

func validateRecordPlanJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "recordRevision", "nodeSchedules", "milestones"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var recordRevision store.WorkItemRevision
	var settingsRevision store.PlanSettingsRevision
	if json.Unmarshal(fields["revision"], &settingsRevision) != nil || !settingsRevision.Valid() || json.Unmarshal(fields["recordRevision"], &recordRevision) != nil || !recordRevision.Valid() {
		return errors.New("plan and record revisions are required")
	}
	if err := validateRecordPlanArray(fields["nodeSchedules"], 50, validateRecordPlanNodeJSON); err != nil {
		return err
	}
	return validateRecordPlanArray(fields["milestones"], 100, func(raw json.RawMessage) error {
		return validateObjectProperties(raw, "id", "title", "date")
	})
}

func validateRecordPlanArray(raw json.RawMessage, limit int, validate func(json.RawMessage) error) error {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || entries == nil || len(entries) > limit {
		return errors.New("plan entries require a bounded array")
	}
	for _, entry := range entries {
		if err := validate(entry); err != nil {
			return err
		}
	}
	return nil
}

func validateRecordPlanNodeJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "nodeId", "schedule"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "schedule" {
			return validateObjectProperties(value, "startDate", "dueDate", "estimateMinutes")
		}
		return nil
	})
}
