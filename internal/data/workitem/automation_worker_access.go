package workitem

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

func LoadAutomationWorkerSourceTx(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, rule automationtx.AutomationRuleRevision,
	sourceID string, sharedProject bool,
) (automationmodel.WorkerSource, error) {
	if !workitembiz.ValidWorkItemID(sourceID) {
		return automationmodel.WorkerSource{}, invisibleRecord()
	}
	caller, err := actorFromAutomationActor(actor)
	if err != nil {
		return automationmodel.WorkerSource{}, err
	}
	access, err := loadRecordAccess(ctx, tx, caller, rule.ProjectID)
	if err != nil {
		return automationmodel.WorkerSource{}, err
	}
	if sharedProject {
		writesFields := slices.ContainsFunc(rule.EffectiveActions(), func(action automationmodel.AutomationAction) bool {
			return action.Kind == "set_fields"
		})
		if err := lockSharedAutomationWorkerSource(ctx, access, sourceID, writesFields); err != nil {
			return automationmodel.WorkerSource{}, err
		}
	}
	if err := access.requireVisible(ctx, sourceID); err != nil {
		return automationmodel.WorkerSource{}, err
	}
	source, err := findFullRecord(ctx, tx, actor.TenantID, rule.ProjectID, sourceID)
	if err != nil {
		return automationmodel.WorkerSource{}, err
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
			return automationmodel.ErrWorkerNeedsExclusiveProject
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

func LoadAutomationWorkerRecipientsTx(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput,
	origin automationmodel.NotificationNodeOrigin,
) (automationmodel.NotificationRecipients, error) {
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return automationmodel.NotificationRecipients{}, err
	}
	if input.DryRun && input.PreviewOverlay != nil {
		applyPreviewOverlay(&source, input.PreviewOverlay)
	}
	if err := access.requireRecordVisibility(ctx, source.ID, true); err != nil {
		return automationmodel.NotificationRecipients{}, err
	}
	plans, err := resolveAutomationNotificationRecipients(ctx, access, []workitembiz.Record{source}, input.Action,
		automationNotificationNodeOrigin{trigger: origin.Trigger, eventID: origin.EventID, nodeID: origin.NodeID, workflowID: origin.WorkflowID, attempt: origin.Attempt})
	if err != nil {
		return automationmodel.NotificationRecipients{}, err
	}
	plan := plans[source.ID]
	if !input.DryRun && len(plan.recipients) != 0 {
		if _, err := requireAutomationAction(access, source, automationSendNotification, false, ctx); err != nil {
			return automationmodel.NotificationRecipients{}, err
		}
	}
	return automationmodel.NotificationRecipients{Members: plan.recipients, Resolution: plan.resolution}, nil
}

func LoadAutomationWorkerChannelTx(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput,
	loadChannel func(context.Context, *sql.Tx, string, string, string, bool) (notificationmodel.ChannelDelivery, error),
) (notificationmodel.ChannelDelivery, error) {
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return notificationmodel.ChannelDelivery{}, err
	}
	command, err := requireAutomationAction(access, source, configengine.AutomationSendChannelMessage, input.DryRun, ctx)
	if err != nil || command.Action.ChannelID != input.Action.ChannelID {
		return notificationmodel.ChannelDelivery{}, automationmodel.AuthorityUnavailable()
	}
	channel, err := loadChannel(ctx, tx, access.actor.TenantID(), access.projectID, input.Action.ChannelID, !input.DryRun)
	if err != nil {
		return notificationmodel.ChannelDelivery{}, err
	}
	if err := access.requireRecordVisibility(ctx, source.ID, true); err != nil {
		return notificationmodel.ChannelDelivery{}, err
	}
	return channel, nil
}

func LoadAutomationCollectionPreviewAudienceTx(ctx context.Context, tx *sql.Tx, caller automationmodel.Actor, rule automationtx.AutomationRuleRevision,
	validateDefinition func() error,
) (automationmodel.CollectionPreviewAudience, error) {
	actor, err := actorFromAutomationActor(caller)
	if err != nil {
		return automationmodel.CollectionPreviewAudience{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, rule.ProjectID)
	if err != nil {
		return automationmodel.CollectionPreviewAudience{}, err
	}
	if err := validateDefinition(); err != nil {
		return automationmodel.CollectionPreviewAudience{}, err
	}
	return automationmodel.CollectionPreviewAudience{
		MemberID: access.memberID(), Administrator: access.admin,
		ResolveRecipients: func(ctx context.Context, ids []string) (map[string]automationmodel.CollectionPreviewRecipientPlan, error) {
			rows, err := tx.QueryContext(ctx, recordQuery+`
				WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, rule.TenantID, rule.ProjectID, ids)
			sources, err := scanRows(rows, err, scanFullRecord)
			if err != nil {
				return nil, err
			}
			var notificationAction automationmodel.AutomationAction
			for _, action := range rule.EffectiveActions() {
				if action.Kind == automationSendNotification {
					notificationAction = action
					break
				}
			}
			plans, err := resolveAutomationNotificationRecipients(ctx, access, sources, notificationAction, automationNotificationNodeOrigin{})
			if err != nil {
				return nil, err
			}
			result := make(map[string]automationmodel.CollectionPreviewRecipientPlan, len(plans))
			for id, plan := range plans {
				result[id] = automationmodel.CollectionPreviewRecipientPlan{
					HasRecipients: len(plan.recipients) != 0, Resolution: plan.resolution,
				}
			}
			return result, nil
		},
	}, nil
}
