package automation

import (
	"context"
	"database/sql"
	"encoding/json"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

const (
	automationTransitionStatus             = "transition_status"
	automationSendNotification             = "send_notification"
	automationTransitionSourceMismatchCode = "transition_source_mismatch"
	automationNotificationNoRecipientsCode = "automation_notification_no_recipients"
)

func (s *Service) applyAutomationRecordAction(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, configRevision int64,
	source automationWorkItem, runID string, origin automationmodel.NotificationNodeOrigin, dryRun bool,
) (string, []automationmodel.AutomationNotificationRecipientResolution, error) {
	ctx, command, err := bindAutomationAction(ctx, tx, actor, rule, configRevision, source, runID, dryRun)
	if err != nil {
		return "", nil, err
	}
	if runID != "" {
		actor.RequestID = runID
	}
	input := automationtx.WorkItemMutationInput{
		Actor: actor, ProjectID: rule.ProjectID, SourceID: source.ID, ConfigRevision: configRevision,
		Action: command.Action, DryRun: dryRun, Notifications: s.notificationWriter,
	}
	worker := s.collaborators.Worker
	switch command.Action.Kind {
	case automationTransitionStatus:
		resultID, err := worker.TransitionWorkItem(ctx, tx, input)
		return resultID, nil, err
	case "set_fields":
		if len(command.Action.Values) == 0 {
			return "", nil, invalidAutomationDefinition("设置字段须填写目标字段及值")
		}
		resultID, err := worker.UpdateWorkItemFields(ctx, tx, input)
		return resultID, nil, err
	case "create_record":
		resultID, err := worker.CreateWorkItem(ctx, tx, input)
		return resultID, nil, err
	case automationSendNotification:
		resolution, err := s.applyAutomationNotification(ctx, tx, source, runID, input, origin)
		return "", resolution, err
	case automationSendChannelMessage:
		return "", nil, s.enqueueAutomationChannelDelivery(ctx, tx, runID, input)
	default:
		return "", nil, invalidAutomationDefinition("请选择可用的自动化动作")
	}
}

func bindAutomationAction(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, configRevision int64,
	source automationWorkItem, runID string, dryRun bool,
) (context.Context, *automationtx.ActionExecution, error) {
	command, err := automationtx.PrepareActionExecution(ctx, tx, actor, rule, configRevision, source, runID, dryRun, func() error {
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
	return automationtx.WithActionExecution(ctx, command), command, nil
}

func (s *Service) applyAutomationNotification(ctx context.Context, tx *sql.Tx, source automationWorkItem,
	runID string, input automationtx.WorkItemMutationInput, origin automationmodel.NotificationNodeOrigin,
) ([]automationmodel.AutomationNotificationRecipientResolution, error) {
	recipients, err := s.collaborators.Worker.LoadNotificationRecipients(ctx, tx, input, origin)
	if err != nil {
		return nil, err
	}
	if len(recipients.Members) == 0 {
		return recipients.Resolution, conflict(automationNotificationNoRecipientsCode, "当前工作项没有可接收通知的成员")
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

func automationActionSkipped(reason string) bool {
	return reason == automationTransitionSourceMismatchCode || reason == automationNotificationNoRecipientsCode ||
		reason == "automation_notification_source_node_mismatch"
}
