package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	importexporttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/importexport"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	applicationScopeWorkItemsRead  = "work_items:read"
	applicationScopeWorkItemsWrite = "work_items:write"

	participantsRecordVisibility = "participants"
	recordLinkOutbound           = "outbound"
	recordLinkInbound            = "inbound"
	businessLineNodeSuperAdmin   = "super_admin"

	actorRecordActionRolesSQL = `COALESCE((SELECT jsonb_agg(assignment.role_id) FROM record_role_assignments assignment
		WHERE (assignment.tenant_id, assignment.project_id, assignment.record_id, assignment.member_id)
			= (r.tenant_id, r.project_id, r.id, $4)), '[]'::jsonb)`

	recordHasNewWorkflowVersionSQL = `EXISTS (
		SELECT 1 FROM projects workflow_project
		JOIN project_record_flows workflow_pinned ON
			(workflow_pinned.tenant_id, workflow_pinned.project_id, workflow_pinned.config_revision, workflow_pinned.type_id, workflow_pinned.flow_key) =
			(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN project_record_flows workflow_available ON
			(workflow_available.tenant_id, workflow_available.project_id, workflow_available.config_revision, workflow_available.type_id, workflow_available.flow_key) =
			(r.tenant_id, r.project_id, COALESCE((SELECT revision FROM project_config_revisions
				WHERE (tenant_id, project_id) = (r.tenant_id, r.project_id)
				AND revision <= workflow_project.current_config_revision AND (revision = 1 OR definition_draft_revision IS NOT NULL)
				ORDER BY revision DESC LIMIT 1), 0), r.type_id, r.flow_key)
		WHERE (workflow_project.tenant_id, workflow_project.id) = (r.tenant_id, r.project_id)
			AND workflow_available.snapshot IS DISTINCT FROM workflow_pinned.snapshot
	)`

	recordColumns = `r.id, r.type_id, r.title, r.status, r.attributes, r.revision, COALESCE(t.owner_id::text, ''),
		COALESCE((SELECT jsonb_agg(a.member_id ORDER BY a.member_id) FROM record_assignees a
			WHERE (a.tenant_id, a.project_id, a.record_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb),
		COALESCE(to_char(r.planned_start_date, 'YYYY-MM-DD'), ''),
		COALESCE(to_char(r.planned_due_date, 'YYYY-MM-DD'), ''),
		r.estimate_minutes,
		COALESCE((SELECT jsonb_agg(d.predecessor_id ORDER BY d.predecessor_id) FROM task_dependencies d
			WHERE (d.tenant_id, d.project_id, d.task_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb), r.archived_at,
		r.flow_key, flow.snapshot,
		(SELECT jsonb_object_agg(roles.role_id, roles.member_ids) FROM (
			SELECT a.role_id, jsonb_agg(a.member_id ORDER BY a.member_id) AS member_ids FROM record_role_assignments a
			WHERE (a.tenant_id, a.project_id, a.record_id) = (r.tenant_id, r.project_id, r.id) GROUP BY a.role_id
		) roles), COALESCE(r.business_line_id, ''), r.inactive_role_ids, r.recovered_revision, ` + workitemtx.RecordDisplayCodeSQL + `, ` + recordHasNewWorkflowVersionSQL + `,
		r.terminated_at, COALESCE(r.terminated_by_member_id, ''), COALESCE(r.termination_reason_id, ''), COALESCE(r.termination_note, ''),
		r.frozen_at, COALESCE(r.frozen_by_member_id, ''), COALESCE(r.freeze_note, '')`

	recordFrom = ` FROM records r
		LEFT JOIN tasks t ON (t.tenant_id, t.project_id, t.id) = (r.tenant_id, r.project_id, r.id)
		JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)`

	recordQuery = `SELECT ` + recordColumns + recordFrom
)

func workItemActor(actor planningbiz.Actor) workitemmodel.Actor {
	return workitemmodel.Actor{
		Subject:        actor.Subject,
		SystemTenantID: actor.SystemTenantID,
		Bearer:         actor.Bearer,
		RequestID:      actor.RequestID,
	}
}

func workItemSchedule(schedule *planningbiz.Schedule) *workitemmodel.Schedule {
	if schedule == nil {
		return nil
	}
	copySchedule := &workitemmodel.Schedule{
		StartDate: schedule.StartDate,
		DueDate:   schedule.DueDate,
	}
	if schedule.EstimateMinutes != nil {
		minutes := *schedule.EstimateMinutes
		copySchedule.EstimateMinutes = &minutes
	}
	return copySchedule
}

type recordFieldGrant struct {
	roles  []string
	groups []string
}

type recordFieldAccess struct {
	id    string
	read  recordFieldGrant
	write recordFieldGrant
}

type planAccess struct {
	automationDates automationtx.Writer
	tx              *sql.Tx
	actor           planningbiz.Actor
	tenantOverride  string
	projectID       string
	admin           bool
	projectEditor   bool
	writing         bool
	// visibleOnly limits scheduling to the rows that the caller can see.
	visibleOnly  bool
	fieldCache   *authzread.FieldPolicyCache
	groupAccess  *authzread.ProjectGroups
	publications *publicationFacts
	workItem     workitemtx.Writer
	events       planningtx.ProjectEventWriter
}

func newPlanAccess(tx *sql.Tx, actor planningbiz.Actor, projectID string, workItem workitemtx.Writer, events planningtx.ProjectEventWriter, automationDates automationtx.Writer) planAccess {
	return planAccess{
		tx:              tx,
		actor:           actor,
		projectID:       projectID,
		fieldCache:      authzread.NewFieldPolicyCache(),
		groupAccess:     new(authzread.ProjectGroups),
		workItem:        workItem,
		events:          events,
		automationDates: automationDates,
	}
}

func newSystemPlanAccess(tx *sql.Tx, tenantID, projectID string, workItem workitemtx.Writer, events planningtx.ProjectEventWriter, automationDates automationtx.Writer) planAccess {
	return planAccess{
		tx:              tx,
		actor:           planningbiz.Actor{SystemTenantID: tenantID},
		tenantOverride:  tenantID,
		projectID:       projectID,
		admin:           true,
		fieldCache:      authzread.NewFieldPolicyCache(),
		groupAccess:     new(authzread.ProjectGroups),
		workItem:        workItem,
		events:          events,
		automationDates: automationDates,
	}
}

func (access planAccess) tenantID() string {
	if access.tenantOverride != "" {
		return access.tenantOverride
	}
	return access.actor.TenantID()
}

func planAccessFromContext(tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, workItem workitemtx.Writer, events planningtx.ProjectEventWriter, automationDates automationtx.Writer) planAccess {
	access := newPlanAccess(tx, ctxAccess.Actor, ctxAccess.ProjectID, workItem, events, automationDates)
	access.admin = ctxAccess.Admin
	access.projectEditor = ctxAccess.ProjectEditor
	access.writing = ctxAccess.Writing
	return access
}

func (access planAccess) workItemAccess() workitemmodel.AccessContext {
	return workitemmodel.AccessContext{
		Actor:         workItemActor(access.actor),
		ProjectID:     access.projectID,
		Admin:         access.admin,
		ProjectEditor: access.projectEditor,
		Writing:       access.writing,
	}
}

func (access planAccess) memberID() string {
	return actorMemberID(access.actor)
}

func (access planAccess) appendEvent(ctx context.Context, eventType, resourceType, resourceID string, revision int64, details any) error {
	if access.events == nil {
		return errors.New("planning project event writer is not configured")
	}
	return access.events.AppendProjectEvent(ctx, access.tx, access.actor, access.projectID, eventType, resourceType, resourceID, revision, details)
}

func (access planAccess) appendRecordEvent(ctx context.Context, record workitemmodel.Record, eventType string, details any) error {
	return access.appendEvent(ctx, eventType, "work_item", record.ID, record.Revision, details)
}

func (access planAccess) requireWorkItemPipeline() (workitemtx.RecordPipeline, error) {
	if access.workItem.RecordPipeline == nil {
		return nil, errors.New("planning workitem record pipeline is not configured")
	}
	return access.workItem.RecordPipeline, nil
}

func (access planAccess) requireWorkItemNodeReads() (workitemtx.RecordNodeReader, error) {
	if access.workItem.RecordNodeReads == nil {
		return nil, errors.New("planning workitem record node reader is not configured")
	}
	return access.workItem.RecordNodeReads, nil
}

func (access planAccess) requireWorkItemCommands() (workitemtx.RecordCommandWriter, error) {
	if access.workItem.RecordCommands == nil {
		return nil, errors.New("planning workitem record command writer is not configured")
	}
	return access.workItem.RecordCommands, nil
}

func automationContractActor(actor planningbiz.Actor) automationmodel.Actor {
	return automationmodel.Actor{
		TenantID:       actor.TenantID(),
		MemberID:       actor.MemberID(),
		RequestID:      actor.RequestID,
		AppID:          actor.ApplicationID(),
		InstallationID: actor.InstallationID(),
		TokenDigest:    actor.Bearer.TokenDigest(),
	}
}

func automationExecutionForActor(ctx context.Context, actor planningbiz.Actor) *automationtx.InstallationExecution {
	return automationtx.InstallationExecutionForActor(ctx, automationContractActor(actor))
}

func validApplicationActor(actor planningbiz.Actor) bool {
	return actor.Kind() == authz.Installation && actor.Bearer.Subject() == actor.Subject && actor.Bearer.TokenDigest() != [32]byte{}
}

func liveApplicationScopesForActor(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor) ([]string, error) {
	if !validApplicationActor(actor) {
		return nil, planningbiz.InvalidApplicationToken()
	}
	digest := actor.Bearer.TokenDigest()
	var rawScopes []byte
	err := tx.QueryRowContext(ctx, `SELECT array_to_json(t.scopes)
		FROM application_access_tokens t
		JOIN application_installations i ON (i.tenant_id, i.id) = (t.tenant_id, t.installation_id)
		JOIN applications a ON a.id = i.application_id
		WHERE t.digest = $1 AND t.expires_at > clock_timestamp() AND i.revoked_at IS NULL
		AND t.credential_revision = i.credential_revision AND t.scopes <@ i.authorized_scopes AND t.scopes <@ a.scopes
		AND i.tenant_id = $2 AND i.id = $3 AND i.application_id = $4`,
		digest[:], actor.TenantID(), actor.InstallationID(), actor.ApplicationID()).Scan(&rawScopes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, planningbiz.InvalidApplicationToken()
	}
	if err != nil {
		return nil, err
	}
	var scopes []string
	err = json.Unmarshal(rawScopes, &scopes)
	return scopes, err
}

func appInstallationAccess(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, requiredScope string, lock bool) error {
	if execution := importexporttx.ApplicationExecutionFrom(ctx); execution != nil {
		return execution.RequireInstallation(tx, actor.Subject, actor.Bearer.TokenDigest(), requiredScope, lock)
	}
	if !validApplicationActor(actor) {
		return planningbiz.InvalidApplicationToken()
	}
	if lock {
		var locked int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM application_installations
			WHERE tenant_id = $1 AND id = $2 AND application_id = $3 AND revoked_at IS NULL FOR UPDATE`,
			actor.TenantID(), actor.InstallationID(), actor.ApplicationID()).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return planningbiz.InvalidApplicationToken()
		}
		if err != nil {
			return err
		}
	}
	scopes, err := liveApplicationScopesForActor(ctx, tx, actor)
	if err != nil {
		return err
	}
	if requiredScope != "" && !slices.Contains(scopes, requiredScope) {
		return forbidden("insufficient_scope", "应用访问令牌未获得此权限")
	}
	return nil
}

type automationGrant struct {
	appID           string
	authorizationID int64
	projectRevision int64
}

const automationGrantFrom = ` FROM projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
	JOIN application_installations i ON (i.tenant_id, i.id) = (g.tenant_id, g.installation_id)
	WHERE p.tenant_id = $1 AND p.id = $2 AND project_scope_is_active(p.tenant_id, p.id)
	AND i.revoked_at IS NULL AND g.role = 'editor' AND $3::text[] <@ i.authorized_scopes`

func readAutomationGrant(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64) (automationGrant, error) {
	var grant automationGrant
	err := tx.QueryRowContext(ctx, `SELECT i.application_id, g.authorization_id, COALESCE(p.current_config_revision, 0)`+automationGrantFrom+
		` AND i.id = $4 AND ($5::bigint = 0 OR g.authorization_id = $5)`,
		tenantID, projectID, automationmodel.ExecutorScopes(), installationID, authorizationID).
		Scan(&grant.appID, &grant.authorizationID, &grant.projectRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return automationGrant{}, automationmodel.AuthorityUnavailable()
	}
	return grant, err
}

func automationProjectAccess(ctx context.Context, execution *automationtx.InstallationExecution, tx *sql.Tx, actor planningbiz.Actor, projectID, scope string) (int64, error) {
	if !execution.MatchesProject(tx, automationContractActor(actor), projectID) ||
		(scope != "" && scope != applicationScopeWorkItemsRead && scope != applicationScopeWorkItemsWrite) {
		return 0, automationmodel.AuthorityUnavailable()
	}
	grant, err := readAutomationGrant(ctx, tx, actor.TenantID(), projectID, actor.InstallationID(), execution.AuthorizationID)
	if err == nil && grant.appID != actor.ApplicationID() {
		return 0, automationmodel.AuthorityUnavailable()
	}
	return grant.projectRevision, err
}

func applicationProjectRevision(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, scope string, write bool) (int64, error) {
	if execution := automationExecutionForActor(ctx, actor); execution != nil {
		if write {
			return 0, automationmodel.AuthorityUnavailable()
		}
		return automationProjectAccess(ctx, execution, tx, actor, projectID, scope)
	}
	if execution := importexporttx.ApplicationExecutionFrom(ctx); execution != nil {
		if err := execution.RequireProject(tx, actor.Subject, actor.Bearer.TokenDigest(), projectID, write); err != nil {
			return 0, err
		}
	}
	found := true
	if write {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT p.id FROM projects p JOIN application_project_grants g
			ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
			WHERE p.tenant_id = $1 AND p.id = $2 AND project_scope_is_active(p.tenant_id,p.id) AND g.installation_id = $3 FOR UPDATE OF p`,
			actor.TenantID(), projectID, actor.InstallationID()).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		found = err == nil
	}
	if err := appInstallationAccess(ctx, tx, actor, scope, write && found); err != nil {
		return 0, err
	}
	if !found {
		return 0, planningbiz.Missing("project_not_found", "项目不存在或无法访问")
	}
	var revision int64
	var role string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(p.current_config_revision, 0), grant_role.role
		FROM active_projects p JOIN application_project_grants grant_role
			ON (grant_role.tenant_id, grant_role.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $2 AND grant_role.installation_id = $3`,
		actor.TenantID(), projectID, actor.InstallationID()).Scan(&revision, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, planningbiz.Missing("project_not_found", "项目不存在或无法访问")
	}
	if err != nil {
		return 0, err
	}
	if write && role != "editor" {
		return 0, forbidden("project_read_only", "当前应用没有项目写权限")
	}
	return revision, nil
}

func projectRevisionForScope(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, applicationScope string, write bool) (int64, error) {
	if actor.IsApplication() && applicationScope != "" {
		return applicationProjectRevision(ctx, tx, actor, projectID, applicationScope, write)
	}
	revision, _, err := projectAccessWithRoleTx(ctx, tx, actor, projectID, write)
	return revision, err
}

func recordAuthorizationContext(tx *sql.Tx, actor planningbiz.Actor, projectID, permissionID string) (authz.Context[sql.Tx], error) {
	if actor.Subject == (authz.Subject{}) {
		if actor.IsApplication() {
			return authz.Context[sql.Tx]{}, planningbiz.InvalidApplicationToken()
		}
		return authz.Context[sql.Tx]{}, planningbiz.Missing("project_not_found", "项目不存在或无法访问")
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context[sql.Tx]{}, planningbiz.Missing("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, actor.Subject, actor.TenantID(), projectID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
	}
	return scope, err
}

func (s *Service) loadPlanAccess(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string) (planAccess, error) {
	access := newPlanAccess(tx, actor, projectID, s.workItemWriter(), s.projectEvents, s.automationDates)
	if actor.IsApplication() {
		_, err := applicationProjectRevision(ctx, tx, actor, projectID, "", false)
		return access, err
	}
	_, role, err := projectAccessWithRoleTx(ctx, tx, actor, projectID, false)
	access.admin = role == "admin"
	access.projectEditor = role == "editor"
	return access, err
}

func (s *Service) loadPlanWriteAccess(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string) (planAccess, error) {
	access, err := s.loadPlanAccess(ctx, tx, actor, projectID)
	access.writing = true
	return access, err
}

func (s *Service) authorizeRecordResourceRead(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, permissionID string) (planAccess, int64, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, permissionID)
	if err != nil {
		return planAccess{}, 0, err
	}
	access := newPlanAccess(scope.Transaction(), actor, scope.ProjectID(), s.workItemWriter(), s.projectEvents, s.automationDates)
	if scope.Subject().Kind() == authz.Installation {
		revision, err := applicationProjectRevision(ctx, tx, actor, projectID, scope.Permission().InstallationScope, false)
		return access, revision, err
	}
	revision, role, err := projectAccessWithRoleTx(ctx, tx, actor, projectID, false)
	access.admin = role == "admin"
	access.projectEditor = role == "editor"
	return access, revision, err
}

func (s *Service) writeProjectWithTenantGuard(ctx context.Context, actor planningbiz.Actor, projectID, applicationScope string, guardTenant bool, fn func(*sql.Tx, int64) error) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		revision, err := lockPlanProjectRevision(ctx, tx, actor, projectID, applicationScope, guardTenant)
		if err != nil {
			return err
		}
		return fn(tx, revision)
	})
}

func lockPlanProjectRevision(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, applicationScope string, guardTenant bool) (int64, error) {
	if guardTenant {
		if err := lockTenantDirectoryTx(ctx, tx, actor.TenantID(), false); err != nil {
			return 0, err
		}
	}
	revision, err := projectRevisionForScope(ctx, tx, actor, projectID, applicationScope, true)
	if err != nil {
		return 0, err
	}
	if revision == 0 {
		return 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	return revision, nil
}

func lockTenantAdminSubject(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor) (authz.Subject, error) {
	if actor.MemberID() == "" || actor.IsApplication() {
		return authz.Subject{}, tenantAdminRequired()
	}
	if err := lockTenantDirectoryTx(ctx, tx, actor.TenantID(), false); err != nil {
		return authz.Subject{}, err
	}
	if err := authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), actor.MemberID()); err != nil {
		return authz.Subject{}, err
	}
	var grantMemberID string
	err := tx.QueryRowContext(ctx, `SELECT member_id FROM tenant_admins
		WHERE (tenant_id, member_id) = ($1, $2) FOR SHARE`, actor.TenantID(), actor.MemberID()).Scan(&grantMemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return authz.Subject{}, tenantAdminRequired()
	}
	if err != nil {
		return authz.Subject{}, err
	}
	if err := requireTenantAdminTx(ctx, tx, actor.Subject); err != nil {
		return authz.Subject{}, err
	}
	return actor.Subject, nil
}

func requireCompleteProjectTenantAdmin(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, write bool, denied error) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	var err error
	if write {
		_, err = lockTenantAdminSubject(ctx, tx, actor)
	} else {
		err = requireTenantAdminTx(ctx, tx, actor.Subject)
	}
	var problem *errs.Error
	if errors.As(err, &problem) && problem.Code == "tenant_admin_required" {
		return denied
	}
	return err
}

func requireCompleteProjectAdmin(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string, lock bool, denied error) (int64, error) {
	revision, role, err := projectRoleAccessTx(ctx, tx, actor, projectID, lock)
	return completeProjectAdminRevision(revision, role, err, denied)
}

func completeProjectAdminRevision(revision int64, role string, err, denied error) (int64, error) {
	if err != nil {
		return 0, err
	}
	if role != "admin" {
		return 0, denied
	}
	if revision == 0 {
		return 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	return revision, nil
}

func (s *Service) writeCompleteProject(ctx context.Context, actor planningbiz.Actor, projectID string, denied error, command func(planAccess, int64) error) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := requireCompleteProjectTenantAdmin(ctx, tx, actor, true, denied); err != nil {
			return err
		}
		revision, err := requireCompleteProjectAdmin(ctx, tx, actor, projectID, true, denied)
		if err != nil {
			return err
		}
		access := newPlanAccess(tx, actor, projectID, s.workItemWriter(), s.projectEvents, s.automationDates)
		access.admin, access.writing = true, true
		return command(access, revision)
	})
}

func authorizePlanTopology(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, write bool) (context.Context, error) {
	denied := planningmodel.PlanTopologyAuthorityRequired()
	if actor.IsApplication() {
		return ctx, denied
	}
	if err := requireCompleteProjectTenantAdmin(ctx, tx, actor, write, denied); err != nil {
		return ctx, err
	}
	if actor.Subject == (authz.Subject{}) {
		return ctx, denied
	}
	scope, err := authz.NewTenantContext(tx, actor.Subject, actor.TenantID(), planningmodel.PlanTopologyManagePermission)
	if err != nil {
		return ctx, err
	}
	return planningtx.WithPlanTopologyContext(ctx, scope), nil
}

func requirePlanTopology(ctx context.Context, tx *sql.Tx, tenantID string) error {
	return planningtx.RequirePlanTopology(ctx, tx, tenantID)
}

func recordReadLifecycle(activeOnly bool) authzsql.Lifecycle {
	if activeOnly {
		return authzsql.Active
	}
	return authzsql.NotDeleted
}

func (access planAccess) requireVisible(ctx context.Context, recordID string) error {
	return access.requireRecordVisibility(ctx, recordID, false)
}

func (access planAccess) requireRecordVisibility(ctx context.Context, recordID string, activeOnly bool) error {
	lifecycle := recordReadLifecycle(activeOnly)
	if access.writing && !access.admin && !access.actor.IsApplication() {
		return access.requireWritableRecordVisibility(ctx, recordID, lifecycle)
	}
	return access.checkRecordVisibility(ctx, recordID, lifecycle)
}

func (access planAccess) checkRecordVisibility(ctx context.Context, recordID string, lifecycle authzsql.Lifecycle) error {
	if !validWorkItemID(recordID) {
		return invisibleRecord()
	}
	var visible bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), lifecycle)+`)`,
		access.actor.TenantID(), access.projectID, recordID, access.memberID(), access.admin).Scan(&visible)
	if err == nil && !visible {
		return invisibleRecord()
	}
	return err
}

func (access planAccess) requireWritableRecordVisibility(ctx context.Context, recordID string, lifecycle authzsql.Lifecycle) error {
	if !validWorkItemID(recordID) {
		return invisibleRecord()
	}
	var raw []byte
	err := access.tx.QueryRowContext(ctx, `SELECT to_jsonb(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`) FROM records r
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Ref("false"), lifecycle),
		access.actor.TenantID(), access.projectID, recordID, access.memberID()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return invisibleRecord()
	}
	if err != nil {
		return err
	}
	var groups []string
	if err := json.Unmarshal(raw, &groups); err != nil {
		return err
	}
	if len(groups) == 0 {
		return nil
	}
	if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
		return err
	}
	return access.checkRecordVisibility(ctx, recordID, lifecycle)
}

func (access planAccess) lockRecordVisibilityGroups(ctx context.Context, groups []string) error {
	if len(groups) == 0 || access.actor.IsApplication() {
		return nil
	}
	_qRows, _qErr := access.tx.QueryContext(ctx, `SELECT g.id FROM tenant_permission_groups g WHERE g.tenant_id = $1 AND g.id = ANY($2::text[])
		AND (g.space_id IS NULL OR g.space_id = (
			SELECT p.space_id FROM projects p WHERE (p.tenant_id, p.id) = ($1, $3)
		))
		ORDER BY g.id FOR SHARE OF g`, access.actor.TenantID(), groups, access.projectID)
	_, err := scanRows(_qRows, _qErr, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	return err
}

func matchesPermissionGroup(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, spaceID string, ids []string, lock bool) (bool, error) {
	return authzread.MatchesPermissionGroup(ctx, tx, actor.Subject, projectID, spaceID, ids, lock)
}

func (access planAccess) matchesGroups(ctx context.Context, groups []string, lock bool) (bool, error) {
	if len(groups) == 0 || access.memberID() == "" {
		return false, nil
	}
	if lock {
		return matchesPermissionGroup(ctx, access.tx, access.actor, access.projectID, "", groups, true)
	}
	if access.groupAccess == nil {
		access.groupAccess = new(authzread.ProjectGroups)
	}
	return access.groupAccess.Matches(ctx, access.tx, access.actor.Subject, access.projectID, groups)
}

func convertPlanFieldPolicies(raw map[string]authzread.FieldPolicy) map[string]recordFieldAccess {
	policy := make(map[string]recordFieldAccess, len(raw))
	for id, item := range raw {
		policy[id] = recordFieldAccess{
			id:    id,
			read:  recordFieldGrant{roles: item.ReadRoles, groups: item.ReadGroups},
			write: recordFieldGrant{roles: item.WriteRoles, groups: item.WriteGroups},
		}
	}
	return policy
}

func (access planAccess) fieldPolicies(ctx context.Context, typeID string) (map[string]recordFieldAccess, error) {
	raw, err := authzread.ActiveFieldPolicies(ctx, access.tx, access.fieldCache, access.actor.TenantID(), access.projectID, typeID)
	if err != nil {
		return nil, err
	}
	return convertPlanFieldPolicies(raw), nil
}

func (access planAccess) fieldPoliciesFor(ctx context.Context, typeID string, candidateIDs []string) (map[string]recordFieldAccess, error) {
	raw, err := authzread.EffectiveFieldPolicies(ctx, access.tx, access.fieldCache, access.actor.TenantID(), access.projectID, typeID, candidateIDs)
	if err != nil {
		return nil, err
	}
	return convertPlanFieldPolicies(raw), nil
}

func (access planAccess) allowsField(ctx context.Context, record workitemmodel.Record, grant recordFieldGrant, lock bool) (bool, error) {
	if access.admin || (len(grant.roles) == 0 && len(grant.groups) == 0) {
		return true, nil
	}
	memberID := access.memberID()
	if memberID != "" && slices.ContainsFunc(grant.roles, func(id string) bool {
		return slices.Contains(record.RoleAssignments[id], memberID)
	}) {
		return true, nil
	}
	return access.matchesGroups(ctx, grant.groups, lock)
}

func (access planAccess) allowsFieldWrite(ctx context.Context, record workitemmodel.Record, field recordFieldAccess, lock bool) (bool, error) {
	allowed, err := access.allowsField(ctx, record, field.read, lock)
	if err != nil || !allowed {
		return allowed, err
	}
	return access.allowsField(ctx, record, field.write, lock)
}

func (access planAccess) readableFieldIDs(ctx context.Context, record workitemmodel.Record) (map[string]bool, error) {
	if access.admin {
		return nil, nil
	}
	keys := make([]string, 0, len(record.Values))
	for id := range record.Values {
		keys = append(keys, id)
	}
	fields, err := access.fieldPoliciesFor(ctx, record.TypeID, keys)
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool, len(fields))
	for id, field := range fields {
		allowed, err := access.allowsField(ctx, record, field.read, false)
		if err != nil {
			return nil, err
		}
		if allowed {
			readable[id] = true
		}
	}
	return readable, nil
}

type recordActionAccess struct {
	policy          configmodel.WorkItemActionPolicy
	creatorMemberID string
}

func (access planAccess) loadRecordActionAccess(ctx context.Context, recordID string) (recordActionAccess, error) {
	if access.admin {
		return recordActionAccess{}, nil
	}
	return access.loadCurrentRecordActionAccess(ctx, recordID)
}

func (access planAccess) loadCurrentRecordActionAccess(ctx context.Context, recordID string) (recordActionAccess, error) {
	var action recordActionAccess
	var raw []byte
	err := access.tx.QueryRowContext(ctx, `SELECT kind.action_policy, COALESCE(r.created_by_member_id, '')
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.id=$3`, access.actor.TenantID(), access.projectID, recordID).
		Scan(&raw, &action.creatorMemberID)
	if err == nil && len(raw) != 0 {
		err = json.Unmarshal(raw, &action.policy)
	}
	return action, err
}

func (action recordActionAccess) require(ctx context.Context, access planAccess, record workitemmodel.Record, rule *configmodel.WorkItemActionRule, lockGroups bool) error {
	allowed, err := action.allows(ctx, access, record, rule, lockGroups)
	if err != nil {
		return err
	}
	if !allowed {
		return recordActionForbidden()
	}
	return nil
}

func (action recordActionAccess) allows(ctx context.Context, access planAccess, record workitemmodel.Record, rule *configmodel.WorkItemActionRule, lockGroups bool) (bool, error) {
	return action.allowsAction(ctx, access, record, rule, lockGroups, false)
}

func (action recordActionAccess) allowsAction(ctx context.Context, access planAccess, record workitemmodel.Record, rule *configmodel.WorkItemActionRule, lockGroups, viewerGroups bool) (bool, error) {
	return action.allowsActionWithGroups(access, record, rule, viewerGroups, func(groups []string) (bool, error) {
		return matchesPermissionGroup(ctx, access.tx, access.actor, access.projectID, "", groups, lockGroups)
	})
}

func (action recordActionAccess) allowsActionWithGroups(access planAccess, record workitemmodel.Record, rule *configmodel.WorkItemActionRule, viewerGroups bool, matchGroups func([]string) (bool, error)) (bool, error) {
	if access.admin || rule == nil {
		return true, nil
	}
	if access.actor.IsApplication() {
		return rule.Applications, nil
	}
	memberID := access.actor.MemberID()
	if memberID == "" {
		return false, nil
	}
	if (rule.ProjectEditors && access.projectEditor) || (rule.Creator && action.creatorMemberID == memberID) ||
		(rule.Assignees && slices.Contains(record.AssigneeIDs, memberID)) ||
		slices.ContainsFunc(rule.RoleIDs, func(roleID string) bool { return slices.Contains(record.RoleAssignments[roleID], memberID) }) {
		return true, nil
	}
	if !access.projectEditor && !viewerGroups {
		return false, nil
	}
	return matchGroups(rule.GroupIDs)
}

func scanRecord(row scanner) (workitemmodel.Record, error) {
	var result workitemmodel.Record
	var values, assignees, predecessors, flow, roles, inactiveRoleIDs []byte
	var schedule workitemmodel.Schedule
	var minutes sql.NullInt32
	var recoveredRevision int64
	var terminatedAt, frozenAt *time.Time
	var terminatedBy, terminationReason, terminationNote, frozenBy, freezeNote string
	if err := row.Scan(&result.ID, &result.TypeID, &result.Title, &result.Status, &values, &result.Revision,
		&result.OwnerID, &assignees, &schedule.StartDate, &schedule.DueDate, &minutes, &predecessors, &result.ArchivedAt,
		&result.WorkflowID, &flow,
		&roles, &result.BusinessLineID, &inactiveRoleIDs, &recoveredRevision,
		&result.DisplayCode, &result.HasNewWorkflowVersion,
		&terminatedAt, &terminatedBy, &terminationReason, &terminationNote,
		&frozenAt, &frozenBy, &freezeNote); err != nil {
		return workitemmodel.Record{}, err
	}
	result.SetRecoveredRevision(recoveredRevision)
	if result.ArchivedAt != nil {
		archivedAt := result.ArchivedAt.UTC()
		result.ArchivedAt = &archivedAt
	}
	if terminatedAt != nil {
		at := terminatedAt.UTC()
		result.Termination = &workitemmodel.RecordTermination{
			At:       at,
			MemberID: terminatedBy,
			ReasonID: terminationReason,
			Note:     terminationNote,
		}
	}
	if frozenAt != nil {
		at := frozenAt.UTC()
		result.Freeze = &workitemmodel.RecordFreeze{
			At:       at,
			MemberID: frozenBy,
			Note:     freezeNote,
		}
	}
	if err := json.Unmarshal(values, &result.Values); err != nil {
		return workitemmodel.Record{}, err
	}
	if err := json.Unmarshal(assignees, &result.AssigneeIDs); err != nil {
		return workitemmodel.Record{}, err
	}
	if err := json.Unmarshal(predecessors, &result.PredecessorIDs); err != nil {
		return workitemmodel.Record{}, err
	}
	if minutes.Valid {
		value := int(minutes.Int32)
		schedule.EstimateMinutes = &value
	}
	if schedule.StartDate != "" || schedule.DueDate != "" || schedule.EstimateMinutes != nil {
		result.Schedule = &schedule
	}
	if len(roles) > 0 {
		if err := json.Unmarshal(roles, &result.RoleAssignments); err != nil {
			return workitemmodel.Record{}, err
		}
	}
	if len(inactiveRoleIDs) > 0 {
		var inactive []string
		if err := json.Unmarshal(inactiveRoleIDs, &inactive); err != nil {
			return workitemmodel.Record{}, err
		}
		result.SetInactiveRoleIDs(inactive)
	}
	var snapshot workitemmodel.RecordFlowSnapshot
	if err := json.Unmarshal(flow, &snapshot); err != nil {
		return workitemmodel.Record{}, err
	}
	snapshot.Apply(&result, result.WorkflowID)
	return result, nil
}

func findRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (workitemmodel.Record, error) {
	return lookupRecord(ctx, tx, tenantID, projectID, recordID, false)
}

func requireRecordMutable(record workitemmodel.Record) error {
	return workitemmodel.RequireRecordMutable(record.Termination != nil, record.Freeze != nil)
}

func (action recordActionAccess) requireUpdate(ctx context.Context, access planAccess, record workitemmodel.Record, lockGroups bool) error {
	if err := action.require(ctx, access, record, action.policy.Update, lockGroups); err != nil {
		return err
	}
	return requireRecordMutable(record)
}

func lookupRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includeArchived bool) (workitemmodel.Record, error) {
	if !validWorkItemID(recordID) {
		return workitemmodel.Record{}, invisibleRecord()
	}
	lifecycle := authzsql.Active
	if includeArchived {
		lifecycle = authzsql.NotDeleted
	}
	row := tx.QueryRowContext(ctx, recordQuery+` WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
		authzsql.RecordLifecycle(authzsql.Table("r"), lifecycle), tenantID, projectID, recordID)
	result, err := scanRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return workitemmodel.Record{}, invisibleRecord()
	}
	return result, err
}

func loadProjectDefinitionSnapshot(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64) (configmodel.ProjectDefinition, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)`, tenantID, projectID, configRevision).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return configmodel.ProjectDefinition{}, conflict("project_unpublished", "项目配置尚未发布")
	}
	if err != nil {
		return configmodel.ProjectDefinition{}, err
	}
	var definition configmodel.ProjectDefinition
	if err := json.Unmarshal(raw, &definition); err != nil {
		return configmodel.ProjectDefinition{}, err
	}
	return definition, nil
}

const (
	accessibleProjectsAppCTE = `accessible_projects AS NOT MATERIALIZED (
			SELECT p.id, p.name, p.space_id, p.current_config_revision, false AS admin, g.role = 'editor' AS editor
			FROM active_projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
			WHERE p.tenant_id = $1 AND g.installation_id = $2 AND p.current_config_revision IS NOT NULL)`
	accessibleProjectsMemberCTE = `accessible_projects AS NOT MATERIALIZED (
		SELECT p.id, p.name, p.space_id, p.current_config_revision, m.role = 'admin' AS admin, m.role IN ('admin', 'editor') AS editor
		FROM active_projects p JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND m.member_id = $2 AND p.current_config_revision IS NOT NULL)`
)

func visiblePlanTaskRoot(ctx context.Context, access planAccess, recordID string) (string, error) {
	var rootID string
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE owners(id, owner_id, path) AS (
		SELECT t.id,t.owner_id,ARRAY[t.id]
		FROM tasks t WHERE (t.tenant_id,t.project_id,t.id)=($1,$2,$3)
		UNION ALL
		SELECT r.id,t.owner_id,owners.path||r.id
		FROM owners JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,owners.owner_id)
		LEFT JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.id)
		WHERE r.archived_at IS NULL AND NOT r.id=ANY(owners.path) AND cardinality(owners.path)<$6
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+`
	) SELECT id FROM owners WHERE owner_id IS NULL`, access.actor.TenantID(), access.projectID, recordID,
		access.memberID(), access.admin, planningmodel.MaxRecordPlanDescendants+1).Scan(&rootID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return rootID, err
}

func missingCrossProjectPlanDependency() error {
	return planningbiz.Missing("cross_project_plan_dependency_not_found", "跨项目依赖的计划活动不存在或无法访问")
}

func requireCrossProjectPlanEndpoint(ctx context.Context, access planAccess, rootID string, endpoint planningmodel.PlanActivityEndpoint) error {
	return requireCrossProjectPlanEndpointWithArchive(ctx, access, rootID, endpoint, false)
}

func requireCrossProjectPlanEndpointWithArchive(ctx context.Context, access planAccess, rootID string, endpoint planningmodel.PlanActivityEndpoint, allowArchivedRoot bool) error {
	if !validWorkItemID(rootID) {
		return missingCrossProjectPlanDependency()
	}
	if err := access.requireRecordVisibility(ctx, rootID, !allowArchivedRoot); err != nil {
		return err
	}
	var rootHasOwner bool
	if err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks
		WHERE (tenant_id,project_id,id)=($1,$2,$3) AND owner_id IS NOT NULL)`,
		access.actor.TenantID(), access.projectID, rootID).Scan(&rootHasOwner); err != nil {
		return err
	}
	if endpoint.NodeID != "" {
		if rootHasOwner {
			topRoot, err := visiblePlanTaskRoot(ctx, access, rootID)
			if err != nil {
				return err
			}
			if topRoot == "" {
				return missingCrossProjectPlanDependency()
			}
			if err := access.requireRecordVisibility(ctx, topRoot, true); err != nil {
				return err
			}
			if err := access.requirePlanTaskEndpoints(ctx, topRoot, []string{rootID}); err != nil {
				return err
			}
		}
		return access.requirePlanActivityEndpoints(ctx, rootID, []planningmodel.PlanActivityEndpoint{endpoint})
	}
	if rootHasOwner {
		return missingCrossProjectPlanDependency()
	}
	return access.requirePlanTaskEndpoints(ctx, rootID, []string{endpoint.RecordID})
}

type crossProjectPlanEndpointReader struct {
	tx                            *sql.Tx
	actor                         planningbiz.Actor
	workItem                      workitemtx.Writer
	events                        planningtx.ProjectEventWriter
	anchorProjectID, anchorRootID string
	visibility                    map[CrossProjectPlanEndpoint]bool
}

func (reader crossProjectPlanEndpointReader) visible(ctx context.Context, ref CrossProjectPlanEndpoint, endpoint planningmodel.PlanActivityEndpoint, admin bool) (bool, error) {
	if visible, cached := reader.visibility[ref]; cached {
		return visible, nil
	}
	access := newPlanAccess(reader.tx, reader.actor, ref.ProjectID, reader.workItem, reader.events, nil)
	access.admin = admin
	allowArchivedRoot := !reader.actor.IsApplication() &&
		ref.ProjectID == reader.anchorProjectID && ref.RootRecordID == reader.anchorRootID
	err := requireCrossProjectPlanEndpointWithArchive(ctx, access, ref.RootRecordID, endpoint, allowArchivedRoot)
	var domain *errs.Error
	if err != nil && (!errors.As(err, &domain) || domain.Status != http.StatusNotFound) {
		return false, err
	}
	reader.visibility[ref] = err == nil
	return err == nil, nil
}

func configuredRecordPlanDraftPermissions(flow *workitemmodel.RecordFlowSnapshot) *configmodel.ProjectPlanDraftPermissions {
	if flow == nil || flow.NodeFlow == nil {
		return nil
	}
	return flow.NodeFlow.PlanDraftPermissions
}

func recordPlanDraftPermissions(_ context.Context, access planAccess, root workitemmodel.Record, flow *workitemmodel.RecordFlowSnapshot) (canEdit, canPublish bool, err error) {
	policy := configuredRecordPlanDraftPermissions(flow)
	if policy == nil || access.admin {
		return true, true, nil
	}
	if access.actor.IsApplication() {
		return false, false, nil
	}
	inactive := root.InactiveRoleIDs()
	isMemberOf := func(ids []string) bool {
		return slices.ContainsFunc(ids, func(id string) bool {
			return !slices.Contains(inactive, id) && slices.Contains(root.RoleAssignments[id], access.memberID())
		})
	}
	canPublish = isMemberOf(policy.PublishRoleIDs)
	return canPublish || isMemberOf(policy.EditRoleIDs), canPublish, nil
}

func recordPlanDraftPublishForbidden() error {
	return forbidden("record_plan_draft_publish_forbidden", "当前身份无权发布计划表变更")
}

func requireRecordPlanLivePublication(ctx context.Context, access planAccess, root workitemmodel.Record, flow *workitemmodel.RecordFlowSnapshot) error {
	_, canPublish, err := recordPlanDraftPermissions(ctx, access, root, flow)
	if err == nil && !canPublish {
		return recordPlanDraftPublishForbidden()
	}
	return err
}

func requirePinnedRecordPlanLivePublication(ctx context.Context, access planAccess, root workitemmodel.Record) error {
	if !root.HasNodeFlow || access.admin {
		return nil
	}
	flow, err := access.publicationFlow(ctx, root.ID)
	if err != nil {
		return err
	}
	return requireRecordPlanLivePublication(ctx, access, root, flow)
}

func validateRecordMilestoneSchedule(schedule *planningbiz.Schedule) error {
	if schedule == nil {
		return nil
	}
	if schedule.StartDate != "" || schedule.DueDate == "" || !planningbiz.ValidScheduleDate(schedule.DueDate) || schedule.EstimateMinutes != nil {
		return planningbiz.Invalid("invalid_record_milestone_schedule", "里程碑节点只可填写有效的截止日期")
	}
	return nil
}

func recordMilestoneDateConflict() error {
	return conflict("record_milestone_date_conflict", "里程碑截止日期与所属任务排期冲突")
}

func validateRecordMilestoneDue(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID, dueDate string) error {
	if dueDate == "" {
		return nil
	}
	var overdue bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM records r
		JOIN record_node_task_bindings binding ON `+planningtx.CurrentRecordTaskNodeScopeSQL+`
		JOIN records task ON (task.tenant_id,task.project_id,task.id)
			= (binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id,binding.owner_node_id)=($1,$2,$3,$4)
			AND task.archived_at IS NULL AND task.deleted_at IS NULL AND task.planned_due_date > $5::date
	)`, tenantID, projectID, recordID, nodeID, dueDate).Scan(&overdue)
	if err != nil {
		return err
	}
	if overdue {
		return recordMilestoneDateConflict()
	}
	return nil
}

func validateRecordPlanMilestoneSchedules(ctx context.Context, access planAccess, recordID string, entries []RecordPlanNodeSchedule) error {
	if len(entries) == 0 {
		return nil
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return err
	}
	flow, err := reader.RecordNodeFlowTx(ctx, access.tx, access.tenantID(), access.projectID, recordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return err
	}
	schedules := indexBy(entries, func(entry RecordPlanNodeSchedule) string { return entry.NodeID })
	for _, node := range flow.NodeFlow.Nodes {
		entry, found := schedules[node.ID]
		if !node.Milestone || !found {
			continue
		}
		if err := validateRecordMilestoneSchedule(&entry.Schedule); err != nil {
			return err
		}
		if err := validateRecordMilestoneDue(ctx, access.tx, access.tenantID(), access.projectID, recordID, node.ID, entry.Schedule.DueDate); err != nil {
			return err
		}
	}
	return nil
}

func canManageRestrictedRecordNode(ctx context.Context, access planAccess, record workitemmodel.Record) (bool, error) {
	if access.admin {
		return true, nil
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return false, err
	}
	role, err := reader.ResolveBusinessLineNodeGrantTx(ctx, access.tx, access.workItemAccess(), record)
	return role == businessLineNodeSuperAdmin, err
}

func followerRecycleLinkVisible(ctx context.Context, access planAccess, recordID string) (bool, error) {
	if access.admin || !access.projectEditor {
		return access.admin, nil
	}
	if err := access.checkRecordVisibility(ctx, recordID, authzsql.Deleted); err != nil {
		var denied *errs.Error
		if errors.As(err, &denied) && (denied.Status == 403 || denied.Status == 404) {
			return false, nil
		}
		return false, err
	}
	record, err := scanRecord(access.tx.QueryRowContext(ctx, recordQuery+`
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted),
		access.actor.TenantID(), access.projectID, recordID))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return false, err
	}
	if action.policy.Recover == nil {
		return false, nil
	}
	err = action.require(ctx, access, record, action.policy.Recover, access.writing)
	var denied *errs.Error
	if errors.As(err, &denied) && (denied.Status == 403 || denied.Status == 404) {
		return false, nil
	}
	return err == nil, err
}

func memberNotificationNodeLinkVisible(ctx context.Context, access planAccess, recordID string, node configmodel.ProjectWorkflowNode) (bool, error) {
	if !node.Restricted || access.admin {
		return true, nil
	}
	if !access.projectEditor {
		return false, nil
	}
	record, err := lookupRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID, !access.writing && !access.actor.IsApplication())
	if err != nil {
		return false, err
	}
	manages, err := canManageRestrictedRecordNode(ctx, access, record)
	if err != nil || manages {
		return manages, err
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return false, err
	}
	var explicit []string
	if node.AssigneeMode != workitemmodel.NodeAssigneeModeRoleLinked {
		sets, err := reader.LoadRecordNodeAssigneeSetsTx(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
		if err != nil {
			return false, err
		}
		explicit = sets[node.ID]
	}
	assignees, _, err := reader.ResolveRecordNodeAssigneesTx(ctx, access.tx, access.actor.TenantID(), access.projectID,
		recordID, record.RoleAssignments, node, explicit)
	return assignees[access.actor.MemberID()], err
}

func planDeliverableRelationApplies(port configmodel.ProjectPlanDeliverableRelation, relation configmodel.Relation, typeID string) bool {
	return relation.ID != "" && ((port.Direction == recordLinkOutbound && relation.SourceTypeID == typeID) ||
		(port.Direction == recordLinkInbound && relation.TargetTypeID == typeID))
}

func planDeliverableConclusionAccepts(requirement, outcome string) bool {
	switch requirement {
	case "passed":
		return outcome == workitemmodel.NodeConclusionPassed
	case "not_failed":
		return outcome == workitemmodel.NodeConclusionPassed || outcome == workitemmodel.NodeConclusionNeutral
	}
	return true
}

type recordFormAccess struct {
	revision int64
	role     string
	canEdit  bool
}

func authorizeRecordFormAccess(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, scope string, create bool) (recordFormAccess, error) {
	if !actor.IsApplication() {
		revision, role, err := projectRoleAccessTx(ctx, tx, actor, projectID, false)
		if err == nil && create && role == "viewer" {
			err = forbidden("project_read_only", "当前成员没有项目写权限")
		}
		return recordFormAccess{revision: revision, role: role, canEdit: role != "viewer"}, err
	}
	revision, err := applicationProjectRevision(ctx, tx, actor, projectID, scope, false)
	if err != nil {
		return recordFormAccess{}, err
	}
	var canEdit bool
	if err := tx.QueryRowContext(ctx, `SELECT role = 'editor' FROM application_project_grants
		WHERE tenant_id = $1 AND project_id = $2 AND installation_id = $3`, actor.TenantID(), projectID, actor.InstallationID()).Scan(&canEdit); err != nil {
		return recordFormAccess{}, err
	}
	if create && !canEdit {
		return recordFormAccess{}, forbidden("project_read_only", "当前应用没有项目写权限")
	}
	if !create && canEdit {
		if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsWrite, false); err != nil {
			var domain *errs.Error
			if errors.As(err, &domain) && domain.Code == "insufficient_scope" {
				return recordFormAccess{revision: revision}, nil
			}
			return recordFormAccess{}, err
		}
	}
	return recordFormAccess{revision: revision, canEdit: canEdit}, nil
}

func (s *Service) authorizePlanRecordRead(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, permissionID string) (planAccess, recordFormAccess, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, permissionID)
	if err != nil {
		return planAccess{}, recordFormAccess{}, err
	}
	form, err := authorizeRecordFormAccess(ctx, scope.Transaction(), actor, scope.ProjectID(), scope.Permission().InstallationScope, false)
	if err != nil {
		return planAccess{}, recordFormAccess{}, err
	}
	access := newPlanAccess(scope.Transaction(), actor, scope.ProjectID(), s.workItemWriter(), s.projectEvents, s.automationDates)
	access.admin, access.projectEditor = form.role == "admin", form.role == "editor"
	return access, form, nil
}

func requireRecordSchedulePublication(ctx context.Context, access planAccess, record workitemmodel.Record) error {
	if access.admin {
		return nil
	}
	if err := requirePinnedRecordPlanLivePublication(ctx, access, record); err != nil {
		return err
	}
	if record.OwnerID == "" {
		return nil
	}
	var denied map[string]bool
	if access.publications != nil {
		denied = access.publications.denied
	} else {
		var err error
		denied, err = access.readPublicationAncestors(ctx, []string{record.ID})
		if err != nil {
			return err
		}
	}
	if denied[record.ID] {
		return recordPlanDraftPublishForbidden()
	}
	return nil
}

func (access planAccess) readPublicationAncestors(ctx context.Context, ids []string) (map[string]bool, error) {
	denied := make(map[string]bool)
	if access.admin || len(ids) == 0 {
		return denied, nil
	}
	rows, err := access.tx.QueryContext(ctx, `WITH RECURSIVE parents(root,id,owner_id) AS (
		SELECT t.id,t.id,t.owner_id FROM tasks t WHERE (t.tenant_id,t.project_id)=($1,$2) AND t.id=ANY($3::uuid[])
		UNION
		SELECT p.root,r.id,t.owner_id
		FROM parents p JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,p.owner_id)
		LEFT JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.id)
		WHERE r.archived_at IS NULL
	)
	SELECT p.root, f.snapshot, r.inactive_role_ids, `+actorRecordActionRolesSQL+`
	FROM parents p JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,p.id)
	JOIN project_record_flows f ON (f.tenant_id,f.project_id,f.config_revision,f.type_id,f.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	WHERE r.id<>p.root AND jsonb_typeof(f.snapshot #> '{nodeFlow,planDraftPermissions}')='object'`,
		access.tenantID(), access.projectID, ids, access.memberID())
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id string
		var raw, inactive, roles []byte
		if err := row.Scan(&id, &raw, &inactive, &roles); err != nil {
			return struct{}{}, err
		}
		var flow workitemmodel.RecordFlowSnapshot
		var retired, assigned []string
		if err := json.Unmarshal(raw, &flow); err != nil {
			return struct{}{}, err
		}
		if len(inactive) > 0 {
			if err := json.Unmarshal(inactive, &retired); err != nil {
				return struct{}{}, err
			}
		}
		if err := json.Unmarshal(roles, &assigned); err != nil {
			return struct{}{}, err
		}
		parent := workitemmodel.Record{RoleAssignments: make(map[string][]string)}
		parent.SetInactiveRoleIDs(retired)
		for _, role := range assigned {
			parent.RoleAssignments[role] = []string{access.memberID()}
		}
		_, canPublish, err := recordPlanDraftPermissions(ctx, access, parent, &flow)
		if !canPublish {
			denied[id] = true
		}
		return struct{}{}, err
	})
	return denied, err
}

func validateRecordMilestoneTaskDue(ctx context.Context, access planAccess, taskID, dueDate string) error {
	if dueDate == "" {
		return nil
	}
	return validateRecordMilestoneTaskDates(ctx, access, map[string]string{taskID: dueDate})
}

func validateRecordMilestoneTaskDates(ctx context.Context, access planAccess, dueByTaskID map[string]string) error {
	ids := make([]string, 0, len(dueByTaskID))
	for id, due := range dueByTaskID {
		if due != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var limits map[string]string
	if access.publications != nil {
		limits = access.publications.deadlines
	} else {
		var err error
		limits, err = access.readMilestoneDeadlines(ctx, ids)
		if err != nil {
			return err
		}
	}
	for _, id := range ids {
		if limit := limits[id]; limit != "" && dueByTaskID[id] > limit {
			return recordMilestoneDateConflict()
		}
	}
	return nil
}

func (access planAccess) readMilestoneDeadlines(ctx context.Context, ids []string) (map[string]string, error) {
	limits := make(map[string]string)
	if len(ids) == 0 {
		return limits, nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT proposed.task_id,
		to_char(min(NULLIF(item.schedule #>> '{schedule,dueDate}', '')::date),'YYYY-MM-DD')
		FROM unnest($3::uuid[]) proposed(task_id)
		JOIN record_node_task_bindings binding
			ON (binding.tenant_id,binding.project_id,binding.task_id)=($1,$2,proposed.task_id)
		JOIN records r ON `+planningtx.CurrentRecordTaskNodeScopeSQL+`
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			= (r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		JOIN LATERAL (
			SELECT p.flow_config_revision,p.flow_key,p.node_schedules
			FROM record_plan_revisions p
			WHERE (p.tenant_id,p.project_id,p.record_id)=(r.tenant_id,r.project_id,r.id)
			ORDER BY p.revision DESC LIMIT 1
		) plan ON (plan.flow_config_revision,plan.flow_key)=(r.flow_config_revision,r.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(plan.node_schedules) AS item(schedule)
		WHERE item.schedule->>'nodeId'=binding.owner_node_id
			AND (flow.snapshot #> '{nodeFlow,nodes}') @> jsonb_build_array(
				jsonb_build_object('id',binding.owner_node_id,'milestone',true))
			AND NULLIF(item.schedule #>> '{schedule,dueDate}', '') IS NOT NULL
		GROUP BY proposed.task_id`, access.tenantID(), access.projectID, ids)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id, limit string
		if err := row.Scan(&id, &limit); err != nil {
			return struct{}{}, err
		}
		limits[id] = limit
		return struct{}{}, nil
	})
	return limits, err
}

func restrictedRecordPlanScheduleNodeIDs(flow *workitemmodel.RecordFlowSnapshot, rowIDs []string) []string {
	if flow == nil || flow.NodeFlow == nil {
		return nil
	}
	byID := indexBy(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	var nodeIDs []string
	for _, rowID := range rowIDs {
		endpoint, _ := planningmodel.ParseActivityEndpoint(rowID)
		if node := byID[endpoint.NodeID]; node.Restricted && node.Completion != workitemmodel.AutomaticNodeCompletion {
			nodeIDs = append(nodeIDs, node.ID)
		}
	}
	return nodeIDs
}

func (access planAccess) loadWorkItemRevisions(ctx context.Context, recordIDs []string, activeOnly bool) (map[string]planningbiz.WorkItemRevision, error) {
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return nil, err
	}
	revs, err := pipeline.LoadWorkItemRevisionsTx(ctx, access.tx, access.workItemAccess(), recordIDs, activeOnly)
	if err != nil {
		return nil, err
	}
	result := make(map[string]planningbiz.WorkItemRevision, len(revs))
	for id, rev := range revs {
		result[id] = planningbiz.WorkItemRevision(rev)
	}
	return result, nil
}

func (access planAccess) requireWorkItemRevision(ctx context.Context, recordID string, expected planningbiz.WorkItemRevision) error {
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return err
	}
	return pipeline.RequireWorkItemRevisionTx(ctx, access.tx, access.workItemAccess(), recordID, workitemmodel.WorkItemRevision(expected))
}

func (access planAccess) projectRecords(ctx context.Context, records []workitemmodel.Record) error {
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return err
	}
	return pipeline.ProjectRecordsTx(ctx, access.tx, access.workItemAccess(), records)
}

func (access planAccess) requireRecordAudienceAfterWrite(ctx context.Context, recordID string) error {
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return err
	}
	return pipeline.RequireRecordAudienceAfterWriteTx(ctx, access.tx, access.workItemAccess(), recordID)
}

func (access planAccess) checkExpectedRoleDefaultsRevision(ctx context.Context, expected *int64) error {
	if expected == nil {
		return nil
	}
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return err
	}
	return pipeline.CheckExpectedRoleDefaultsRevisionTx(ctx, access.tx, access.workItemAccess(), expected)
}
