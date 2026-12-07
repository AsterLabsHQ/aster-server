package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/searchkit"
	"ones.local/backend/internal/workitemkit"
)

func principalFromAutomationActor(actor automationkit.Actor) Principal {
	return Principal{
		TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID,
		AppID: actor.AppID, InstallationID: actor.InstallationID, appTokenDigest: actor.TokenDigest,
	}
}

// AutomationCollaborators shares live policy checks and work-item reads with automation.
func AutomationCollaborators(crossSpace crossspacekit.Hooks, reviewWriter reviewkit.Writer, searchWriter searchkit.Writer, recordFlowWriter definitionkit.ProjectRecordFlowWriter, workItemWriters ...workitemkit.Writer) automationkit.Collaborators {
	var workItemWriter workitemkit.Writer
	for _, candidate := range workItemWriters {
		if candidate.AttachmentClaims != nil {
			workItemWriter.AttachmentClaims = candidate.AttachmentClaims
		}
		if candidate.RoleDefaultBindings != nil {
			workItemWriter.RoleDefaultBindings = candidate.RoleDefaultBindings
		}
	}
	return automationkit.Collaborators{
		AuthorizeConfiguration:         authorizeAutomationConfigurationTx,
		LoadProjectTemplates:           loadAutomationTemplatesTx,
		ListExecutors:                  listAutomationExecutorsTx,
		LockExecutorGrant:              lockAutomationExecutorGrantTx,
		LockExistingRuleGrant:          lockExistingAutomationRuleGrantTx,
		ValidateDefinition:             validateAutomationDefinition,
		AuthorizeMetricDigest:          authorizeAutomationMetricDigestTx,
		LockProjectNotificationChannel: lockAutomationProjectNotificationChannelTx,
		AppendRuleEvent:                appendAutomationRuleEventTx,
		Preview:                        automationPreviewCollaborators(),
		Worker:                         automationWorkerCollaborators(crossSpace, reviewWriter, searchWriter, recordFlowWriter, workItemWriter),
	}
}

func authorizeAutomationConfigurationTx(ctx context.Context, tx *sql.Tx, actor automationkit.Actor, projectID string, write bool) (int64, error) {
	principal := principalFromAutomationActor(actor)
	if !write {
		return requireConfigAdmin(ctx, tx, principal, projectID, false)
	}
	if principal.IsApplication() {
		return 0, applicationOperationForbidden()
	}
	scope, err := recordAuthorizationContext(tx, principal, projectID, "automation_rule.manage")
	if err != nil {
		return 0, err
	}
	return requireConfigAdmin(ctx, scope.Transaction(), principal, scope.ProjectID(), true)
}

func loadAutomationTemplatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]automationkit.AutomationTemplate, error) {
	config, err := readConfig(ctx, tx, tenantID, projectID, revision)
	return config.AutomationTemplates, err
}

func listAutomationExecutorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]automationkit.ProjectAutomationExecutor, error) {
	return queryRows(ctx, tx, func(row scanner) (automationkit.ProjectAutomationExecutor, error) {
		var item automationkit.ProjectAutomationExecutor
		err := row.Scan(&item.ID, &item.Name)
		return item, err
	}, `SELECT i.id, (SELECT name FROM applications WHERE id = i.application_id) AS name`+automationGrantFrom+` ORDER BY name, i.id`,
		tenantID, projectID, automationExecutorScopes)
}

func lockAutomationExecutorGrantTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64) (int64, error) {
	grant, err := readAutomationGrant(ctx, tx, tenantID, projectID, installationID, authorizationID, true)
	return grant.authorizationID, err
}

func lockExistingAutomationRuleGrantTx(ctx context.Context, tx *sql.Tx, rule automationkit.AutomationRuleRevision) error {
	_, err := readAutomationRuleGrant(ctx, tx, rule, true)
	return err
}

func authorizeAutomationMetricDigestTx(ctx context.Context, tx *sql.Tx, actor automationkit.Actor, projectID string, action AutomationAction) error {
	return authorizeMetricDigestConfiguration(ctx, tx, principalFromAutomationActor(actor), projectID, action)
}

func lockAutomationProjectNotificationChannelTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) error {
	_, err := requireProjectNotificationChannel(ctx, tx, tenantID, projectID, channelID, true)
	return err
}

func appendAutomationRuleEventTx(ctx context.Context, tx *sql.Tx, actor automationkit.Actor, projectID, eventType, ruleID string, revision int64, details map[string]any) error {
	return appendEvent(ctx, tx, principalFromAutomationActor(actor), projectID, eventType,
		eventResource{Type: "automation_rule", ID: ruleID, Revision: revision}, details)
}
