package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"

	"ones.local/backend/internal/automationkit"
)

type automationGrant struct {
	appID           string
	authorizationID int64
	projectRevision int64
}

const automationGrantFrom = ` FROM projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
	JOIN application_installations i ON (i.tenant_id, i.id) = (g.tenant_id, g.installation_id)
	WHERE p.tenant_id = $1 AND p.id = $2 AND project_scope_is_active(p.tenant_id, p.id)
	AND i.revoked_at IS NULL AND g.role = 'editor' AND $3::text[] <@ i.authorized_scopes`

var automationExecutorScopes = automationkit.ExecutorScopes()

func automationAuthorityUnavailable() error {
	return automationkit.AuthorityUnavailable()
}

// Mutating callers hold the project lock before taking the installation lock.
func readAutomationGrant(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64, lockInstallation bool) (automationGrant, error) {
	query := `SELECT i.application_id, g.authorization_id, COALESCE(p.current_config_revision, 0)` + automationGrantFrom +
		` AND i.id = $4 AND ($5::bigint = 0 OR g.authorization_id = $5)`
	if lockInstallation {
		query += ` FOR UPDATE OF i`
	}
	var grant automationGrant
	err := tx.QueryRowContext(ctx, query, tenantID, projectID, automationExecutorScopes, installationID, authorizationID).
		Scan(&grant.appID, &grant.authorizationID, &grant.projectRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return automationGrant{}, automationAuthorityUnavailable()
	}
	if err != nil || !lockInstallation {
		return grant, err
	}
	// Lock the exact grant after locking the installation. A concurrent
	// installation or project grant writer uses that same ordering.
	err = tx.QueryRowContext(ctx, `SELECT authorization_id FROM application_project_grants
		WHERE (tenant_id,project_id,installation_id,authorization_id)=($1,$2,$3,$4)
		AND role='editor' FOR SHARE`, tenantID, projectID, installationID, grant.authorizationID).Scan(&grant.authorizationID)
	if errors.Is(err, sql.ErrNoRows) {
		return automationGrant{}, automationAuthorityUnavailable()
	}
	return grant, err
}

func readAutomationRuleGrant(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, lock bool) (automationGrant, error) {
	if rule.AuthorizationID < 1 {
		return automationGrant{}, automationAuthorityUnavailable()
	}
	return readAutomationGrant(ctx, tx, rule.TenantID, rule.ProjectID, rule.InstallationID, rule.AuthorizationID, lock)
}

// The installation can read its rule's project through this transaction.
// Mutations need the narrower action and run receipt below.
type automationInstallationExecution = automationkit.InstallationExecution

func loadAutomationRuleExecution(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, lock bool) (context.Context, Principal, error) {
	grant, err := readAutomationRuleGrant(ctx, tx, rule, lock)
	if err != nil {
		return ctx, Principal{}, err
	}
	actor := Principal{TenantID: rule.TenantID, AppID: grant.appID, InstallationID: rule.InstallationID}
	subject, err := actor.AuthorizationSubject()
	if err != nil || rule.ID == "" || rule.Revision < 1 {
		return ctx, Principal{}, automationAuthorityUnavailable()
	}
	actionJSON, err := json.Marshal(rule.Action)
	if err != nil {
		return ctx, Principal{}, err
	}
	execution := &automationInstallationExecution{
		Tx: tx, Subject: subject, ProjectID: rule.ProjectID, ProjectRevision: grant.projectRevision,
		AuthorizationID: grant.authorizationID, InstallationLocked: lock, RuleID: rule.ID,
		RuleRevision: rule.Revision, SourceTypeID: rule.Trigger.TypeID, ActionJSON: actionJSON,
	}
	return automationkit.WithInstallationExecution(ctx, execution), actor, nil
}

func automationContractActor(actor Principal) automationkit.Actor {
	return automationkit.Actor{
		TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID,
		AppID: actor.AppID, InstallationID: actor.InstallationID, TokenDigest: actor.appTokenDigest,
	}
}

func automationExecutionForActor(ctx context.Context, actor Principal) *automationInstallationExecution {
	return automationkit.InstallationExecutionForActor(ctx, automationContractActor(actor))
}

func automationProjectAccess(ctx context.Context, execution *automationInstallationExecution, tx *sql.Tx, actor Principal, projectID, scope string) (int64, error) {
	if !execution.MatchesProject(tx, automationContractActor(actor), projectID) ||
		(scope != "" && scope != ApplicationScopeWorkItemsRead && scope != ApplicationScopeWorkItemsWrite) {
		return 0, automationAuthorityUnavailable()
	}
	grant, err := readAutomationGrant(ctx, tx, actor.TenantID, projectID, actor.InstallationID, execution.AuthorizationID, false)
	if err == nil && grant.appID != actor.AppID {
		return 0, automationAuthorityUnavailable()
	}
	return grant.projectRevision, err
}

type automationActionExecution = automationkit.ActionExecution

func automationActionFrom(ctx context.Context, actor Principal) *automationActionExecution {
	return automationkit.ActionExecutionForActor(ctx, automationContractActor(actor))
}

func automationCommandMatchesProject(command *automationActionExecution, tx *sql.Tx, actor Principal, projectID string) bool {
	return command.MatchesProject(tx, automationContractActor(actor), projectID)
}

func requireAutomationAction(ctx context.Context, access recordAccess, source Record, kind string, dryRun bool) (*automationActionExecution, error) {
	command := automationActionFrom(ctx, access.actor)
	if command == nil || !automationCommandMatchesProject(command, access.tx, access.actor, access.projectID) ||
		command.DryRun != dryRun || command.Action.Kind != kind || source.ID != command.SourceID ||
		source.Revision != command.SourceRevision || source.TypeID != command.Execution.SourceTypeID ||
		access.admin || access.projectEditor {
		return nil, automationAuthorityUnavailable()
	}
	return command, nil
}

func requireAutomationFieldUpdate(ctx context.Context, access recordAccess, source Record, input recordUpdate, dryRun bool) error {
	command, err := requireAutomationAction(ctx, access, source, "set_fields", dryRun)
	if err != nil {
		return err
	}
	expected, err := normalizeRecordUpdate(access.actor, UpdateRecordInput{Revision: source.Revision, Values: command.Action.Values})
	if err != nil || !reflect.DeepEqual(expected, input) {
		return automationAuthorityUnavailable()
	}
	return nil
}

func requireAutomationRecordCreation(ctx context.Context, access recordAccess, tx *sql.Tx, actor Principal,
	projectID string, revision int64, input CreateRecordInput,
) error {
	command := automationActionFrom(ctx, actor)
	if command == nil || !automationCommandMatchesProject(command, tx, actor, projectID) || command.DryRun ||
		command.Action.Kind != "create_record" || command.Execution.ProjectRevision != revision ||
		access.tx != tx || access.projectID != projectID || automationActionFrom(ctx, access.actor) != command ||
		access.admin || access.projectEditor {
		return automationAuthorityUnavailable()
	}
	action := command.Action
	title, err := normalizeTitle(action.Title)
	if err != nil || !reflect.DeepEqual(CreateRecordInput{TypeID: action.TypeID, Title: title, Values: action.Values}, input) {
		return automationAuthorityUnavailable()
	}
	return nil
}
