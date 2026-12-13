package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

// ProjectEventAppender records a project-scoped audit and outbox event inside
// the caller's write transaction when recording project events.
type ProjectEventAppender func(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, eventType string, resource definitionmodel.SpaceEventResource, data any) error

const (
	applicationScopeProjectsRead = "projects:read"
	projectRowColumns            = authzsql.ProjectRowColumns
)

type projectRow struct {
	project          definitionbiz.Project
	templateID       sql.NullString
	templateRevision sql.NullInt64
}

func (row *projectRow) targets() []any {
	return []any{&row.project.ID, &row.project.Name, &row.project.SpaceID, &row.templateID, &row.templateRevision, &row.project.LifecycleRevision}
}

func (row *projectRow) value() definitionbiz.Project {
	result := row.project
	result.TemplateID, result.TemplateRevision = row.templateID.String, row.templateRevision.Int64
	return result
}

func scanProject(row scanner) (definitionbiz.Project, error) {
	var project projectRow
	err := row.Scan(project.targets()...)
	return project.value(), err
}

func invalidApplicationToken() error {
	return errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
}

func validApplicationActor(actor definitionbiz.Actor) bool {
	return actor.Kind() == authz.Installation && actor.Bearer.Subject() == actor.Subject && actor.Bearer.TokenDigest() != [32]byte{}
}

func liveApplicationScopesForActor(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor) ([]string, error) {
	if !validApplicationActor(actor) {
		return nil, invalidApplicationToken()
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
		return nil, invalidApplicationToken()
	}
	if err != nil {
		return nil, err
	}
	var scopes []string
	err = json.Unmarshal(rawScopes, &scopes)
	return scopes, err
}

func requireApplicationScope(scopes []string, requiredScope string) error {
	if requiredScope != "" && !slices.Contains(scopes, requiredScope) {
		return forbidden("insufficient_scope", "应用访问令牌未获得此权限")
	}
	return nil
}

func (s *Service) Projects(ctx context.Context, actor definitionbiz.Actor) ([]definitionbiz.Project, error) {
	if actor.IsApplication() {
		return s.applicationProjects(ctx, actor)
	}
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT `+projectRowColumns+` FROM active_projects p
		JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND m.member_id = $2 AND `+tenantMemberActiveSQL+`
		ORDER BY p.name, p.id`, actor.TenantID(), actor.MemberID())
	return querySpaceRows(rows, err, scanProject)
}

func (s *Service) applicationProjects(ctx context.Context, actor definitionbiz.Actor) ([]definitionbiz.Project, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.Project, error) {
		scopes, err := liveApplicationScopesForActor(ctx, tx, actor)
		if err != nil {
			return nil, err
		}
		if err := requireApplicationScope(scopes, applicationScopeProjectsRead); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+projectRowColumns+`
			FROM application_project_grants g JOIN active_projects p ON (p.tenant_id, p.id) = (g.tenant_id, g.project_id)
			WHERE g.tenant_id = $1 AND g.installation_id = $2 ORDER BY p.name, p.id`, actor.TenantID(), actor.InstallationID())
		return querySpaceRows(rows, err, scanProject)
	})
}

func projectAccess(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string, write bool) (definitionbiz.Project, int64, error) {
	project, revision, _, err := projectAccessWithRole(ctx, tx, actor, projectID, write)
	return project, revision, err
}

func projectAccessWithRole(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string, write bool) (definitionbiz.Project, int64, string, error) {
	project, revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, write)
	if err == nil && write && role == "viewer" {
		err = forbidden("project_read_only", "当前成员没有项目写权限")
	}
	return project, revision, role, err
}

func projectRoleAccess(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string, lock bool) (definitionbiz.Project, int64, string, error) {
	return authzread.ProjectRoleAccessWithProject(ctx, tx, actor.Subject, projectID, lock)
}

// requireConfigAdmin requires a direct project administrator for commands
// such as membership, permission preview, permission groups, and configuration audit.
func requireConfigAdmin(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string, write bool) (int64, error) {
	return authzread.RequireConfigAdmin(ctx, tx, actor.Subject, projectID, write)
}

func projectAuthorizationContext(tx *sql.Tx, actor definitionbiz.Actor, projectID, permissionID string) (authz.Context[sql.Tx], error) {
	if actor.Kind() == authz.Delegated {
		return authz.Context[sql.Tx]{}, invalidApplicationToken()
	}
	if actor.Subject == (authz.Subject{}) {
		if actor.IsApplication() {
			return authz.Context[sql.Tx]{}, invalidApplicationToken()
		}
		return authz.Context[sql.Tx]{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context[sql.Tx]{}, missing("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, actor.Subject, actor.TenantID(), projectID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
	}
	return scope, err
}

func (s *Service) appendProjectEvent(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, eventType string, resource eventResource, data any) error {
	if s.projectEventAppender == nil {
		return errors.New("definition service has no project event appender")
	}
	return s.projectEventAppender(ctx, tx, actor, projectID, eventType, resource, data)
}
