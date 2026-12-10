package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzread"
	"ones.local/backend/internal/automationkit"
)

// CheckNotificationAutomationGrantTx rechecks the grant that authorized a queued notification.
func CheckNotificationAutomationGrantTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64) error {
	grant, err := readExecutorGrant(ctx, tx, tenantID, projectID, installationID, authorizationID, true)
	if err != nil {
		return err
	}
	if _, err := authz.NewInstallationSubject(tenantID, grant.ApplicationID, installationID); err != nil {
		return automationkit.AuthorityUnavailable()
	}
	return nil
}

func readExecutorGrant(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64, lock bool) (authzread.ApplicationProjectEditorGrant, error) {
	grant, err := authzread.ReadApplicationProjectEditorGrant(ctx, tx, tenantID, projectID, installationID, automationkit.ExecutorScopes(), authorizationID, lock)
	if errors.Is(err, sql.ErrNoRows) {
		return grant, automationkit.AuthorityUnavailable()
	}
	return grant, err
}

func ListAutomationExecutorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]automationkit.ProjectAutomationExecutor, error) {
	editors, err := authzread.ListApplicationProjectEditors(ctx, tx, tenantID, projectID, automationkit.ExecutorScopes())
	if err != nil {
		return nil, err
	}
	executors := make([]automationkit.ProjectAutomationExecutor, len(editors))
	for i, editor := range editors {
		executors[i] = automationkit.ProjectAutomationExecutor(editor)
	}
	return executors, nil
}

func LockAutomationExecutorGrantTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64) (int64, error) {
	grant, err := readExecutorGrant(ctx, tx, tenantID, projectID, installationID, authorizationID, true)
	return grant.AuthorizationID, err
}

func readRuleGrant(ctx context.Context, tx *sql.Tx, rule automationkit.AutomationRuleRevision, lock bool) (authzread.ApplicationProjectEditorGrant, error) {
	if rule.AuthorizationID < 1 {
		return authzread.ApplicationProjectEditorGrant{}, automationkit.AuthorityUnavailable()
	}
	return readExecutorGrant(ctx, tx, rule.TenantID, rule.ProjectID, rule.InstallationID, rule.AuthorizationID, lock)
}

func LockAutomationRuleGrantTx(ctx context.Context, tx *sql.Tx, rule automationkit.AutomationRuleRevision) error {
	_, err := readRuleGrant(ctx, tx, rule, true)
	return err
}

func CheckAutomationRuleGrantTx(ctx context.Context, tx *sql.Tx, rule automationkit.AutomationRuleRevision) error {
	_, err := readRuleGrant(ctx, tx, rule, false)
	return err
}

func LoadAutomationRuleExecutionTx(ctx context.Context, tx *sql.Tx, rule automationkit.AutomationRuleRevision, lock bool) (context.Context, automationkit.Actor, error) {
	grant, err := readRuleGrant(ctx, tx, rule, lock)
	if err != nil {
		return ctx, automationkit.Actor{}, err
	}
	actor := automationkit.Actor{TenantID: rule.TenantID, AppID: grant.ApplicationID, InstallationID: rule.InstallationID}
	subject, err := actor.AuthorizationSubject()
	if err != nil || rule.ID == "" || rule.Revision < 1 {
		return ctx, automationkit.Actor{}, automationkit.AuthorityUnavailable()
	}
	actionJSON, err := json.Marshal(rule.Action)
	if err != nil {
		return ctx, automationkit.Actor{}, err
	}
	execution := &automationkit.InstallationExecution{
		Tx: tx, Subject: subject, ProjectID: rule.ProjectID, ProjectRevision: grant.ProjectRevision,
		AuthorizationID: grant.AuthorizationID, InstallationLocked: lock, RuleID: rule.ID,
		RuleRevision: rule.Revision, SourceTypeID: rule.Trigger.TypeID, ActionJSON: actionJSON,
	}
	return automationkit.WithInstallationExecution(ctx, execution), actor, nil
}

// LockedProjectScopeActiveTx rechecks the scope with a fresh statement after
// the project lock. A space lifecycle change locks its projects first.
func LockedProjectScopeActiveTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT project_scope_is_active($1,$2)`, tenantID, projectID).Scan(&active)
	return active, err
}
