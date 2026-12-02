package store

import (
	"context"
	"database/sql"
	"slices"
)

const automationTransitionSourceMismatchCode = "transition_source_mismatch"

func automationTransitionSourceMatches(action AutomationAction, source Record) bool {
	return action.Kind != automationTransitionStatus ||
		(!source.HasNodeFlow && source.WorkflowID == action.WorkflowID && source.Status == action.FromStatusID)
}

func automationTransitionEventCurrent(ctx context.Context, tx *sql.Tx, rule automationRuleRevision,
	source Record, eventRecordRevision int64) (bool, error) {
	if rule.Action.Kind != automationTransitionStatus || eventRecordRevision == 0 || eventRecordRevision == source.Revision {
		return true, nil
	}
	if eventRecordRevision < 1 || eventRecordRevision > source.Revision {
		return false, nil
	}
	// Unrelated record edits may follow the trigger. Re-entering a status or
	// adopting a different pin starts a new occurrence and supersedes old events.
	var current bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(status_entered_revision <= $4, false)
		FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`, rule.TenantID, rule.ProjectID, source.ID, eventRecordRevision).Scan(&current)
	return current, err
}

func automationTransitionSourceMismatch() error {
	return conflict(automationTransitionSourceMismatchCode, "工作项当前状态或已采用的流程与自动化动作不匹配")
}

func applyAutomationStatusTransition(ctx context.Context, access recordAccess, configRevision int64,
	source Record, action AutomationAction, dryRun bool) (Record, error) {
	if !automationTransitionSourceMatches(action, source) {
		return Record{}, automationTransitionSourceMismatch()
	}
	access.writing = !dryRun
	update := recordUpdate{UpdateRecordInput: UpdateRecordInput{Revision: source.Revision,
		ExpectedConfigRevision: &configRevision, Status: &action.ToStatusID}}
	return updateRecordInTransaction(ctx, access, configRevision, source.ID, update, dryRun)
}

func requireAutomationStatusTransition(ctx context.Context, access recordAccess, before Record, input recordUpdate, dryRun bool) error {
	command, err := requireAutomationAction(ctx, access, before, automationTransitionStatus, dryRun)
	if err != nil || (!dryRun && !access.writing) {
		return applicationOperationForbidden()
	}
	action := command.action
	if input.Status == nil || *input.Status != action.ToStatusID || action.FromStatusID == "" ||
		action.ToStatusID == "" || action.FromStatusID == action.ToStatusID ||
		input.ExpectedConfigRevision == nil || *input.ExpectedConfigRevision != command.execution.projectRevision ||
		input.Title != nil || input.Values != nil || input.TransitionValues != nil || input.AssigneeIDs != nil ||
		input.RoleAssignments != nil || input.RoleAppearanceOverrides != nil || input.BusinessLineID != nil ||
		input.Schedule != nil || input.scheduleProvided || input.roleAssignmentPatchID != "" || input.batch ||
		len(input.removedDeliverableLinks) != 0 || input.deferRecordAudienceCheck {
		return applicationOperationForbidden()
	}
	if before.HasNodeFlow || before.WorkflowID != action.WorkflowID || before.Status != action.FromStatusID {
		return automationTransitionSourceMismatch()
	}
	return nil
}

func requireAutomationTransitionForm(form *RecordTransitionForm) error {
	if form != nil && slices.ContainsFunc(form.Fields, func(field Field) bool { return field.Required }) {
		return invalid("transition_required_field", "自动化无法提交需要填写必填字段的流转表单")
	}
	return nil
}
