package store

import (
	"context"
	"database/sql"
	"time"

	"ones.local/backend/internal/automationkit"
)

// AutomationPreviewCollaborators adapts work-item and grant checks to the preview transaction.
func AutomationPreviewCollaborators(_ RegionalHolidayReader) automationkit.PreviewCollaborators {
	return automationkit.PreviewCollaborators{
		LoadExecution: func(ctx context.Context, tx *sql.Tx, rule automationkit.AutomationRuleRevision) (context.Context, automationkit.Actor, error) {
			scoped, actor, err := loadAutomationRuleExecution(ctx, tx, rule, false)
			return scoped, automationManagementActor(actor), err
		},
		LoadWorkItem: loadAutomationPreviewWorkItem,
		CheckGrant: func(ctx context.Context, tx *sql.Tx, rule automationkit.AutomationRuleRevision) error {
			_, err := readAutomationRuleGrant(ctx, tx, rule, false)
			return err
		},
		CheckChannel: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) error {
			_, err := requireProjectNotificationChannel(ctx, tx, tenantID, projectID, channelID, false)
			return err
		},
		CollectionAudience:  loadAutomationCollectionPreviewAudience,
		LoadChannelReceipts: loadAutomationRunChannelDeliveries,
	}
}

func loadAutomationPreviewWorkItem(ctx context.Context, tx *sql.Tx, origin automationkit.Actor, rule automationkit.AutomationRuleRevision,
	configRevision int64, sourceID string,
) (automationkit.PreviewWorkItem, error) {
	actor := automationManagementPrincipal(origin)
	source, err := automationSourceRecord(ctx, tx, actor, rule, sourceID)
	if err != nil {
		return automationkit.PreviewWorkItem{}, err
	}
	return automationkit.PreviewWorkItem{
		ID: source.ID, TypeID: source.TypeID, WorkflowID: source.WorkflowID, Status: source.Status,
		Deadline: func(ctx context.Context, nodeID string, now time.Time) (automationkit.PreviewDeadlineProjection, error) {
			return loadAutomationPreviewDeadline(ctx, tx, rule, source, nodeID, now)
		},
		Dwell: func(ctx context.Context, nodeID string) (*automationkit.PreviewDwellProjection, error) {
			schedule, err := automationDwellPreview(ctx, tx, rule, source.ID, nodeID)
			if err != nil || schedule == nil {
				return nil, err
			}
			return &automationkit.PreviewDwellProjection{
				ScheduledFor: schedule.scheduledFor, EnteredAt: schedule.enteredAt,
				NodeID: schedule.nodeID, NodeAttempt: schedule.nodeAttempt(), StatusID: schedule.statusID,
			}, nil
		},
		Evaluate: func(ctx context.Context, eventRecordRevision int64) (string, error) {
			return evaluateAutomationRule(ctx, tx, rule, configRevision, source, eventRecordRevision)
		},
		DryRun: func(input automationkit.PreviewSourceTrigger) (string, int, func(context.Context) ([]automationkit.AutomationNotificationRecipientResolution, error)) {
			origin := (automationRunTrigger{
				event: input.Event, scheduledFor: input.ScheduledFor, nodeID: input.NodeID, nodeAttempt: input.NodeAttempt,
			}).notificationNodeOrigin(rule, source)
			return origin.nodeID, origin.attempt, func(ctx context.Context) ([]automationkit.AutomationNotificationRecipientResolution, error) {
				var resolution []automationkit.AutomationNotificationRecipientResolution
				_, err := applyAutomationRecordAction(ctx, tx, actor, rule, configRevision, source, "", origin, true, &resolution)
				return resolution, err
			}
		},
	}, nil
}

func loadAutomationPreviewDeadline(ctx context.Context, tx *sql.Tx, rule automationkit.AutomationRuleRevision, source Record,
	nodeID string, now time.Time,
) (automationkit.PreviewDeadlineProjection, error) {
	var result automationkit.PreviewDeadlineProjection
	allowed, err := automationDeadlineSourceAllowed(ctx, tx, rule)
	if err != nil || !allowed {
		return result, err
	}
	if rule.Trigger.Deadline.Recurrence != nil {
		stopped, err := automationRecurringDeadlineStopped(ctx, tx, rule, source)
		if err != nil {
			if code := automationDomainCode(err); code != "" {
				result.ReasonCode, result.Failed = code, true
				return result, nil
			}
			return result, err
		}
		if stopped {
			result.ReasonCode = "recurrence_stopped"
			return result, nil
		}
		schedule, err := automationRecurringDeadlinePreview(ctx, tx, rule, source.ID, nodeID, now)
		if err != nil {
			return result, err
		}
		if schedule.stopped {
			result.ReasonCode = "recurrence_stopped"
			return result, nil
		}
		if schedule.instant.Valid {
			when := schedule.instant.Time.UTC()
			result.ScheduledFor, result.NodeID, result.NodeAttempt = &when, schedule.nodeID, schedule.attempt
			result.OccurrenceDate, result.DatePhase = schedule.date, schedule.phase
		}
		return result, nil
	}
	if isAutomationNodeDeadline(rule.Trigger) {
		schedule, err := automationNodeDeadlinePreview(ctx, tx, rule, source.ID, nodeID)
		if err == nil && schedule != nil {
			result.ScheduledFor, result.NodeID, result.NodeAttempt = &schedule.scheduledFor, schedule.nodeID, schedule.nodeAttempt
		}
		return result, err
	}
	result.ScheduledFor, err = automationDeadlinePreviewTime(ctx, tx, rule, source)
	return result, err
}

func loadAutomationCollectionPreviewAudience(ctx context.Context, tx *sql.Tx, caller automationkit.Actor, rule automationkit.AutomationRuleRevision,
	configRevision int64,
) (automationkit.CollectionPreviewAudience, error) {
	access, err := loadRecordAccess(ctx, tx, automationManagementPrincipal(caller), rule.ProjectID)
	if err != nil {
		return automationkit.CollectionPreviewAudience{}, err
	}
	if err := validateAutomationExecutionDefinition(ctx, tx, rule.TenantID, rule.ProjectID, configRevision,
		rule.Trigger, rule.Conditions, rule.Action); err != nil {
		return automationkit.CollectionPreviewAudience{}, err
	}
	return automationkit.CollectionPreviewAudience{
		MemberID: access.memberID(), Administrator: access.admin,
		ResolveRecipients: func(ctx context.Context, ids []string) (map[string]automationkit.CollectionPreviewRecipientPlan, error) {
			sources, err := queryRows(ctx, tx, scanRecord, recordQuery+`
				WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, rule.TenantID, rule.ProjectID, ids)
			if err != nil {
				return nil, err
			}
			plans, err := resolveAutomationNotificationRecipients(ctx, access, sources, rule.Action, automationNotificationNodeOrigin{})
			if err != nil {
				return nil, err
			}
			result := make(map[string]automationkit.CollectionPreviewRecipientPlan, len(plans))
			for id, plan := range plans {
				result[id] = automationkit.CollectionPreviewRecipientPlan{
					HasRecipients: len(plan.recipients) != 0, Resolution: plan.resolution,
				}
			}
			return result, nil
		},
	}, nil
}
