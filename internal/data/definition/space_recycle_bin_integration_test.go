package definition_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSpaceRecycleBinOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	spaceAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen", RequestID: "space-delete-audit"}
	tenantAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin", RequestID: "space-restore-audit"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	foreign := foreignDefinitionAdmin(t, repo)
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, tenantAdmin.MemberID))
	project, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{Name: "空间回收待验证", TemplateID: "software"})
	must(t, err)
	spaceID := project.SpaceID
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), spaceID, spaceAdmin.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), spaceID, viewer.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.SpaceSettings(ctx, definitionActorForTest(tenantAdmin), spaceID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	input := definitionfixture.DeleteSpaceInput{Revision: 1, ConfirmName: project.Name}
	for _, actor := range []testworld.Actor{viewer, foreign} {
		_, err = repo.Definition.SpaceLifecycle(ctx, definitionActorForTest(actor), spaceID)
		requireDomainError(t, err, http.StatusNotFound, "space_not_found")
		_, err = repo.Definition.DeleteSpace(ctx, definitionActorForTest(actor), spaceID, input)
		requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	}
	_, err = repo.Definition.SpaceRecycleBin(ctx, definitionActorForTest(testworld.Actor{TenantID: owner.TenantID, AppID: "application"}), definitionfixture.RecordPageQuery(workitemmodel.RecordPageQuery{}))
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.Definition.DeleteSpace(ctx, definitionActorForTest(spaceAdmin), spaceID, definitionfixture.DeleteSpaceInput{Revision: 1, ConfirmName: project.Name + " "})
	requireDomainError(t, err, http.StatusConflict, "space_confirmation_mismatch")
	_, err = repo.Definition.DeleteSpace(ctx, definitionActorForTest(spaceAdmin), spaceID, definitionfixture.DeleteSpaceInput{Revision: 2, ConfirmName: project.Name})
	requireDomainError(t, err, http.StatusConflict, "stale_space_lifecycle_revision")
	before, err := repo.Definition.SpaceLifecycle(ctx, definitionActorForTest(tenantAdmin), spaceID)
	must(t, err)
	if before.ID != spaceID || before.Revision != 1 || before.DeletedAt != nil {
		t.Fatalf("incorrect active lifecycle metadata: %+v", before)
	}
	child, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "单独回收的子项目", SpaceID: spaceID})
	must(t, err)
	parked, err := repo.Definition.DeleteProject(ctx, definitionActorForTest(owner), child.ID, child.LifecycleRevision)
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "保留的工作项"}, "")
	must(t, err)

	_, err = db.ExecContext(ctx, `CREATE FUNCTION fail_space_recycle_outbox() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.event_type='space.deleted' THEN RAISE EXCEPTION 'simulated space outbox failure'; END IF;
		RETURN NEW;
	END $$;
	CREATE TRIGGER fail_space_recycle_outbox BEFORE INSERT ON space_event_outbox
	FOR EACH ROW EXECUTE FUNCTION fail_space_recycle_outbox()`)
	must(t, err)
	if _, err := repo.Definition.DeleteSpace(ctx, definitionActorForTest(spaceAdmin), spaceID, input); err == nil {
		t.Fatal("outbox failure unexpectedly committed space recycling")
	}
	afterFailure, err := repo.Definition.SpaceLifecycle(ctx, definitionActorForTest(tenantAdmin), spaceID)
	must(t, err)
	if afterFailure != before {
		t.Fatalf("failed outbox write changed lifecycle metadata: %+v", afterFailure)
	}
	var auditCount, outboxCount int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM space_audit_events WHERE (tenant_id,space_id,event_type)=($1,$2,'space.deleted')),
		(SELECT count(*) FROM space_event_outbox WHERE (tenant_id,space_id,event_type)=($1,$2,'space.deleted'))`,
		owner.TenantID, spaceID).Scan(&auditCount, &outboxCount))
	if auditCount != 0 || outboxCount != 0 {
		t.Fatalf("failed transaction leaked audit or outbox records: %d/%d", auditCount, outboxCount)
	}
	_, err = db.ExecContext(ctx, `DROP TRIGGER fail_space_recycle_outbox ON space_event_outbox`)
	must(t, err)
	deleted, err := repo.Definition.DeleteSpace(ctx, definitionActorForTest(spaceAdmin), spaceID, input)
	must(t, err)
	if deleted.Revision != 2 || deleted.DeletedAt == nil || deleted.DeletedByMemberID != spaceAdmin.MemberID {
		t.Fatalf("incorrect space tombstone: %+v", deleted)
	}
	_, err = repo.WorkItems.Workspace(ctx, workItemActor(owner), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Definition.ProjectLifecycle(ctx, definitionActorForTest(owner), child.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	other, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "另一个回收空间")
	must(t, err)
	_, err = repo.Definition.DeleteSpace(ctx, definitionActorForTest(tenantAdmin), other.ID, definitionfixture.DeleteSpaceInput{Revision: 1, ConfirmName: other.Name})
	must(t, err)
	page, err := repo.Definition.SpaceRecycleBin(ctx, definitionActorForTest(tenantAdmin), definitionfixture.RecordPageQuery(workitemmodel.RecordPageQuery{Limit: 1}))
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != other.ID || page.NextCursor == "" {
		t.Fatalf("unexpected first recycle bin page: %+v", page)
	}
	_, err = repo.Definition.SpaceRecycleBin(ctx, definitionActorForTest(spaceAdmin), definitionfixture.RecordPageQuery(workitemmodel.RecordPageQuery{Limit: 1, Cursor: page.NextCursor}))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	page, err = repo.Definition.SpaceRecycleBin(ctx, definitionActorForTest(tenantAdmin), definitionfixture.RecordPageQuery(workitemmodel.RecordPageQuery{Limit: 1, Cursor: page.NextCursor}))
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != spaceID || page.NextCursor != "" {
		t.Fatalf("unexpected last recycle bin page: %+v", page)
	}
	page, err = repo.Definition.SpaceRecycleBin(ctx, definitionActorForTest(viewer), definitionfixture.RecordPageQuery(workitemmodel.RecordPageQuery{}))
	must(t, err)
	if len(page.Items) != 0 {
		t.Fatalf("ordinary member saw recycle bin data: %+v", page)
	}
	_, err = repo.Definition.RestoreSpaceFromRecycleBin(ctx, definitionActorForTest(viewer), spaceID, 2)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.Definition.RestoreSpaceFromRecycleBin(ctx, definitionActorForTest(tenantAdmin), spaceID, 1)
	requireDomainError(t, err, http.StatusConflict, "stale_space_lifecycle_revision")
	restored, err := repo.Definition.RestoreSpaceFromRecycleBin(ctx, definitionActorForTest(tenantAdmin), spaceID, deleted.Revision)
	must(t, err)
	if restored.Revision != 3 || restored.DeletedAt != nil || restored.DeletedByMemberID != "" {
		t.Fatalf("incorrect restored space: %+v", restored)
	}
	workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(owner), project.ID)
	must(t, err)
	projectRecords, err := repo.ProjectRecords(ctx, workItemActor(owner), project.ID)
	must(t, err)
	if workspace.Project.LifecycleRevision != project.LifecycleRevision || len(projectRecords) != 1 || projectRecords[0].ID != item.ID {
		t.Fatalf("restoration changed child project metadata or data: %+v", workspace)
	}
	parkedAfter, err := repo.Definition.ProjectLifecycle(ctx, definitionActorForTest(owner), child.ID)
	must(t, err)
	if parkedAfter.Revision != parked.Revision || parkedAfter.DeletedAt == nil || !parkedAfter.DeletedAt.Equal(*parked.DeletedAt) {
		t.Fatalf("space restoration changed the independent child tombstone: %+v", parkedAfter)
	}
	for _, want := range []struct {
		event string
		actor testworld.Actor
		rev   int64
	}{{"space.deleted", spaceAdmin, 2}, {"space.restored", tenantAdmin, 3}} {
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM space_audit_events WHERE (tenant_id,space_id,event_type,actor_member_id,request_id,resource_revision)=($1,$2,$3,$4,$5,$6)),
			(SELECT count(*) FROM space_event_outbox WHERE (tenant_id,space_id,event_type)=($1,$2,$3)
				AND payload #>> '{resource,type}'='space_lifecycle' AND payload #>> '{resource,id}'=$2)`,
			owner.TenantID, spaceID, want.event, want.actor.MemberID, want.actor.RequestID, want.rev).Scan(&auditCount, &outboxCount))
		if auditCount != 1 || outboxCount != 1 {
			t.Fatalf("lifecycle %s audit and event do not match actor and revision: %d/%d", want.event, auditCount, outboxCount)
		}
	}
}
