package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/automationkit"
)

type (
	ProjectAutomationTemplate              = automationkit.ProjectAutomationTemplate
	ProjectAutomationTemplateCatalog       = automationkit.ProjectAutomationTemplateCatalog
	ProjectAutomationExecutor              = automationkit.ProjectAutomationExecutor
	ActivateProjectAutomationTemplateInput = automationkit.ActivateProjectAutomationTemplateInput
)

type automationManagement interface {
	ListAutomationRules(ctx context.Context, actor automationkit.Actor, projectID string) ([]AutomationRule, error)
	GetAutomationRule(ctx context.Context, actor automationkit.Actor, projectID, ruleID string) (AutomationRule, error)
	GetAutomationRuleRevision(ctx context.Context, actor automationkit.Actor, projectID, ruleID string, revision int64) (AutomationRule, error)
	PutAutomationRule(ctx context.Context, actor automationkit.Actor, projectID, ruleID string, input AutomationRuleInput) (AutomationRule, error)
	DeleteAutomationRule(ctx context.Context, actor automationkit.Actor, projectID, ruleID string, expectedRevision int64) error
	PauseAutomationRule(ctx context.Context, actor automationkit.Actor, projectID, ruleID string, expectedRevision int64) (AutomationRule, error)
	ListProjectAutomationTemplates(ctx context.Context, actor automationkit.Actor, projectID string) (ProjectAutomationTemplateCatalog, error)
	ListProjectAutomationExecutors(ctx context.Context, actor automationkit.Actor, projectID string) ([]ProjectAutomationExecutor, error)
	ActivateProjectAutomationTemplate(ctx context.Context, actor automationkit.Actor, projectID, presetID string, input ActivateProjectAutomationTemplateInput) (AutomationRule, error)
	PreviewAutomationRule(context.Context, automationkit.Actor, string, string, automationkit.AutomationPreviewInput) (automationkit.AutomationPreview, error)
	ListAutomationRuns(context.Context, automationkit.Actor, string, string, automationkit.RecordPageQuery) (automationkit.AutomationRunPage, error)
	PreviewAutomationCollection(context.Context, automationkit.Actor, string, string, *int64) (automationkit.AutomationCollectionPreview, error)
	ListAutomationCollectionBatches(context.Context, automationkit.Actor, string, string, automationkit.RecordPageQuery) (automationkit.AutomationCollectionBatchPage, error)
}

var errMissingAutomationManagement = errors.New("automation management service is required")

func WithAutomationManagement(commands automationManagement) StoreOption {
	return func(store *Store) {
		store.automationManagement = commands
	}
}

func automationManagementActor(actor Principal) automationkit.Actor {
	return automationContractActor(actor)
}

func automationManagementPrincipal(actor automationkit.Actor) Principal {
	return Principal{
		TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID,
		AppID: actor.AppID, InstallationID: actor.InstallationID, appTokenDigest: actor.TokenDigest,
	}
}

// AutomationCollaborators shares live policy checks and work-item reads with automation.
func AutomationCollaborators(holidays RegionalHolidayReader) automationkit.Collaborators {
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
		Preview:                        AutomationPreviewCollaborators(holidays),
		Worker:                         automationWorkerCollaborators(),
	}
}

func authorizeAutomationConfigurationTx(ctx context.Context, tx *sql.Tx, actor automationkit.Actor, projectID string, write bool) (int64, error) {
	principal := automationManagementPrincipal(actor)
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

func listAutomationExecutorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]ProjectAutomationExecutor, error) {
	return queryRows(ctx, tx, func(row scanner) (ProjectAutomationExecutor, error) {
		var item ProjectAutomationExecutor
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
	return authorizeMetricDigestConfiguration(ctx, tx, automationManagementPrincipal(actor), projectID, action)
}

func lockAutomationProjectNotificationChannelTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) error {
	_, err := requireProjectNotificationChannel(ctx, tx, tenantID, projectID, channelID, true)
	return err
}

func appendAutomationRuleEventTx(ctx context.Context, tx *sql.Tx, actor automationkit.Actor, projectID, eventType, ruleID string, revision int64, details map[string]any) error {
	return appendEvent(ctx, tx, automationManagementPrincipal(actor), projectID, eventType,
		eventResource{Type: "automation_rule", ID: ruleID, Revision: revision}, details)
}

func (s *Store) ListAutomationRules(ctx context.Context, actor Principal, projectID string) ([]AutomationRule, error) {
	if s.automationManagement == nil {
		return nil, errMissingAutomationManagement
	}
	return s.automationManagement.ListAutomationRules(ctx, automationManagementActor(actor), projectID)
}

func (s *Store) GetAutomationRule(ctx context.Context, actor Principal, projectID, ruleID string) (AutomationRule, error) {
	if s.automationManagement == nil {
		return AutomationRule{}, errMissingAutomationManagement
	}
	return s.automationManagement.GetAutomationRule(ctx, automationManagementActor(actor), projectID, ruleID)
}

func (s *Store) GetAutomationRuleRevision(ctx context.Context, actor Principal, projectID, ruleID string, revision int64) (AutomationRule, error) {
	if s.automationManagement == nil {
		return AutomationRule{}, errMissingAutomationManagement
	}
	return s.automationManagement.GetAutomationRuleRevision(ctx, automationManagementActor(actor), projectID, ruleID, revision)
}

func (s *Store) PutAutomationRule(ctx context.Context, actor Principal, projectID, ruleID string, input AutomationRuleInput) (AutomationRule, error) {
	if s.automationManagement == nil {
		return AutomationRule{}, errMissingAutomationManagement
	}
	return s.automationManagement.PutAutomationRule(ctx, automationManagementActor(actor), projectID, ruleID, input)
}

func (s *Store) DeleteAutomationRule(ctx context.Context, actor Principal, projectID, ruleID string, expectedRevision int64) error {
	if s.automationManagement == nil {
		return errMissingAutomationManagement
	}
	return s.automationManagement.DeleteAutomationRule(ctx, automationManagementActor(actor), projectID, ruleID, expectedRevision)
}

func (s *Store) PauseAutomationRule(ctx context.Context, actor Principal, projectID, ruleID string, expectedRevision int64) (AutomationRule, error) {
	if s.automationManagement == nil {
		return AutomationRule{}, errMissingAutomationManagement
	}
	return s.automationManagement.PauseAutomationRule(ctx, automationManagementActor(actor), projectID, ruleID, expectedRevision)
}

func (s *Store) ListProjectAutomationTemplates(ctx context.Context, actor Principal, projectID string) (ProjectAutomationTemplateCatalog, error) {
	if s.automationManagement == nil {
		return ProjectAutomationTemplateCatalog{}, errMissingAutomationManagement
	}
	return s.automationManagement.ListProjectAutomationTemplates(ctx, automationManagementActor(actor), projectID)
}

func (s *Store) ListProjectAutomationExecutors(ctx context.Context, actor Principal, projectID string) ([]ProjectAutomationExecutor, error) {
	if s.automationManagement == nil {
		return nil, errMissingAutomationManagement
	}
	return s.automationManagement.ListProjectAutomationExecutors(ctx, automationManagementActor(actor), projectID)
}

func (s *Store) ActivateProjectAutomationTemplate(ctx context.Context, actor Principal, projectID, presetID string, input ActivateProjectAutomationTemplateInput) (AutomationRule, error) {
	if s.automationManagement == nil {
		return AutomationRule{}, errMissingAutomationManagement
	}
	return s.automationManagement.ActivateProjectAutomationTemplate(ctx, automationManagementActor(actor), projectID, presetID, input)
}
