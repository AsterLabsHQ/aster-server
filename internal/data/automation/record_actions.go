package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

const (
	automationTransitionStatus = "transition_status"
	automationSetDates         = "set_dates"
	automationSendNotification = "send_notification"
)

func automationActionMutatesSource(kind string) bool {
	return kind == "set_fields" || kind == automationTransitionStatus || kind == automationSetDates || kind == automationmodel.AutomationSetAssignees
}

type automationStepResult struct {
	recordID   string
	recipients []automationmodel.AutomationNotificationRecipientResolution
	assignees  *automationmodel.AutomationAssigneeResult
}

func (s *Service) applyAutomationStepAction(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, configRevision int64,
	source automationWorkItem, runID string, stepIndex int, origin automationmodel.NotificationNodeOrigin,
	previewOverlay *automationtx.PreviewSourceOverlay, dryRun bool,
) (automationStepResult, error) {
	var result automationStepResult
	ctx, command, err := bindAutomationStepAction(ctx, tx, actor, rule, configRevision, source, runID, stepIndex, dryRun)
	if err != nil {
		return result, err
	}
	if runID != "" {
		actor.RequestID = runID
	}
	input := automationtx.WorkItemMutationInput{
		Actor: actor, ProjectID: rule.ProjectID, SourceID: source.ID, ConfigRevision: configRevision,
		Action: command.Action, DryRun: dryRun, Notifications: s.notificationWriter, PreviewOverlay: previewOverlay,
	}
	worker := s.collaborators.Worker
	switch command.Action.Kind {
	case automationTransitionStatus:
		result.recordID, err = worker.TransitionWorkItem(ctx, tx, input)
	case "set_fields":
		if len(command.Action.Values) == 0 {
			return result, invalidAutomationDefinition("设置字段须填写目标字段及值")
		}
		result.recordID, err = worker.UpdateWorkItemFields(ctx, tx, input)
	case automationSetDates:
		if command.Action.StartDate == nil && command.Action.DueDate == nil {
			return result, invalidAutomationDefinition("设置排期日期须填写开始日期或截止日期")
		}
		result.recordID, err = worker.UpdateWorkItemDates(ctx, tx, input)
	case automationmodel.AutomationSetAssignees:
		input.AssigneeResult = &automationmodel.AutomationAssigneeResult{}
		result.recordID, err = worker.AssignWorkItem(ctx, tx, input)
		switch automationDomainCode(err) {
		case "", "automation_already_assigned", "automation_assignees_unchanged", "automation_no_eligible_assignees":
			result.assignees = input.AssigneeResult
		}
	case "create_record":
		result.recordID, err = worker.CreateWorkItem(ctx, tx, input)
	case automationSendNotification:
		result.recipients, err = s.applyAutomationNotification(ctx, tx, source, runID, input, origin)
	case automationSendChannelMessage:
		err = s.enqueueAutomationChannelDelivery(ctx, tx, runID, input)
	default:
		return result, invalidAutomationDefinition("请选择可用的自动化动作")
	}
	return result, err
}

func bindAutomationStepAction(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, configRevision int64,
	source automationWorkItem, runID string, stepIndex int, dryRun bool,
) (context.Context, *automationtx.ActionExecution, error) {
	command, err := automationtx.PrepareStepExecution(ctx, tx, actor, rule, configRevision, source, runID, stepIndex, dryRun, func() error {
		var valid bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM automation_runs
			WHERE (tenant_id,project_id,id,rule_id,rule_revision,source_record_id)=($1,$2,$3,$4,$5,$6)
			AND status='succeeded')`, actor.TenantID, rule.ProjectID, runID, rule.ID, rule.Revision, source.ID).Scan(&valid)
		if err == nil && !valid {
			return automationmodel.AuthorityUnavailable()
		}
		return err
	})
	if err != nil {
		return ctx, nil, err
	}
	if command.Action, err = resolveAutomationDates(ctx, tx, rule, command.Action); err != nil {
		return ctx, nil, err
	}
	return automationtx.WithActionExecution(ctx, command), command, nil
}

// resolveAutomationDates counts relative dates from the current day of the space that holds the project.
func resolveAutomationDates(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, action automationmodel.AutomationAction) (automationmodel.AutomationAction, error) {
	if !action.HasRelativeDates() {
		return action, nil
	}
	var today time.Time
	if err := tx.QueryRowContext(ctx, `SELECT (now() AT TIME ZONE s.base_time_zone)::date FROM projects p
		JOIN spaces s ON (s.tenant_id, s.id) = (p.tenant_id, p.space_id)
		WHERE (p.tenant_id, p.id) = ($1,$2)`, rule.TenantID, rule.ProjectID).Scan(&today); err != nil {
		return action, err
	}
	return action.ResolveDates(today), nil
}

func (s *Service) applyAutomationNotification(ctx context.Context, tx *sql.Tx, source automationWorkItem,
	runID string, input automationtx.WorkItemMutationInput, origin automationmodel.NotificationNodeOrigin,
) ([]automationmodel.AutomationNotificationRecipientResolution, error) {
	recipients, err := s.collaborators.Worker.LoadNotificationRecipients(ctx, tx, input, origin)
	if err != nil {
		return nil, err
	}
	if len(recipients.Members) == 0 {
		return recipients.Resolution, conflict(automationbiz.NotificationNoRecipientsCode, "当前工作项没有可接收通知的成员")
	}
	if input.DryRun {
		return recipients.Resolution, nil
	}
	template, err := json.Marshal(input.Action.NotificationTemplate)
	if err != nil {
		return recipients.Resolution, err
	}
	if s.notificationWriter.WriteAutomationInbox == nil {
		return recipients.Resolution, errMissingNotificationWriter
	}
	request := notificationmodel.AutomationInboxWrite{
		TenantID: input.Actor.TenantID, ProjectID: input.ProjectID, RunID: runID, RecordID: source.ID,
		Recipients: recipients.Members, Template: template,
	}
	if origin.NodeID != "" && origin.Attempt > 0 && origin.WorkflowID == source.WorkflowID {
		request.NodeID, request.Attempt = origin.NodeID, origin.Attempt
	}
	return recipients.Resolution, s.notificationWriter.WriteAutomationInbox(ctx, tx, request)
}

func (s *Service) enqueueAutomationChannelDelivery(ctx context.Context, tx *sql.Tx, runID string, input automationtx.WorkItemMutationInput) error {
	delivery, err := s.collaborators.Worker.LoadNotificationChannel(ctx, tx, input)
	if err != nil || input.DryRun {
		return err
	}
	delivery.TenantID, delivery.ProjectID, delivery.RunID, delivery.RecordID = input.Actor.TenantID, input.ProjectID, runID, input.SourceID
	delivery.Template, err = json.Marshal(input.Action.NotificationTemplate)
	if err != nil {
		return err
	}
	if s.notificationWriter.EnqueueChannelDelivery == nil {
		return errMissingNotificationWriter
	}
	return s.notificationWriter.EnqueueChannelDelivery(ctx, tx, delivery)
}
