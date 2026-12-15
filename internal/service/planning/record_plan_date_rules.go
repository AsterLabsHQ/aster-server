package planning

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	planningpb "github.com/AsterLabsHQ/aster-proto/business/planning/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// RecordPlanDateRulesRoute returns the plan date-rules override route.
func (h *Handler) RecordPlanDateRulesRoute() ActorRoute {
	return ActorRoute{
		Entry: routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(planningpb.OperationBusinessPlansAPIUpdateRecordPlanDateRules),
			Credentials: authz.MemberCredentials,
		},
		Handler: h.updateRecordPlanDateRules,
	}
}

func (h *Handler) updateRecordPlanDateRules(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input planningbiz.UpdateRecordPlanDateRulesInput
	if !h.readJSONWithValidator(ctx, maxRecordValueJSONBody, validateRecordPlanDateRulesJSON, &input) {
		return nil
	}
	if h.recordPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan service not configured"))
	}
	result, err := h.recordPlan.UpdateRecordPlanDateRules(ctx, actor, projectID, recordID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateRecordPlanDateRulesJSON(raw []byte) error {
	if err := validateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
		switch name {
		case "recordRevision", "revision", "rules":
			return nil
		default:
			return errors.New("unknown object property")
		}
	}, "rules"); err != nil {
		return err
	}
	var input struct {
		RecordRevision *planningmodel.WorkItemRevision     `json:"recordRevision"`
		Revision       *planningmodel.PlanSettingsRevision `json:"revision"`
		Rules          json.RawMessage                     `json:"rules"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if input.RecordRevision == nil || !input.RecordRevision.Valid() || input.Revision == nil || !input.Revision.Valid() || len(input.Rules) == 0 {
		return errors.New("work item revision, plan revision and explicit rules are required")
	}
	if bytes.Equal(bytes.TrimSpace(input.Rules), []byte("null")) {
		return nil
	}
	return ValidateRecordPlanArray(input.Rules, 250, func(raw json.RawMessage) error {
		if err := validateObjectProperties(raw, "sourceRowId", "sourceDate", "targetRowId", "targetDate", "offsetWorkdays"); err != nil {
			return err
		}
		var rule planningmodel.RecordPlanDateRule
		if json.Unmarshal(raw, &rule) != nil || !ValidPlanActivityID(rule.SourceRowID) || !ValidPlanActivityID(rule.TargetRowID) ||
			rule.SourceRowID == rule.TargetRowID || (rule.SourceDate != "start" && rule.SourceDate != "finish") ||
			(rule.TargetDate != "start" && rule.TargetDate != "finish") || rule.OffsetWorkdays < -366 || rule.OffsetWorkdays > 366 {
			return errors.New("invalid plan date rule")
		}
		return nil
	})
}
