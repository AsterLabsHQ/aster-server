package planning

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	planningpb "github.com/AsterLabsHQ/aster-proto/business/planning/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// DateRuleBindingsRoutes returns the project cross-project date-rule default
// bindings HTTP route declarations and handlers in router registration order.
func (h *Handler) DateRuleBindingsRoutes() []ActorRoute {
	return []ActorRoute{
		{
			Entry:   routeauth.HTTPEntry{Binding: routeauth.HTTP(planningpb.OperationBusinessSchedulingAPIGetProjectCrossProjectDateRuleBindings), Credentials: authz.MemberCredentials},
			Handler: h.projectCrossProjectDateRuleBindings,
		},
		{
			Entry:   routeauth.HTTPEntry{Binding: routeauth.HTTP(planningpb.OperationBusinessSchedulingAPIReplaceProjectCrossProjectDateRuleBindings), Credentials: authz.MemberCredentials},
			Handler: h.replaceProjectCrossProjectDateRuleBindings,
		},
	}
}

func (h *Handler) projectCrossProjectDateRuleBindings(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	if h.dateRuleBindings == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("date rule bindings service not configured"))
	}
	result, err := h.dateRuleBindings.ProjectCrossProjectDateRuleBindings(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) replaceProjectCrossProjectDateRuleBindings(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	var input struct {
		ExpectedRevision       *int64                                      `json:"expectedRevision"`
		ExpectedConfigRevision *int64                                      `json:"expectedConfigRevision,omitempty"`
		Bindings               []planningmodel.CrossProjectDateRuleBinding `json:"bindings"`
	}
	if !h.readJSONWithValidator(ctx, maxConfigPlanningJSONBody, validateReplaceProjectCrossProjectDateRuleBindingsJSON, &input) {
		return nil
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || input.Bindings == nil ||
		(input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1) {
		return h.writeError(ctx, http.StatusBadRequest, planningmodel.InvalidProjectCrossProjectDateRuleBindingsCode, "supply valid revisions and a bindings array", nil)
	}
	if h.dateRuleBindings == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("date rule bindings service not configured"))
	}
	result, err := h.dateRuleBindings.ReplaceProjectCrossProjectDateRuleBindings(ctx, actor, ctx.Vars().Get("projectId"), planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput{
		ExpectedRevision:       *input.ExpectedRevision,
		ExpectedConfigRevision: input.ExpectedConfigRevision,
		Bindings:               input.Bindings,
	})
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateReplaceProjectCrossProjectDateRuleBindingsJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "expectedRevision", "expectedConfigRevision", "bindings"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "bindings" {
			return ValidateCrossProjectDateRuleBindingArray(value)
		}
		return nil
	})
}

// ValidateCrossProjectDateRuleBindingArray validates the JSON array structure
// and identifiers of cross-project date-rule bindings for both direct binding
// replacement and project creation requests.
func ValidateCrossProjectDateRuleBindingArray(value json.RawMessage) error {
	var entries []json.RawMessage
	if json.Unmarshal(value, &entries) != nil || entries == nil || len(entries) > planningmodel.MaxProjectCrossProjectDateRuleBindings {
		return errors.New("plan entries require a bounded array")
	}
	for _, raw := range entries {
		if err := validateObjectProperties(raw, "workflowId", "key", "projectId", "rootRecordId", "activityId"); err != nil {
			return err
		}
		var binding planningmodel.CrossProjectDateRuleBinding
		if err := json.Unmarshal(raw, &binding); err != nil {
			return err
		}
		_, _, validActivity := planningmodel.ParsePlanActivityEndpoint(binding.ActivityID)
		if !planningIdentifierPattern.MatchString(binding.WorkflowID) ||
			!planningIdentifierPattern.MatchString(binding.Key) ||
			!planningIdentifierPattern.MatchString(binding.ProjectID) ||
			!platformid.IsValidUUIDv7(binding.RootRecordID) ||
			!validActivity {
			return errors.New("invalid workflow, slot or peer activity identifier")
		}
	}
	return nil
}
