package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"

	"ones.local/backend/internal/authz"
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

var automationExecutorScopes = []string{ApplicationScopeEventsRead, ApplicationScopeWorkItemsRead, ApplicationScopeWorkItemsWrite}

func automationAuthorityUnavailable() error {
	return &Error{Code: "automation_authority_unavailable", Message: "自动化所需的应用安装及项目授权已失效或不可用", Status: 403}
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
type automationInstallationExecution struct {
	tx                 *sql.Tx
	subject            authz.Subject
	projectID          string
	projectRevision    int64
	authorizationID    int64
	installationLocked bool
	ruleID             string
	ruleRevision       int64
	sourceTypeID       string
	actionJSON         []byte
	usedRuns           map[string]bool
}

type automationInstallationExecutionKey struct{}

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
		tx: tx, subject: subject, projectID: rule.ProjectID, projectRevision: grant.projectRevision,
		authorizationID: grant.authorizationID, installationLocked: lock, ruleID: rule.ID,
		ruleRevision: rule.Revision, sourceTypeID: rule.Trigger.TypeID, actionJSON: actionJSON,
	}
	return context.WithValue(ctx, automationInstallationExecutionKey{}, execution), actor, nil
}

func automationExecutionForActor(ctx context.Context, actor Principal) *automationInstallationExecution {
	execution, _ := ctx.Value(automationInstallationExecutionKey{}).(*automationInstallationExecution)
	if execution == nil || actor.appTokenDigest != [32]byte{} {
		return nil
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil || subject != execution.subject {
		return nil
	}
	return execution
}

func (execution *automationInstallationExecution) matchesProject(tx *sql.Tx, actor Principal, projectID string) bool {
	if tx == nil || execution.tx != tx || execution.projectID != projectID || execution.authorizationID < 1 ||
		actor.appTokenDigest != [32]byte{} {
		return false
	}
	subject, err := actor.AuthorizationSubject()
	return err == nil && subject.InstallationID() != "" && subject == execution.subject
}

func (execution *automationInstallationExecution) projectAccess(ctx context.Context, tx *sql.Tx, actor Principal, projectID, scope string) (int64, error) {
	if !execution.matchesProject(tx, actor, projectID) ||
		(scope != "" && scope != ApplicationScopeWorkItemsRead && scope != ApplicationScopeWorkItemsWrite) {
		return 0, automationAuthorityUnavailable()
	}
	grant, err := readAutomationGrant(ctx, tx, actor.TenantID, projectID, actor.InstallationID, execution.authorizationID, false)
	if err == nil && grant.appID != actor.AppID {
		return 0, automationAuthorityUnavailable()
	}
	return grant.projectRevision, err
}

type automationActionExecution struct {
	execution      *automationInstallationExecution
	sourceID       string
	sourceRevision int64
	runID          string
	dryRun         bool
	action         AutomationAction
}

type automationActionExecutionKey struct{}

func bindAutomationAction(ctx context.Context, tx *sql.Tx, actor Principal, rule automationRuleRevision, configRevision int64,
	source Record, runID string, dryRun bool,
) (context.Context, *automationActionExecution, error) {
	execution := automationExecutionForActor(ctx, actor)
	if execution == nil || !execution.matchesProject(tx, actor, rule.ProjectID) ||
		execution.ruleID != rule.ID || execution.ruleRevision != rule.Revision || execution.authorizationID != rule.AuthorizationID ||
		rule.TenantID != actor.TenantID || rule.InstallationID != actor.InstallationID ||
		!ValidWorkItemID(source.ID) || source.Revision < 1 || source.TypeID != execution.sourceTypeID ||
		(dryRun && runID != "") || (!dryRun && (!execution.installationLocked || runID == "")) {
		return ctx, nil, automationAuthorityUnavailable()
	}
	if configRevision < 1 {
		return ctx, nil, conflict("project_unpublished", "项目配置尚未发布")
	}
	if execution.projectRevision != configRevision {
		return ctx, nil, conflict("stale_config_revision", "自动化执行时项目配置已更新")
	}
	if !dryRun {
		if execution.usedRuns[runID] {
			return ctx, nil, automationAuthorityUnavailable()
		}
		var valid bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM automation_runs
			WHERE (tenant_id,project_id,id,rule_id,rule_revision,source_record_id)=($1,$2,$3,$4,$5,$6)
			AND status='succeeded')`, actor.TenantID, rule.ProjectID, runID, rule.ID, rule.Revision, source.ID).Scan(&valid)
		if err != nil {
			return ctx, nil, err
		}
		if !valid {
			return ctx, nil, automationAuthorityUnavailable()
		}
		if execution.usedRuns == nil {
			execution.usedRuns = make(map[string]bool)
		}
		execution.usedRuns[runID] = true
	}
	var action AutomationAction
	if err := json.Unmarshal(execution.actionJSON, &action); err != nil {
		return ctx, nil, err
	}
	command := &automationActionExecution{
		execution: execution, sourceID: source.ID, sourceRevision: source.Revision, runID: runID, dryRun: dryRun, action: action,
	}
	return context.WithValue(ctx, automationActionExecutionKey{}, command), command, nil
}

func automationActionFrom(ctx context.Context, actor Principal) *automationActionExecution {
	command, _ := ctx.Value(automationActionExecutionKey{}).(*automationActionExecution)
	if command == nil || command.execution == nil || command.execution != automationExecutionForActor(ctx, actor) {
		return nil
	}
	return command
}

func (command *automationActionExecution) matchesProject(tx *sql.Tx, actor Principal, projectID string) bool {
	return command.execution.matchesProject(tx, actor, projectID) &&
		(command.dryRun || (command.execution.installationLocked && command.runID != ""))
}

func requireAutomationAction(ctx context.Context, access recordAccess, source Record, kind string, dryRun bool) (*automationActionExecution, error) {
	command := automationActionFrom(ctx, access.actor)
	if command == nil || !command.matchesProject(access.tx, access.actor, access.projectID) ||
		command.dryRun != dryRun || command.action.Kind != kind || source.ID != command.sourceID ||
		source.Revision != command.sourceRevision || source.TypeID != command.execution.sourceTypeID ||
		access.admin || access.projectEditor || access.actor.crossSpaceSync != nil {
		return nil, automationAuthorityUnavailable()
	}
	return command, nil
}

func requireAutomationFieldUpdate(ctx context.Context, access recordAccess, source Record, input recordUpdate, dryRun bool) error {
	command, err := requireAutomationAction(ctx, access, source, "set_fields", dryRun)
	if err != nil {
		return err
	}
	expected, err := normalizeRecordUpdate(access.actor, UpdateRecordInput{Revision: source.Revision, Values: command.action.Values})
	if err != nil || !reflect.DeepEqual(expected, input) {
		return automationAuthorityUnavailable()
	}
	return nil
}

func requireAutomationRecordCreation(ctx context.Context, access recordAccess, tx *sql.Tx, actor Principal,
	projectID string, revision int64, input CreateRecordInput,
) error {
	command := automationActionFrom(ctx, actor)
	if command == nil || !command.matchesProject(tx, actor, projectID) || command.dryRun ||
		command.action.Kind != "create_record" || command.execution.projectRevision != revision ||
		access.tx != tx || access.projectID != projectID || automationActionFrom(ctx, access.actor) != command ||
		access.admin || access.projectEditor {
		return automationAuthorityUnavailable()
	}
	action := command.action
	title, err := normalizeTitle(action.Title)
	if err != nil || !reflect.DeepEqual(CreateRecordInput{TypeID: action.TypeID, Title: title, Values: action.Values}, input) {
		return automationAuthorityUnavailable()
	}
	return nil
}
