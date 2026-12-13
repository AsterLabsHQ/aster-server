package planning

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// RecordPlanCoreRoutes returns the plan tree read and settings replacement
// routes in exact router registration order.
func (h *Handler) RecordPlanCoreRoutes() []ActorRoute {
	workItemsRead := []string{scopeWorkItemsRead}
	return []ActorRoute{
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodGet,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.getRecordPlan,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodPut,
				Path:        "/open/v1/projects/{projectId}/records/{recordId}/plan",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.updateRecordPlan,
		},
	}
}

// RecordPlanDependencyRoutes returns the task dependency, activity dependency,
// and activity revision routes in exact router registration order.
func (h *Handler) RecordPlanDependencyRoutes() []ActorRoute {
	workItemsRead := []string{scopeWorkItemsRead}
	workItemsReadWrite := []string{scopeWorkItemsRead, scopeWorkItemsWrite}
	return []ActorRoute{
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodPatch,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/task-dependencies/{taskId}",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsReadWrite},
			},
			Handler: h.updateRecordPlanTaskDependencies,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodPatch,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/activity-dependencies",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsReadWrite},
			},
			Handler: h.updateRecordPlanActivityDependencies,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodGet,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/activity-revision",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.recordPlanActivityRevision,
		},
	}
}

func (h *Handler) getRecordPlan(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	query := ctx.Request().URL.Query()
	var options planningbiz.RecordPlanOptions
	for key, values := range query {
		switch key {
		case "criticalPath":
			if len(values) != 1 || (values[0] != "true" && values[0] != "false") {
				return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "criticalPath must be true or false", nil)
			}
			options.CriticalPath = values[0] == "true"
		case "baselineId":
			if len(values) != 1 || !platformid.IsValidUUIDv7(values[0]) {
				return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "baselineId must be a valid UUIDv7", nil)
			}
			options.BaselineID = values[0]
		default:
			return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "unsupported query parameter", nil)
		}
	}
	if h.recordPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan service not configured"))
	}
	var plan planningbiz.RecordPlan
	var err error
	if options.CriticalPath || options.BaselineID != "" {
		plan, err = h.recordPlan.RecordPlanWithOptions(ctx, actor, projectID, recordID, options)
	} else {
		plan, err = h.recordPlan.RecordPlan(ctx, actor, projectID, recordID)
	}
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, plan)
}

func (h *Handler) recordPlanActivityRevision(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	projectID, rootID := ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId")
	if !validIdentifier(projectID) || !platformid.IsValidUUIDv7(rootID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	query := ctx.Request().URL.Query()
	id := query["activityId"]
	if len(query) != 1 || len(id) != 1 || !ValidPlanActivityID(id[0]) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "activityId must be a valid plan activity", nil)
	}
	if h.recordPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan service not configured"))
	}
	result, err := h.recordPlan.RecordPlanActivityRevision(ctx, actor, projectID, rootID, id[0])
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) updateRecordPlan(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input planningbiz.UpdateRecordPlanInput
	if !h.readJSONWithValidator(ctx, maxRecordValueJSONBody, validateRecordPlanJSON, &input) {
		return nil
	}
	if h.recordPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan service not configured"))
	}
	settings, err := h.recordPlan.UpdateRecordPlan(ctx, actor, projectID, recordID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, settings)
}

func (h *Handler) updateRecordPlanTaskDependencies(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, rootID, taskID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("taskId")
	if !validIdentifier(projectID) || !validIdentifier(rootID) || !validIdentifier(taskID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or task identifier", nil)
	}
	var input planningbiz.UpdateRecordPlanTaskDependenciesInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, validateTaskDependencyPatchJSON, &input) {
		return nil
	}
	if h.recordPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan service not configured"))
	}
	result, err := h.recordPlan.UpdateRecordPlanTaskDependencies(ctx, actor, projectID, rootID, taskID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) updateRecordPlanActivityDependencies(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(rootID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input planningbiz.UpdateRecordPlanActivityDependenciesInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, validateActivityDependencyPatchJSON, &input) {
		return nil
	}
	if h.recordPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan service not configured"))
	}
	result, err := h.recordPlan.UpdateRecordPlanActivityDependencies(ctx, actor, projectID, rootID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// ValidPlanActivityID reports whether value is a canonical record or workflow-node activity ID.
func ValidPlanActivityID(value string) bool {
	return planningmodel.ValidPlanActivityID(value)
}

func validateActivityDependencyPatchJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "targetId", "set", "remove"); err != nil {
		return err
	}
	var input struct {
		Revision planningmodel.PlanActivityRevision `json:"revision"`
		TargetID string                             `json:"targetId"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if !input.Revision.Valid() || !ValidPlanActivityID(input.TargetID) {
		return errors.New("activity row identifier and revision are required")
	}
	return validateDependencyPatchArrays(raw, ValidPlanActivityID)
}

func validateTaskDependencyPatchJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "set", "remove"); err != nil {
		return err
	}
	var fields struct {
		Revision planningmodel.PlanActivityRevision `json:"revision"`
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
			return ValidateRecordPlanArray(value, 100, func(raw json.RawMessage) error {
				return ValidatePlanDependencyJSON(raw, validateID)
			})
		case "remove":
			return ValidateRecordPlanArray(value, 100, func(raw json.RawMessage) error {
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

// ValidatePlanDependencyJSON validates one plan dependency entry JSON object.
func ValidatePlanDependencyJSON(raw json.RawMessage, validateID func(string) bool) error {
	if err := validateObjectProperties(raw, "predecessorId", "kind", "scheduleLinked"); err != nil {
		return err
	}
	var edge planningmodel.TaskDependency
	if json.Unmarshal(raw, &edge) != nil || !validateID(edge.PredecessorID) ||
		(edge.Kind != planningmodel.TaskDependencyFinishToStart && edge.Kind != planningmodel.TaskDependencyFinishToFinish) {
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
	var recordRevision planningmodel.WorkItemRevision
	var settingsRevision planningmodel.PlanSettingsRevision
	if json.Unmarshal(fields["revision"], &settingsRevision) != nil || !settingsRevision.Valid() || json.Unmarshal(fields["recordRevision"], &recordRevision) != nil || !recordRevision.Valid() {
		return errors.New("plan and record revisions are required")
	}
	if err := ValidateRecordPlanArray(fields["nodeSchedules"], 50, validateRecordPlanNodeJSON); err != nil {
		return err
	}
	return ValidateRecordPlanArray(fields["milestones"], 100, func(raw json.RawMessage) error {
		return validateObjectProperties(raw, "id", "title", "date")
	})
}

// ValidateRecordPlanArray validates a bounded JSON array with a per-element validator.
func ValidateRecordPlanArray(raw json.RawMessage, limit int, validate func(json.RawMessage) error) error {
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
