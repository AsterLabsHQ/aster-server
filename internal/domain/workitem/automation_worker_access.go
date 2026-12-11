package workitem

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/notificationkit"
)

func LoadAutomationWorkerSourceTx(ctx context.Context, tx *sql.Tx, actor automationkit.Actor, rule automationkit.AutomationRuleRevision,
	sourceID string, sharedProject bool,
) (automationkit.WorkerSource, error) {
	if !ValidWorkItemID(sourceID) {
		return automationkit.WorkerSource{}, invisibleRecord()
	}
	caller, err := actorFromAutomationActor(actor)
	if err != nil {
		return automationkit.WorkerSource{}, err
	}
	access, err := loadRecordAccess(ctx, tx, caller, rule.ProjectID)
	if err != nil {
		return automationkit.WorkerSource{}, err
	}
	if sharedProject {
		if err := lockSharedAutomationWorkerSource(ctx, access, sourceID, rule.Action.Kind == "set_fields"); err != nil {
			return automationkit.WorkerSource{}, err
		}
	}
	if err := access.requireVisible(ctx, sourceID); err != nil {
		return automationkit.WorkerSource{}, err
	}
	source, err := findFullRecord(ctx, tx, actor.TenantID, rule.ProjectID, sourceID)
	if err != nil {
		return automationkit.WorkerSource{}, err
	}
	return automationWorkerSourceFromRecord(source), nil
}

func lockSharedAutomationWorkerSource(ctx context.Context, access recordAccess, recordID string, write bool) error {
	if write {
		if err := access.lockOrdinaryRecordWrite(ctx, recordID); err != nil {
			return err
		}
		err := fenceRelatedFieldAudience(ctx, access)
		if errors.Is(err, errFieldsRequireExclusiveProject) {
			return automationkit.ErrWorkerNeedsExclusiveProject
		}
		return err
	}
	var id string
	err := access.tx.QueryRowContext(ctx, `SELECT r.id FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+
		` FOR SHARE OF r`, access.actor.TenantID(), access.projectID, recordID, access.memberID(), access.admin).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return invisibleRecord()
	}
	return err
}

func LoadAutomationWorkerRecipientsTx(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput,
	origin automationkit.NotificationNodeOrigin,
) (automationkit.NotificationRecipients, error) {
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return automationkit.NotificationRecipients{}, err
	}
	if err := access.requireRecordVisibility(ctx, source.ID, true); err != nil {
		return automationkit.NotificationRecipients{}, err
	}
	plans, err := resolveAutomationNotificationRecipients(ctx, access, []Record{source}, input.Action,
		automationNotificationNodeOrigin{trigger: origin.Trigger, eventID: origin.EventID, nodeID: origin.NodeID, workflowID: origin.WorkflowID, attempt: origin.Attempt})
	if err != nil {
		return automationkit.NotificationRecipients{}, err
	}
	plan := plans[source.ID]
	if !input.DryRun && len(plan.recipients) != 0 {
		if _, err := requireAutomationAction(access, source, automationSendNotification, false, ctx); err != nil {
			return automationkit.NotificationRecipients{}, err
		}
	}
	return automationkit.NotificationRecipients{Members: plan.recipients, Resolution: plan.resolution}, nil
}

func LoadAutomationWorkerChannelTx(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput,
	loadChannel func(context.Context, *sql.Tx, string, string, string, bool) (notificationkit.ChannelDelivery, error),
) (notificationkit.ChannelDelivery, error) {
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return notificationkit.ChannelDelivery{}, err
	}
	command, err := requireAutomationAction(access, source, configengine.AutomationSendChannelMessage, input.DryRun, ctx)
	if err != nil || command.Action.ChannelID != input.Action.ChannelID {
		return notificationkit.ChannelDelivery{}, automationkit.AuthorityUnavailable()
	}
	channel, err := loadChannel(ctx, tx, access.actor.TenantID(), access.projectID, input.Action.ChannelID, !input.DryRun)
	if err != nil {
		return notificationkit.ChannelDelivery{}, err
	}
	if err := access.requireRecordVisibility(ctx, source.ID, true); err != nil {
		return notificationkit.ChannelDelivery{}, err
	}
	return channel, nil
}

func LoadAutomationCollectionPreviewAudienceTx(ctx context.Context, tx *sql.Tx, caller automationkit.Actor, rule automationkit.AutomationRuleRevision,
	validateDefinition func() error,
) (automationkit.CollectionPreviewAudience, error) {
	actor, err := actorFromAutomationActor(caller)
	if err != nil {
		return automationkit.CollectionPreviewAudience{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, rule.ProjectID)
	if err != nil {
		return automationkit.CollectionPreviewAudience{}, err
	}
	if err := validateDefinition(); err != nil {
		return automationkit.CollectionPreviewAudience{}, err
	}
	return automationkit.CollectionPreviewAudience{
		MemberID: access.memberID(), Administrator: access.admin,
		ResolveRecipients: func(ctx context.Context, ids []string) (map[string]automationkit.CollectionPreviewRecipientPlan, error) {
			rows, err := tx.QueryContext(ctx, recordQuery+`
				WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, rule.TenantID, rule.ProjectID, ids)
			sources, err := scanRows(rows, err, scanFullRecord)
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
