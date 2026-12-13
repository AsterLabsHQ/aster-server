package planning

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// TaskTemplateRoutes returns the task-template catalog, application, and
// schedule preview routes in exact router registration order.
func (h *Handler) TaskTemplateRoutes() []ActorRoute {
	workItemsRead := []string{scopeWorkItemsRead}
	workItemsWrite := []string{scopeWorkItemsWrite}
	return []ActorRoute{
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodGet,
				Path:              "/open/v1/projects/{projectId}/task-templates",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.listTaskTemplates,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodPost,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/task-templates/{templateId}:apply",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsWrite},
			},
			Handler: h.applyTaskTemplate,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodPost,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/task-templates/{templateId}:preview-schedule",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsWrite},
			},
			Handler: h.previewTaskTemplateSchedule,
		},
	}
}

func (h *Handler) listTaskTemplates(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	if h.taskTemplates == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("task templates service not configured"))
	}
	catalog, err := h.taskTemplates.TaskTemplateCatalog(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	if catalog.Items == nil {
		catalog.Items = []configmodel.TaskTemplate{}
	}
	return ctx.JSON(http.StatusOK, catalog)
}

func (h *Handler) applyTaskTemplate(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	var input planningbiz.ApplyTaskTemplateInput
	if !h.readJSONWithValidator(ctx, maxRecordValueJSONBody, ValidateTaskTemplateRequestJSON, &input) {
		return nil
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive expected config revision", nil)
	}
	if input.ExpectedRoleDefaultsRevision != nil && *input.ExpectedRoleDefaultsRevision < 0 {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a nonnegative role defaults revision", nil)
	}
	if !validIdentifiers(input.AssigneeIDs) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid member identifier", nil)
	}
	for id, assignments := range input.ItemAssignments {
		if !validIdentifier(id) || (assignments.AssigneeIDs != nil && !validIdentifiers(*assignments.AssigneeIDs)) {
			return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid task template item or member identifier", nil)
		}
		if !validRoleAssignments(assignments.RoleAssignments) {
			return h.writeError(ctx, http.StatusBadRequest, "invalid_role_assignments", "use role identifiers and arrays of member identifiers", nil)
		}
	}
	if h.taskTemplates == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("task templates service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.taskTemplates.ApplyTaskTemplate(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("templateId"), input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) previewTaskTemplateSchedule(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	var input planningbiz.TaskTemplateScheduleInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, func(raw []byte) error {
		if err := validateObjectProperties(raw, "anchorDate", "scheduleDirection"); err != nil {
			return err
		}
		return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			if name == "scheduleDirection" {
				return ValidateTaskScheduleDirection(value)
			}
			return nil
		})
	}, &input) {
		return nil
	}
	vars := ctx.Vars()
	projectID, recordID, templateID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("templateId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) || !validIdentifier(templateID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or task template identifier", nil)
	}
	if h.taskTemplates == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("task templates service not configured"))
	}
	preview, err := h.taskTemplates.PreviewTaskTemplateSchedule(ctx, actor, projectID, recordID, templateID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

// ValidateTaskTemplateRequestJSON validates the JSON body of task-template
// application requests (both standalone apply and embedded on record creation).
func ValidateTaskTemplateRequestJSON(raw []byte) error {
	return validateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
		for _, character := range name {
			if character > 0x7f {
				return errors.New("task template property names must be ASCII")
			}
		}
		switch name {
		case "itemvalues":
			return validateObjectMembers(value, false, func(_ string, fields json.RawMessage) error {
				return validateObjectMembers(fields, false, nil)
			})
		case "scheduledirection":
			return ValidateTaskScheduleDirection(value)
		case "expectedcalendarrevision":
			if !nonnegativeJSONRevision(value) {
				return errors.New("expected calendar revision must be nonnegative")
			}
		case "expectedbusinesslinedirectoryrevision":
			if !nonnegativeJSONRevision(value) {
				return errors.New("expected business line directory revision must be nonnegative")
			}
		}
		return nil
	})
}

// ValidateTaskScheduleDirection validates a task-template schedule direction value.
func ValidateTaskScheduleDirection(raw json.RawMessage) error {
	var direction string
	if json.Unmarshal(raw, &direction) != nil || (direction != "forward" && direction != "backward") {
		return errors.New("task schedule direction must be forward or backward")
	}
	return nil
}
