package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) projectCrossProjectDateRuleBindings(ctx kratoshttp.Context, actor store.Principal) error {
	result, err := s.storage.ProjectCrossProjectDateRuleBindings(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) replaceProjectCrossProjectDateRuleBindings(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[struct {
		ExpectedRevision       *int64                                     `json:"expectedRevision"`
		ExpectedConfigRevision *int64                                     `json:"expectedConfigRevision,omitempty"`
		Bindings               []store.ProjectCrossProjectDateRuleBinding `json:"bindings"`
	}](ctx, maxConfigJSONBody, validateReplaceProjectCrossProjectDateRuleBindingsJSON)
	if !ok {
		return nil
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || input.Bindings == nil ||
		(input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1) {
		return writeError(ctx, http.StatusBadRequest, "invalid_project_cross_project_date_rule_bindings", "supply valid revisions and a bindings array")
	}
	result, err := s.storage.ReplaceProjectCrossProjectDateRuleBindings(ctx, actor, ctx.Vars().Get("projectId"), store.ReplaceProjectCrossProjectDateRuleBindingsInput{
		ExpectedRevision: *input.ExpectedRevision, ExpectedConfigRevision: input.ExpectedConfigRevision, Bindings: input.Bindings,
	})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateReplaceProjectCrossProjectDateRuleBindingsJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "expectedRevision", "expectedConfigRevision", "bindings"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "bindings" {
			return validateProjectCrossProjectDateRuleBindingArray(value)
		}
		return nil
	})
}

func validateProjectCrossProjectDateRuleBindingArray(value json.RawMessage) error {
	return validateRecordPlanArray(value, 128, func(raw json.RawMessage) error {
		if err := validateObjectProperties(raw, "workflowId", "key", "projectId", "rootRecordId", "activityId"); err != nil {
			return err
		}
		var binding store.ProjectCrossProjectDateRuleBinding
		if err := json.Unmarshal(raw, &binding); err != nil {
			return err
		}
		if !validIdentifier(binding.WorkflowID) || !validIdentifier(binding.Key) || !validIdentifier(binding.ProjectID) ||
			!store.ValidWorkItemID(binding.RootRecordID) || !validPlanActivityID(binding.ActivityID) {
			return errors.New("invalid workflow, slot or peer activity identifier")
		}
		return nil
	})
}
