package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

// CheckNotificationAutomationGrantTx rechecks the grant that authorized a queued notification.
func CheckNotificationAutomationGrantTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64) error {
	grant, err := readExecutorGrant(ctx, tx, tenantID, projectID, installationID, authorizationID, true)
	if err != nil {
		return err
	}
	if _, err := authz.NewInstallationSubject(tenantID, grant.ApplicationID, installationID); err != nil {
		return automationmodel.AuthorityUnavailable()
	}
	return nil
}

func readExecutorGrant(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64, lock bool) (authzread.ApplicationProjectEditorGrant, error) {
	grant, err := authzread.ReadApplicationProjectEditorGrant(ctx, tx, tenantID, projectID, installationID, automationmodel.ExecutorScopes(), authorizationID, lock)
	if errors.Is(err, sql.ErrNoRows) {
		return grant, automationmodel.AuthorityUnavailable()
	}
	return grant, err
}

func ListAutomationExecutorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]automationmodel.ProjectAutomationExecutor, error) {
	editors, err := authzread.ListApplicationProjectEditors(ctx, tx, tenantID, projectID, automationmodel.ExecutorScopes())
	if err != nil {
		return nil, err
	}
	executors := make([]automationmodel.ProjectAutomationExecutor, len(editors))
	for i, editor := range editors {
		executors[i] = automationmodel.ProjectAutomationExecutor(editor)
	}
	return executors, nil
}

func LockAutomationExecutorGrantTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64) (int64, int64, error) {
	grant, err := readExecutorGrant(ctx, tx, tenantID, projectID, installationID, authorizationID, true)
	return grant.AuthorizationID, grant.AssignmentGeneration, err
}

func readRuleGrant(ctx context.Context, tx *sql.Tx, rule automationtx.AutomationRuleRevision, lock bool) (authzread.ApplicationProjectEditorGrant, error) {
	if rule.AuthorizationID < 1 {
		return authzread.ApplicationProjectEditorGrant{}, automationmodel.AuthorityUnavailable()
	}
	return readExecutorGrant(ctx, tx, rule.TenantID, rule.ProjectID, rule.InstallationID, rule.AuthorizationID, lock)
}

func LockAutomationRuleGrantTx(ctx context.Context, tx *sql.Tx, rule automationtx.AutomationRuleRevision) error {
	grant, err := readRuleGrant(ctx, tx, rule, true)
	if err == nil && rule.AssignmentGeneration > 0 && rule.AssignmentGeneration != grant.AssignmentGeneration {
		return automationmodel.AuthorityUnavailable()
	}
	return err
}

func CheckAutomationRuleGrantTx(ctx context.Context, tx *sql.Tx, rule automationtx.AutomationRuleRevision) error {
	_, err := readRuleGrant(ctx, tx, rule, false)
	return err
}

func LoadAutomationRuleExecutionTx(ctx context.Context, tx *sql.Tx, rule automationtx.AutomationRuleRevision, lock bool) (context.Context, automationmodel.Actor, error) {
	grant, err := readRuleGrant(ctx, tx, rule, lock)
	if err != nil {
		return ctx, automationmodel.Actor{}, err
	}
	actor := automationmodel.Actor{TenantID: rule.TenantID, AppID: grant.ApplicationID, InstallationID: rule.InstallationID}
	subject, err := actor.AuthorizationSubject()
	if err != nil || rule.ID == "" || rule.Revision < 1 {
		return ctx, automationmodel.Actor{}, automationmodel.AuthorityUnavailable()
	}
	actions := rule.EffectiveActions()
	actionsJSON, err := json.Marshal(actions)
	if err != nil {
		return ctx, automationmodel.Actor{}, err
	}
	var actionJSON []byte
	if len(actions) == 1 {
		actionJSON, err = json.Marshal(actions[0])
		if err != nil {
			return ctx, automationmodel.Actor{}, err
		}
	}
	execution := &automationtx.InstallationExecution{
		Tx: tx, Subject: subject, ProjectID: rule.ProjectID, ProjectRevision: grant.ProjectRevision,
		AuthorizationID: grant.AuthorizationID, InstallationLocked: lock, RuleID: rule.ID,
		RuleRevision: rule.Revision, SourceTypeID: rule.Trigger.TypeID, ActionJSON: actionJSON, ActionsJSON: actionsJSON,
	}
	// Keep the ordinary installation usable so a denied assignment gets its own receipt.
	if automationmodel.AssignmentAuthorized(rule.AssignmentGeneration, grant.AssignmentGeneration) {
		publisher, err := authz.NewMemberSubject(rule.TenantID, rule.PublisherID)
		if err != nil {
			return ctx, automationmodel.Actor{}, automationmodel.AuthorityUnavailable()
		}
		_, err = authzread.RequireConfigAdmin(ctx, tx, publisher, rule.ProjectID, false)
		if err != nil && automationDomainCode(err) == "" {
			return ctx, automationmodel.Actor{}, err
		}
		if err == nil {
			human, err := authzread.IsHumanMemberTx(ctx, tx, publisher)
			if err != nil {
				return ctx, automationmodel.Actor{}, err
			}
			if human {
				execution.AssignmentGeneration, execution.PublisherID = grant.AssignmentGeneration, rule.PublisherID
			}
		}
	}
	return automationtx.WithInstallationExecution(ctx, execution), actor, nil
}

// LockedProjectScopeActiveTx rechecks the scope with a fresh statement after
// the project lock. A space lifecycle change locks its projects first.
func LockedProjectScopeActiveTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT project_scope_is_active($1,$2)`, tenantID, projectID).Scan(&active)
	return active, err
}
