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

// RecordPlanBaselineRoutes returns all 7 plan baseline routes in exact router registration order.
func (h *Handler) RecordPlanBaselineRoutes() []ActorRoute {
	workItemsRead := []string{scopeWorkItemsRead}
	return []ActorRoute{
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodGet,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.listRecordPlanBaselines,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodPost,
				Path:        "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.createRecordPlanBaseline,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodGet,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.recordPlanBaseline,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodPatch,
				Path:        "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.updateRecordPlanBaseline,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodDelete,
				Path:        "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.deleteRecordPlanBaseline,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodPost,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines:compare",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.compareRecordPlanBaselines,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodPost,
				Path:        "/open/v1/projects/{projectId}/plan-baselines:batch-create",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.batchCreateRecordPlanBaselines,
		},
	}
}

func (h *Handler) listRecordPlanBaselines(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	if h.planBaselines == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("plan baselines service not configured"))
	}
	list, err := h.planBaselines.ListRecordPlanBaselines(ctx, actor, projectID, recordID)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, list)
}

func (h *Handler) recordPlanBaseline(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID, baselineID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("baselineId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) || !validIdentifier(baselineID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or baseline identifier", nil)
	}
	if h.planBaselines == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("plan baselines service not configured"))
	}
	baseline, err := h.planBaselines.RecordPlanBaseline(ctx, actor, projectID, recordID, baselineID)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, baseline)
}

func (h *Handler) createRecordPlanBaseline(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input planningbiz.CreateRecordPlanBaselineInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, ValidateCreatePlanBaselineJSON, &input) {
		return nil
	}
	if h.planBaselines == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("plan baselines service not configured"))
	}
	summary, err := h.planBaselines.CreateRecordPlanBaseline(ctx, actor, projectID, recordID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, summary)
}

func (h *Handler) updateRecordPlanBaseline(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID, baselineID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("baselineId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) || !validIdentifier(baselineID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or baseline identifier", nil)
	}
	var input planningbiz.UpdateRecordPlanBaselineInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, validateUpdatePlanBaselineJSON, &input) {
		return nil
	}
	if h.planBaselines == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("plan baselines service not configured"))
	}
	summary, err := h.planBaselines.UpdateRecordPlanBaseline(ctx, actor, projectID, recordID, baselineID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, summary)
}

func (h *Handler) deleteRecordPlanBaseline(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID, baselineID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("baselineId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) || !validIdentifier(baselineID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or baseline identifier", nil)
	}
	if h.planBaselines == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("plan baselines service not configured"))
	}
	if err := h.planBaselines.DeleteRecordPlanBaseline(ctx, actor, projectID, recordID, baselineID); err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) batchCreateRecordPlanBaselines(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier", nil)
	}
	var input planningbiz.BatchCreateRecordPlanBaselinesInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, validateBatchCreatePlanBaselinesJSON, &input) {
		return nil
	}
	if h.planBaselines == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("plan baselines service not configured"))
	}
	result, err := h.planBaselines.BatchCreateRecordPlanBaselines(ctx, actor, projectID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) compareRecordPlanBaselines(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input planningbiz.CompareRecordPlanBaselinesInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, validateComparePlanBaselinesJSON, &input) {
		return nil
	}
	if h.planBaselines == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("plan baselines service not configured"))
	}
	result, err := h.planBaselines.CompareRecordPlanBaselines(ctx, actor, projectID, recordID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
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
	if json.Unmarshal(fields["baselineId"], &baselineID) != nil || !platformid.IsValidUUIDv7(baselineID) {
		return errors.New("baselineId must be a valid UUIDv7")
	}
	if rawTarget, ok := fields["targetBaselineId"]; ok {
		var targetID string
		if json.Unmarshal(rawTarget, &targetID) != nil || !platformid.IsValidUUIDv7(targetID) {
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

// ValidateDefinitionBaselinePolicyJSON validates a work-item type's baseline policy configuration.
func ValidateDefinitionBaselinePolicyJSON(raw json.RawMessage) error {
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

// ValidateCreatePlanBaselineJSON validates a baseline creation request body.
func ValidateCreatePlanBaselineJSON(raw []byte) error {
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
		if !platformid.IsValidUUIDv7(id) {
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
