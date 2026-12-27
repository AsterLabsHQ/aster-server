package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectRecycleBinOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	projectAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen", RequestID: "project-delete-audit"}
	spaceAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin", RequestID: "project-restore-audit"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	foreign := otherTenantAdmin(t, db)
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "项目回收待验证", TemplateID: "software"})
	must(t, err)
	other, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "另一个回收项目"})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, projectAdmin.MemberID, "admin")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), project.SpaceID, spaceAdmin.MemberID, "admin")
	must(t, err)
	record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "保留版本和工作项"}, "")
	must(t, err)
	original, err := world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, owner), project.ID)
	must(t, err)
	if project.LifecycleRevision != 1 || original.Project.LifecycleRevision != 1 {
		t.Fatalf("new project did not publish the active lifecycle revision: %+v / %+v", project, original.Project)
	}
	_, err = world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, spaceAdmin), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	metadata, err := world.Definition.ProjectLifecycle(ctx, definitionActorForAPITest(t, spaceAdmin), project.ID)
	must(t, err)
	if metadata.ID != project.ID || metadata.Revision != 1 || metadata.DeletedAt != nil {
		t.Fatalf("home-space administrator could not obtain active lifecycle revision: %+v", metadata)
	}
	for _, actor := range []testworld.Actor{viewer, foreign} {
		_, err = world.Definition.ProjectLifecycle(ctx, definitionActorForAPITest(t, actor), project.ID)
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
		_, err = world.Definition.DeleteProject(ctx, definitionActorForAPITest(t, actor), project.ID, 1)
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	}
	_, err = world.Definition.DeleteProject(ctx, definitionActorForAPITest(t, projectAdmin), project.ID, 2)
	requireDomainError(t, err, http.StatusConflict, "stale_project_lifecycle_revision")

	// An outbox write failure must roll back the tombstone and the earlier project audit/outbox writes.
	_, err = db.ExecContext(ctx, `CREATE FUNCTION fail_project_recycle_space_event() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.event_type='space.project_deleted' THEN RAISE EXCEPTION 'simulated space outbox failure'; END IF;
		RETURN NEW;
	END $$;
	CREATE TRIGGER fail_project_recycle_space_event BEFORE INSERT ON space_event_outbox
	FOR EACH ROW EXECUTE FUNCTION fail_project_recycle_space_event()`)
	must(t, err)
	if _, err := world.Definition.DeleteProject(ctx, definitionActorForAPITest(t, projectAdmin), project.ID, 1); err == nil {
		t.Fatal("failed space outbox unexpectedly committed the project deletion")
	}
	workspace, err := world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, owner), project.ID)
	must(t, err)
	if workspace.Project.LifecycleRevision != 1 {
		t.Fatalf("failed deletion changed project lifecycle: %+v", workspace.Project)
	}
	var auditCount, deliveryCount int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id, event_type)=($1,$2,'project.deleted')),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id, event_type)=($1,$2,'project.deleted'))`,
		owner.TenantID, project.ID).Scan(&auditCount, &deliveryCount))
	if auditCount != 0 || deliveryCount != 0 {
		t.Fatalf("failed deletion leaked project audit/outbox writes: %d, %d", auditCount, deliveryCount)
	}
	_, err = db.ExecContext(ctx, `DROP TRIGGER fail_project_recycle_space_event ON space_event_outbox`)
	must(t, err)

	deleted, err := world.Definition.DeleteProject(ctx, definitionActorForAPITest(t, projectAdmin), project.ID, 1)
	must(t, err)
	if deleted.ID != project.ID || deleted.SpaceID != project.SpaceID || deleted.Revision != 2 || deleted.DeletedAt == nil || deleted.DeletedByMemberID != projectAdmin.MemberID {
		t.Fatalf("invalid project tombstone: %+v", deleted)
	}
	_, err = world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, owner), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	metadata, err = world.Definition.ProjectLifecycle(ctx, definitionActorForAPITest(t, spaceAdmin), project.ID)
	must(t, err)
	if metadata.Revision != deleted.Revision || metadata.DeletedAt == nil || !metadata.DeletedAt.Equal(*deleted.DeletedAt) {
		t.Fatalf("home-space administrator could not obtain recycle lifecycle revision: %+v", metadata)
	}
	spaceAudit, err := world.Definition.SpaceAudit(ctx, definitionActorForAPITest(t, spaceAdmin), project.SpaceID, definitionbiz.SpaceAuditQuery{EventType: "space.project_deleted"})
	must(t, err)
	if len(spaceAudit.Items) != 1 || spaceAudit.Items[0].Actor.MemberID != projectAdmin.MemberID || spaceAudit.Items[0].Resource == nil ||
		spaceAudit.Items[0].Resource.ID != project.ID || spaceAudit.Items[0].Resource.Name != project.Name || spaceAudit.Items[0].Resource.Revision != deleted.Revision {
		t.Fatalf("space admin could not verify project deletion while project is hidden: %+v", spaceAudit.Items)
	}
	_, err = world.Definition.DeleteProject(ctx, definitionActorForAPITest(t, owner), other.ID, 1)
	must(t, err)
	page, err := world.Definition.ProjectRecycleBin(ctx, definitionActorForAPITest(t, owner), definitionbiz.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != other.ID || page.NextCursor == "" {
		t.Fatalf("unexpected first recycle bin page: %+v", page)
	}
	_, err = world.Definition.ProjectRecycleBin(ctx, definitionActorForAPITest(t, projectAdmin), definitionbiz.RecordPageQuery{Limit: 1, Cursor: page.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	page, err = world.Definition.ProjectRecycleBin(ctx, definitionActorForAPITest(t, owner), definitionbiz.RecordPageQuery{Limit: 1, Cursor: page.NextCursor})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != project.ID || page.NextCursor != "" {
		t.Fatalf("unexpected final recycle bin page: %+v", page)
	}
	for _, actor := range []testworld.Actor{viewer, foreign} {
		page, err = world.Definition.ProjectRecycleBin(ctx, definitionActorForAPITest(t, actor), definitionbiz.RecordPageQuery{})
		must(t, err)
		if len(page.Items) != 0 {
			t.Fatalf("unauthorized recycle bin disclosed project metadata: %+v", page)
		}
		_, err = world.Definition.RestoreProjectFromRecycleBin(ctx, definitionActorForAPITest(t, actor), project.ID, 2)
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	}
	_, err = world.Definition.RestoreProjectFromRecycleBin(ctx, definitionActorForAPITest(t, spaceAdmin), project.ID, 1)
	requireDomainError(t, err, http.StatusConflict, "stale_project_lifecycle_revision")
	restored, err := world.Definition.RestoreProjectFromRecycleBin(ctx, definitionActorForAPITest(t, spaceAdmin), project.ID, 2)
	must(t, err)
	if restored.Revision != 3 || restored.DeletedAt != nil || restored.DeletedByMemberID != "" {
		t.Fatalf("invalid restored metadata: %+v", restored)
	}
	workspace, err = world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, owner), project.ID)
	must(t, err)
	restoredItems, err := world.ProjectRecords(ctx, workItemActorForAPITest(t, owner), project.ID)
	must(t, err)
	if workspace.Project.LifecycleRevision != 3 || workspace.ConfigRevision != original.ConfigRevision || len(restoredItems) != 1 || restoredItems[0].ID != record.ID {
		t.Fatalf("restoration changed project data or configuration pin: %+v", workspace)
	}
	for _, entry := range []struct {
		action string
		who    testworld.Actor
		rev    int64
	}{{"deleted", projectAdmin, 2}, {"restored", spaceAdmin, 3}} {
		projectEvent := "project." + entry.action
		spaceEvent := "space.project_" + entry.action
		var projectAudit, projectOutbox, spaceAudit, spaceOutbox int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id, event_type, actor_member_id, request_id, resource_revision)=($1,$2,$4,$6,$7,$8)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id, event_type)=($1,$2,$4) AND NOT customer_visible),
			(SELECT count(*) FROM space_audit_events WHERE (tenant_id, space_id, event_type, actor_member_id, request_id, resource_revision)=($1,$3,$5,$6,$7,$8)),
			(SELECT count(*) FROM space_event_outbox WHERE (tenant_id, space_id, event_type)=($1,$3,$5))`, owner.TenantID, project.ID,
			project.SpaceID, projectEvent, spaceEvent, entry.who.MemberID, entry.who.RequestID, entry.rev).
			Scan(&projectAudit, &projectOutbox, &spaceAudit, &spaceOutbox))
		if projectAudit != 1 || projectOutbox != 1 || spaceAudit != 1 || spaceOutbox != 1 {
			t.Fatalf("lifecycle %s audit/outbox not committed with actor and revision: %d/%d/%d/%d", entry.action, projectAudit, projectOutbox, spaceAudit, spaceOutbox)
		}
		audit, err := world.Definition.ProjectConfigurationAudit(ctx, definitionActorForAPITest(t, owner), project.ID, definitionbiz.ProjectConfigurationAuditQuery{EventType: projectEvent})
		must(t, err)
		if len(audit.Items) != 1 || audit.Items[0].Resource.Type != "project_lifecycle" || audit.Items[0].Resource.Revision != entry.rev {
			t.Fatalf("restored project audit missing lifecycle history: %+v", audit.Items)
		}
	}
}
