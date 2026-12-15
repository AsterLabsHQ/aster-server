package planning

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	planningpb "github.com/AsterLabsHQ/aster-proto/business/planning/v1"
	sharedplanningpb "github.com/AsterLabsHQ/aster-proto/common/planning/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

type recordNodePersonalPlanBody struct {
	RecordRevision planningmodel.WorkItemRevision         `json:"recordRevision"`
	Revision       planningmodel.NodePersonalPlanRevision `json:"revision"`
	Mode           string                                 `json:"mode"`
	Schedule       json.RawMessage                        `json:"schedule"`
}

// PersonalPlanRoutes returns the work-item node personal plan HTTP route
// declarations and handlers in router registration order.
func (h *Handler) PersonalPlanRoutes() []ActorRoute {
	return []ActorRoute{
		{
			Entry: routeauth.HTTPEntry{
				Binding:           routeauth.HTTP(sharedplanningpb.OperationPlansAPIGetRecordNodePersonalPlan),
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{{scopeWorkItemsRead}},
			},
			Handler: h.getRecordNodePersonalPlan,
		},
		{
			Entry: routeauth.HTTPEntry{
				Binding:     routeauth.HTTP(planningpb.OperationBusinessPlansAPIUpdateRecordNodePersonalPlan),
				Credentials: authz.MemberCredentials,
			},
			Handler: h.updateRecordNodePersonalPlan,
		},
	}
}

func (h *Handler) getRecordNodePersonalPlan(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID, nodeID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId")
	if !planningIdentifierPattern.MatchString(projectID) || !planningIdentifierPattern.MatchString(recordID) || !planningIdentifierPattern.MatchString(nodeID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or workflow node identifier", nil)
	}
	if h.personalPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("personal plan service not configured"))
	}
	plan, err := h.personalPlan.GetRecordNodePersonalPlan(ctx, actor, projectID, recordID, nodeID)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, plan)
}

func (h *Handler) updateRecordNodePersonalPlan(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID, nodeID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId")
	if !planningIdentifierPattern.MatchString(projectID) || !planningIdentifierPattern.MatchString(recordID) || !planningIdentifierPattern.MatchString(nodeID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or workflow node identifier", nil)
	}
	var body recordNodePersonalPlanBody
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, validateRecordNodePersonalPlanJSON, &body) {
		return nil
	}
	input := planningmodel.UpdateRecordNodePersonalPlanInput{
		RecordRevision: body.RecordRevision,
		Revision:       body.Revision,
		Mode:           body.Mode,
		ScheduleSet:    body.Schedule != nil,
	}
	if input.ScheduleSet {
		if err := json.Unmarshal(body.Schedule, &input.Schedule); err != nil {
			h.writeJSONError(ctx, err)
			return nil
		}
	}
	if h.personalPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("personal plan service not configured"))
	}
	plan, err := h.personalPlan.UpdateRecordNodePersonalPlan(ctx, actor, projectID, recordID, nodeID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, plan)
}

func validateRecordNodePersonalPlanJSON(raw []byte) error {
	var hasMode bool
	if err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "recordRevision", "revision":
			return nil
		case "mode":
			hasMode = true
			return nil
		case "schedule":
			if string(value) == "null" {
				return nil
			}
			return validateObjectProperties(value, "startDate", "dueDate", "estimateMinutes")
		default:
			return errors.New("unknown object property")
		}
	}, "schedule"); err != nil {
		return err
	}
	var body recordNodePersonalPlanBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	if !body.RecordRevision.Valid() || !body.Revision.Valid() || hasMode == (body.Schedule != nil) {
		return errors.New("revisions and exactly one change are required")
	}
	if hasMode && body.Mode != planningmodel.NodeScheduleModeNodeTotal && body.Mode != planningmodel.NodeScheduleModePerPerson && body.Mode != planningmodel.NodeScheduleModeDynamic {
		return errors.New("unknown node planning mode")
	}
	if body.Schedule != nil {
		var schedule *planningmodel.Schedule
		if err := json.Unmarshal(body.Schedule, &schedule); err != nil {
			return err
		}
		if schedule != nil && schedule.StartDate == "" && schedule.DueDate == "" && schedule.EstimateMinutes == nil {
			return errors.New("a schedule requires a date or an estimate")
		}
	}
	return nil
}
