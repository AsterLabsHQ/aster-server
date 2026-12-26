//go:build integration

package definition_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/test/testworld/searchfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/viewsfixture"
)

type recordedProjectEvent struct {
	projectID string
	eventType string
	resource  definitionmodel.SpaceEventResource
}

type recordingWorkItemCleanup struct {
	inactiveCleared  []string
	rolesCleared     []string
	votesInvalid     []string
	defaultsCleared  []string
	voteCleanupOrder []string
}

func (r *recordingWorkItemCleanup) ClearInactiveMemberAssignments(_ context.Context, _ *sql.Tx, _ definitionbiz.Actor, projectID, memberID string) error {
	r.inactiveCleared = append(r.inactiveCleared, projectID+":"+memberID)
	return nil
}

func (r *recordingWorkItemCleanup) ClearMemberRecordRoles(_ context.Context, _ *sql.Tx, _ definitionbiz.Actor, projectID, memberID string) error {
	r.rolesCleared = append(r.rolesCleared, projectID+":"+memberID)
	return nil
}

func (r *recordingWorkItemCleanup) ClearMemberNodeAssignees(_ context.Context, _ *sql.Tx, _ definitionbiz.Actor, projectID, memberID string) error {
	r.voteCleanupOrder = append(r.voteCleanupOrder, "clear:"+projectID+":"+memberID)
	return nil
}

func (*recordingWorkItemCleanup) ClearMemberCommentReactions(context.Context, *sql.Tx, string, string, string) error {
	return nil
}

func (r *recordingWorkItemCleanup) InvalidateMemberNodeVotes(_ context.Context, _ *sql.Tx, _ definitionbiz.Actor, projectID, memberID string) error {
	r.votesInvalid = append(r.votesInvalid, projectID+":"+memberID)
	r.voteCleanupOrder = append(r.voteCleanupOrder, "invalidate:"+projectID+":"+memberID)
	return nil
}

func (r *recordingWorkItemCleanup) ClearProjectRoleDefaultMember(_ context.Context, _ *sql.Tx, tenantID, projectID, memberID string) error {
	r.defaultsCleared = append(r.defaultsCleared, tenantID+":"+projectID+":"+memberID)
	return nil
}

func TestDefinitionProjectGovernanceOnPostgres(t *testing.T) {
	db := openDefinitionTestDB(t)
	ctx := t.Context()

	execDefinition(t, db, `INSERT INTO tenants (id, name, slug) VALUES ('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	admin := seedDefinitionMember(t, db, "tenant-a", "admin-a")
	editor := seedDefinitionMember(t, db, "tenant-a", "editor-a")
	candidate := seedDefinitionMember(t, db, "tenant-a", "cand-a")
	otherTenantMember := seedDefinitionMember(t, db, "tenant-b", "admin-b")

	var events []recordedProjectEvent
	cleanup := &recordingWorkItemCleanup{}
	svc := definition.NewService(
		platformdb.NewTxManager(db),
		definition.WithSearchWriter(searchfixture.Writer()),
		definition.WithViewsWriter(viewsfixture.Writer()),
		definition.WithProjectEventAppender(func(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, eventType string, resource definitionmodel.SpaceEventResource, data any) error {
			events = append(events, recordedProjectEvent{projectID: projectID, eventType: eventType, resource: resource})
			id, err := platformid.NewString()
			if err != nil {
				return err
			}
			encoded, err := json.Marshal(data)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO audit_events
				(id, tenant_id, project_id, actor_member_id, request_id, event_type, resource_type, resource_id, resource_revision, details, occurred_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9::bigint, 0), $10, $11)`,
				id, actor.TenantID(), projectID, actor.MemberID(), actor.RequestID, eventType, resource.Type, resource.ID, resource.Revision, string(encoded), time.Now().UTC())
			return err
		}),
		definition.WithProjectMemberWorkItemCleanup(cleanup),
	)

	space, err := svc.CreateSpace(ctx, admin, "Project Governance Space")
	mustDefinition(t, err)
	project, err := svc.CreateProject(ctx, admin, definitionbiz.CreateProjectInput{Name: "Project Alpha", SpaceID: space.ID})
	mustDefinition(t, err)
	projectID := project.ID

	// 1. Projects list for member & OAuth application identities.
	projects, err := svc.Projects(ctx, admin)
	mustDefinition(t, err)
	if len(projects) != 1 || projects[0].ID != projectID || projects[0].SpaceID != space.ID {
		t.Fatalf("unexpected member project list: %+v", projects)
	}
	if otherProjects, err := svc.Projects(ctx, otherTenantMember); err != nil || len(otherProjects) != 0 {
		t.Fatalf("cross-tenant project leak: %+v, %v", otherProjects, err)
	}

	rawToken := "test-app-bearer-token-value"
	digest := sha256.Sum256([]byte(rawToken))
	execDefinition(t, db, `INSERT INTO applications (id, tenant_id, name, visibility, scopes) VALUES ('app-a', 'tenant-a', 'App A', 'private', ARRAY['projects:read'])`)
	execDefinition(t, db, `INSERT INTO application_installations (tenant_id, id, application_id, secret_digest, authorized_scopes, credential_revision)
		VALUES ('tenant-a', 'inst-a', 'app-a', $1, ARRAY['projects:read'], 1)`, digest[:])
	execDefinition(t, db, `INSERT INTO application_access_tokens (digest, tenant_id, installation_id, scopes, credential_revision, expires_at)
		VALUES ($1, 'tenant-a', 'inst-a', ARRAY['projects:read'], 1, now() + interval '1 hour')`, digest[:])
	execDefinition(t, db, `INSERT INTO application_project_grants (tenant_id, project_id, installation_id, role) VALUES ('tenant-a', $1, 'inst-a', 'viewer')`, projectID)
	appSubj, err := authz.NewInstallationSubject("tenant-a", "app-a", "inst-a")
	mustDefinition(t, err)
	bearer, err := authz.NewInstallationBearer(appSubj, digest)
	mustDefinition(t, err)
	appActor := definitionbiz.Actor{Subject: appSubj, Bearer: bearer, RequestID: "app-req"}
	appProjects, err := svc.Projects(ctx, appActor)
	mustDefinition(t, err)
	if len(appProjects) != 1 || appProjects[0].ID != projectID {
		t.Fatalf("unexpected application project list: %+v", appProjects)
	}

	// 2. Members, candidates, role demotion vote invalidation, removal cleanup, and deactivation hook.
	candidates, err := svc.MemberCandidates(ctx, admin, projectID)
	mustDefinition(t, err)
	if !slices.ContainsFunc(candidates, func(m definitionbiz.Member) bool { return m.ID == "editor-a" }) ||
		!slices.ContainsFunc(candidates, func(m definitionbiz.Member) bool { return m.ID == "cand-a" }) {
		t.Fatalf("missing expected candidates: %+v", candidates)
	}
	if _, err := svc.SetProjectMember(ctx, admin, projectID, editor.MemberID(), "editor"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetProjectMember(ctx, admin, projectID, editor.MemberID(), "viewer"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cleanup.votesInvalid, projectID+":editor-a") {
		t.Fatalf("demoting editor to viewer did not invalidate votes: %+v", cleanup)
	}
	cleanup.voteCleanupOrder = nil
	if err := svc.RemoveProjectMember(ctx, admin, projectID, editor.MemberID()); err != nil {
		t.Fatal(err)
	}
	wantVoteCleanupOrder := []string{"invalidate:" + projectID + ":" + editor.MemberID(), "clear:" + projectID + ":" + editor.MemberID()}
	if !slices.Equal(cleanup.voteCleanupOrder, wantVoteCleanupOrder) {
		t.Fatalf("project member vote cleanup order = %v, want %v", cleanup.voteCleanupOrder, wantVoteCleanupOrder)
	}
	if !slices.Contains(cleanup.inactiveCleared, projectID+":editor-a") ||
		!slices.Contains(cleanup.rolesCleared, projectID+":editor-a") ||
		!slices.Contains(cleanup.defaultsCleared, "tenant-a:"+projectID+":editor-a") {
		t.Fatalf("member removal missed cleanup hooks: %+v", cleanup)
	}
	mustDefinition(t, platformdb.NewTxManager(db).ReadWrite(ctx, func(tx *sql.Tx) error {
		return svc.ApplyProjectMemberDeactivation(ctx, tx, admin.Subject, "deactivate-req", projectID, candidate.MemberID())
	}))
	if !slices.Contains(cleanup.votesInvalid, projectID+":cand-a") ||
		!slices.Contains(cleanup.defaultsCleared, "tenant-a:"+projectID+":cand-a") {
		t.Fatalf("deactivation hook missed cleanup: %+v", cleanup)
	}

	// 3. Project permission groups (global + home space).
	execDefinition(t, db, `INSERT INTO tenant_permission_groups (tenant_id, id, name, active, space_id) VALUES
		('tenant-a', 'grp-global', 'Global Group', true, NULL),
		('tenant-a', 'grp-space', 'Space Group', true, $1)`, space.ID)
	groups, err := svc.ProjectPermissionGroups(ctx, admin, projectID)
	mustDefinition(t, err)
	if len(groups) != 2 {
		t.Fatalf("expected 2 project permission groups, got %+v", groups)
	}

	// 4. Project recycle bin soft-delete & restore with search catalog title sync.
	deleted, err := svc.DeleteProject(ctx, admin, projectID, 1)
	mustDefinition(t, err)
	if deleted.Revision != 2 || deleted.DeletedAt == nil {
		t.Fatalf("unexpected deleted project entry: %+v", deleted)
	}
	var indexedCount int
	mustDefinition(t, db.QueryRowContext(ctx, `SELECT count(*) FROM search_documents WHERE tenant_id = 'tenant-a' AND project_id = $1 AND object_kind = 'project' AND object_id = $1`, projectID).Scan(&indexedCount))
	if indexedCount != 0 {
		t.Fatalf("expected deleted project catalog search row cleared, got %d", indexedCount)
	}
	binPage, err := svc.ProjectRecycleBin(ctx, admin, definitionbiz.RecordPageQuery{Limit: 10})
	mustDefinition(t, err)
	if len(binPage.Items) != 1 || binPage.Items[0].ID != projectID {
		t.Fatalf("unexpected project recycle bin page: %+v", binPage)
	}
	if _, err := svc.RestoreProjectFromRecycleBin(ctx, admin, projectID, 1); err == nil {
		t.Fatal("expected stale lifecycle revision error")
	} else if pub, ok := errs.As(err); !ok || pub.Status != http.StatusConflict {
		t.Fatalf("expected 409 conflict on stale restore, got %v", err)
	}
	restored, err := svc.RestoreProjectFromRecycleBin(ctx, admin, projectID, 2)
	mustDefinition(t, err)
	if restored.Revision != 3 || restored.DeletedAt != nil {
		t.Fatalf("unexpected restored project entry: %+v", restored)
	}
	var indexedTitle string
	mustDefinition(t, db.QueryRowContext(ctx, `SELECT content FROM search_documents WHERE tenant_id = 'tenant-a' AND project_id = $1 AND object_kind = 'project' AND object_id = $1`, projectID).Scan(&indexedTitle))
	if indexedTitle != "project alpha" {
		t.Fatalf("expected restored project catalog search title 'project alpha', got %q", indexedTitle)
	}

	// 5. Project configuration audit list & detail projection.
	auditPage, err := svc.ProjectConfigurationAudit(ctx, admin, projectID, definitionbiz.ProjectConfigurationAuditQuery{Limit: 20})
	mustDefinition(t, err)
	if len(auditPage.Items) < 5 {
		t.Fatalf("expected recorded project governance audit events, got %+v", auditPage.Items)
	}
	detail, err := svc.ProjectConfigurationAuditEvent(ctx, admin, projectID, auditPage.Items[0].ID)
	mustDefinition(t, err)
	if detail.ID != auditPage.Items[0].ID || detail.Details == nil {
		t.Fatalf("unexpected audit event detail: %+v", detail)
	}
	if len(events) < 5 {
		t.Fatalf("expected project event appender calls, got %d", len(events))
	}
}
