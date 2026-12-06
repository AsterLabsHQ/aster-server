package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
)

// AutomationPreviewCollaborators adapts work-item and grant checks to the preview transaction.
func AutomationPreviewCollaborators(_ RegionalHolidayReader) automationkit.PreviewCollaborators {
	return automationkit.PreviewCollaborators{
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
