package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordRecycleBinOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "work-item-recycle-integration"}
	project, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: "工作项回收站", TemplateID: "content"})
	must(t, err)
	otherProject, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: "其他回收站", TemplateID: "content"})
	must(t, err)
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	otherAdmin := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	for _, member := range []struct {
		actor testworld.Actor
		role  string
	}{{viewer, "viewer"}, {editor, "editor"}, {otherAdmin, "admin"}} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.actor.MemberID, member.role)
		must(t, err)
	}
	assetMinutes := 40
	assetInput := workitemmodel.CreateWorkItemInput{
		TypeID: "asset", Title: "准备删除的素材", AssigneeIDs: []string{editor.MemberID},
		Values:   map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)},
		Schedule: &workitemmodel.Schedule{StartDate: "2026-12-01", EstimateMinutes: &assetMinutes},
	}
	asset, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, assetInput, "")
	must(t, err)
	assetInput.Title = "准备删除的已归档素材"
	archived, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, assetInput, "")
	must(t, err)
	archived, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, world, admin, project.ID, archived.ID), true)
	must(t, err)
	shot, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "shot", Title: "引用待删素材的镜头"}, "")
	must(t, err)
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{RelationID: "cast", SourceID: shot.ID, TargetID: asset.ID})
	must(t, err)

	app := testworld.Actor{TenantID: admin.TenantID, AppID: "fixture-app", InstallationID: "fixture-installation"}
	foreign := otherTenantAdmin(t, db)
	for _, denied := range []struct {
		actor  testworld.Actor
		status int
		code   string
	}{
		{viewer, http.StatusForbidden, "project_admin_required"},
		{app, http.StatusForbidden, "application_operation_forbidden"},
		{foreign, http.StatusNotFound, "project_not_found"},
	} {
		requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, denied.actor), project.ID, asset.ID, lifecycleFixtureRevision(t, world, denied.actor, project.ID, asset.ID)), denied.status, denied.code)
		_, err = world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, denied.actor), project.ID, workitemmodel.RecordPageQuery{})
		requireDomainError(t, err, denied.status, denied.code)
		_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, denied.actor), project.ID, asset.ID, unmatchedWorkItemRevision)
		requireDomainError(t, err, denied.status, denied.code)
	}
	editorPage, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(editorPage.Items) != 0 || editorPage.NextCursor != "" {
		t.Fatalf("editor unexpectedly sees recycle entries: %+v", editorPage)
	}
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), project.ID, asset.ID, lifecycleFixtureRevision(t, world, editor, project.ID, asset.ID)), http.StatusForbidden, "record_action_forbidden")
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, asset.ID, unmatchedWorkItemRevision)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, asset.ID, unmatchedWorkItemRevision), http.StatusConflict, "stale_revision")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), otherProject.ID, asset.ID, lifecycleFixtureRevision(t, world, admin, otherProject.ID, asset.ID)), http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, asset.ID, unmatchedWorkItemRevision)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, asset.ID, lifecycleFixtureRevision(t, world, admin, project.ID, asset.ID)))
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, world, admin, project.ID, archived.ID)))
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, asset.ID, unmatchedWorkItemRevision), http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, asset.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	archivePage, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(archivePage.Items) != 0 {
		t.Fatalf("an archived tombstone was in the ordinary archive: %+v", archivePage.Items)
	}
	links, err := world.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, admin), project.ID, shot.ID, workitemmodel.RecordLinkQueryInput{})
	must(t, err)
	if len(links.Items) != 0 {
		t.Fatalf("ordinary link exposed a deleted endpoint: %+v", links.Items)
	}

	assertEntry := func(t *testing.T, projectID string, entry workitemmodel.RecordRecycleBinEntry, record workitemmodel.Record, revision int64) {
		t.Helper()
		var storedRevision int64
		must(t, db.QueryRowContext(t.Context(), `SELECT revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			admin.TenantID, projectID, record.ID).Scan(&storedRevision))
		if storedRevision != revision || entry.ID != record.ID || entry.TypeID != record.TypeID || entry.Title != record.Title || entry.DisplayCode != record.DisplayCode ||
			!entry.Revision.Valid() || entry.DeletedAt.IsZero() || entry.DeletedByMemberID != admin.MemberID ||
			(entry.ArchivedAt == nil) != (record.ArchivedAt == nil) ||
			(entry.ArchivedAt != nil && !entry.ArchivedAt.Equal(*record.ArchivedAt)) {
			t.Fatalf("incorrect recycle entry for %s revision %d: %+v", record.ID, revision, entry)
		}
	}
	first, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("recycle list did not paginate: %+v", first)
	}
	assertEntry(t, project.ID, first.Items[0], archived, archived.Revision+1)
	second, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{Limit: 1, Cursor: first.NextCursor})
	must(t, err)
	if len(second.Items) != 1 || second.NextCursor != "" {
		t.Fatalf("unexpected second recycle page: %+v", second)
	}
	assertEntry(t, project.ID, second.Items[0], asset, asset.Revision+1)
	for _, denied := range []struct {
		actor     testworld.Actor
		projectID string
	}{{admin, otherProject.ID}, {otherAdmin, project.ID}} {
		_, err = world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, denied.actor), denied.projectID, workitemmodel.RecordPageQuery{Cursor: first.NextCursor})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	}
	_, err = world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{Limit: 101})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_limit")
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, asset.ID, unmatchedWorkItemRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), otherProject.ID, asset.ID, recycleFixtureRevision(t, world, admin, otherProject.ID, asset.ID))
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	recovered, err := world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, asset.ID, recycleFixtureRevision(t, world, admin, project.ID, asset.ID))
	must(t, err)
	assertEntry(t, project.ID, recovered, asset, asset.Revision+2)
	if !recovered.DeletedAt.Equal(second.Items[0].DeletedAt) {
		t.Fatalf("recovery changed the receipt's deletion timestamp: %+v", recovered)
	}
	links, err = world.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, admin), project.ID, shot.ID, workitemmodel.RecordLinkQueryInput{})
	must(t, err)
	if len(links.Items) != 1 || links.Items[0].Record.ID != asset.ID {
		t.Fatalf("recovery lost the original link: %+v", links.Items)
	}
	active, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, asset.ID)
	must(t, err)
	if active.ID != asset.ID || active.DisplayCode != asset.DisplayCode || active.ArchivedAt != nil || active.Revision != asset.Revision+2 ||
		active.Status != asset.Status || active.WorkflowID != asset.WorkflowID || !slices.Equal(active.AssigneeIDs, asset.AssigneeIDs) ||
		string(active.Values["asset_class"]) != `"character"` || active.Schedule == nil || active.Schedule.StartDate != "2026-12-01" ||
		active.Schedule.EstimateMinutes == nil || *active.Schedule.EstimateMinutes != assetMinutes {
		t.Fatalf("recovery did not preserve the original work item: %+v", active)
	}
	backToArchive, err := world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, recycleFixtureRevision(t, world, admin, project.ID, archived.ID))
	must(t, err)
	assertEntry(t, project.ID, backToArchive, archived, archived.Revision+2)
	archivePage, err = world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(archivePage.Items) != 1 || archivePage.Items[0].ID != archived.ID || archivePage.Items[0].ArchivedAt == nil ||
		!archivePage.Items[0].ArchivedAt.Equal(*archived.ArchivedAt) {
		t.Fatalf("recovering into the archive lost the original state: %+v", archivePage.Items)
	}
	empty, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(empty.Items) != 0 || empty.NextCursor != "" {
		t.Fatalf("recovered work items remained in the recycle bin: %+v", empty)
	}

	var audited, enqueued, publicEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*),count(e.event_id),count(e.event_id) FILTER (WHERE e.customer_visible)
		FROM audit_events a LEFT JOIN event_outbox e ON e.event_id=a.id AND e.event_type=a.event_type
		WHERE (a.tenant_id,a.project_id,a.resource_id)=($1,$2,$3) AND a.actor_member_id=$4 AND a.request_id=$5
		AND ((a.event_type='work_item.deleted' AND a.resource_revision=$6) OR
		     (a.event_type='work_item.recovered' AND a.resource_revision=$7))`, admin.TenantID, project.ID,
		asset.ID, admin.MemberID, admin.RequestID, asset.Revision+1, asset.Revision+2).Scan(&audited, &enqueued, &publicEvents))
	if audited != 2 || enqueued != 2 || publicEvents != 2 {
		t.Fatalf("unexpected visible lifecycle audit/outbox counts: %d/%d/%d", audited, enqueued, publicEvents)
	}

	t.Run("transaction rollback when outbox rejects deletion or recovery", func(t *testing.T) {
		const constraint = "test_failed_record_recycle_event"
		for _, event := range []string{"work_item.deleted", "work_item.recovered"} {
			_, err := db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT `+constraint+` CHECK (event_type <> '`+event+`') NOT VALID`)
			must(t, err)

			var mutationErr error
			if event == "work_item.deleted" {
				mutationErr = world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, asset.ID, recovered.Revision)
			} else {
				must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, asset.ID, recovered.Revision))
				_, mutationErr = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, asset.ID, recycleFixtureRevision(t, world, admin, project.ID, asset.ID))
			}
			_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT `+constraint)
			must(t, err)
			if mutationErr == nil || !strings.Contains(mutationErr.Error(), constraint) {
				t.Fatalf("expected outbox failure on %s, got %v", event, mutationErr)
			}
			var revision int64
			var marked bool
			must(t, db.QueryRowContext(ctx, `SELECT revision,deleted_at IS NOT NULL FROM records
				WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, asset.ID).Scan(&revision, &marked))
			wantRevision, wantMarked := asset.Revision+2, event == "work_item.recovered"
			if wantMarked {
				wantRevision++
			}
			if revision != wantRevision || marked != wantMarked {
				t.Fatalf("failed %s changed row revision/marker: %d/%v", event, revision, marked)
			}
			var remainingAudit int
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
				WHERE (tenant_id,project_id,resource_id,resource_revision,event_type)=($1,$2,$3,$4,$5)`,
				admin.TenantID, project.ID, asset.ID, wantRevision+1, event).Scan(&remainingAudit))
			if remainingAudit != 0 {
				t.Fatalf("failed %s left an audit event: %d", event, remainingAudit)
			}
		}
	})

	t.Run("project member removal clears assignments from tombstones", func(t *testing.T) {
		ctx := t.Context()
		project, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: "回收站成员退出", TemplateID: "content"})
		must(t, err)
		for _, memberID := range []string{editor.MemberID, otherAdmin.MemberID} {
			_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, memberID, "editor")
			must(t, err)
		}
		input := assetInput
		input.Title = "仅回收站中还有指派的工作项"
		input.AssigneeIDs = []string{editor.MemberID, otherAdmin.MemberID}
		item, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, "")
		must(t, err)
		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, world, admin, project.ID, item.ID)))
		tombstone := recycleFixtureRevision(t, world, admin, project.ID, item.ID)
		must(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID))

		_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		page, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		if len(page.Items) != 1 {
			t.Fatalf("membership cleanup must retain the tombstone: %+v", page.Items)
		}
		assertEntry(t, project.ID, page.Items[0], item, item.Revision+2)
		if page.Items[0].Revision != tombstone {
			t.Fatal("an assignee cleanup invalidated an unchanged tombstone")
		}
		recovered, err := world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, tombstone)
		must(t, err)
		active, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, otherAdmin), project.ID, item.ID)
		must(t, err)
		if active.Revision != item.Revision+3 || recovered.Revision != lifecycleFixtureRevision(t, world, admin, project.ID, item.ID) || !slices.Equal(active.AssigneeIDs, []string{otherAdmin.MemberID}) {
			t.Fatalf("recovery must preserve only the remaining project member's assignment: %+v", active)
		}
		_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID)
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	})
}

func TestRecordRecycleBinDependencyBlocksOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: "回收站依赖", TemplateID: "software"})
	must(t, err)
	parent, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "拥有子任务的需求"}, "")
	must(t, err)
	pack, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, admin), project.ID, parent.ID, "requirement_delivery", planningmodel.CreateTaskTemplateApplyInput{})
	must(t, err)
	predecessor, successor := pack.Items[0], pack.Items[1]
	assertBlocked := func(record workitemmodel.Record) {
		t.Helper()
		requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, lifecycleFixtureRevision(t, world, admin, project.ID, record.ID)), http.StatusConflict, "record_delete_blocked")
	}
	assertBlocked(parent)
	assertBlocked(predecessor)

	successor, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, successor.ID, lifecycleFixtureRevision(t, world, admin, project.ID, successor.ID), true)
	must(t, err)
	assertBlocked(predecessor)
	predecessor, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, predecessor.ID, lifecycleFixtureRevision(t, world, admin, project.ID, predecessor.ID), true)
	must(t, err)
	assertBlocked(parent)
	page, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 0 {
		t.Fatalf("blocked deletion wrote tombstones: %+v", page.Items)
	}
	for _, record := range []workitemmodel.Record{successor, predecessor, parent} {
		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, lifecycleFixtureRevision(t, world, admin, project.ID, record.ID)))
	}
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, successor.ID, recycleFixtureRevision(t, world, admin, project.ID, successor.ID))
	requireDomainError(t, err, http.StatusConflict, "record_restore_blocked")
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, predecessor.ID, recycleFixtureRevision(t, world, admin, project.ID, predecessor.ID))
	requireDomainError(t, err, http.StatusConflict, "record_restore_blocked")
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, parent.ID, recycleFixtureRevision(t, world, admin, project.ID, parent.ID))
	must(t, err)
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, successor.ID, recycleFixtureRevision(t, world, admin, project.ID, successor.ID))
	requireDomainError(t, err, http.StatusConflict, "record_restore_blocked")
	for _, record := range []workitemmodel.Record{predecessor, successor} {
		recoverEntry, err := world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, recycleFixtureRevision(t, world, admin, project.ID, record.ID))
		must(t, err)
		if recoverEntry.ArchivedAt == nil || !recoverEntry.ArchivedAt.Equal(*record.ArchivedAt) {
			t.Fatalf("dependency-safe recovery did not return %s to its archive: %+v", record.ID, recoverEntry)
		}
	}

	t.Run("cross-project plan reference and retained workflow", func(t *testing.T) {
		ctx := t.Context()
		space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "回收站流程空间")
		must(t, err)
		release := publishAPITestTemplate(t, world, admin, space.ID, projectfixture.NodeFlowDefinition())
		create := func(name string) (definitionmodel.Project, workitemmodel.Record) {
			t.Helper()
			project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{
				Name: name, SpaceID: space.ID}, release)
			must(t, err)
			record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
				Title: name, TypeID: "delivery", RoleAssignments: map[string][]string{
					"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID},
				},
			}, "")
			must(t, err)
			return project, record
		}
		sourceProject, source := create("上游计划")
		targetProject, target := create("下游计划")
		beforeFlow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), sourceProject.ID, source.ID)
		must(t, err)
		if beforeFlow.WorkflowID == "" || len(beforeFlow.Attempts) == 0 {
			t.Fatalf("fixture needs a pinned workflow and an existing attempt: %+v", beforeFlow)
		}
		dependency := planningmodel.UpdateCrossProjectPlanDependencyInput{
			TargetID: "node:" + target.ID + ":build", Revision: notificationPlanActivityRevision(t, world, admin, targetProject.ID, target.ID, "node:"+target.ID+":build"), Kind: "finish_to_finish",
			Predecessor: planningmodel.CrossProjectPlanEndpoint{
				ProjectID: sourceProject.ID, RootRecordID: source.ID, ActivityID: "node:" + source.ID + ":intake",
			},
		}
		added, err := world.Planning.UpdateCrossProjectPlanDependency(ctx, planningActorForAPITest(t, admin), targetProject.ID, target.ID, dependency)
		must(t, err)
		requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), sourceProject.ID, source.ID, lifecycleFixtureRevision(t, world, admin, sourceProject.ID, source.ID)), http.StatusConflict, "record_delete_blocked")
		requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), targetProject.ID, target.ID, lifecycleFixtureRevision(t, world, admin, targetProject.ID, target.ID)), http.StatusConflict, "record_delete_blocked")
		dependency.Kind, dependency.Revision, dependency.Remove = "", added.ActivityRevision, true
		_, err = world.Planning.UpdateCrossProjectPlanDependency(ctx, planningActorForAPITest(t, admin), targetProject.ID, target.ID, dependency)
		must(t, err)

		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), sourceProject.ID, source.ID, lifecycleFixtureRevision(t, world, admin, sourceProject.ID, source.ID)))
		_, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), sourceProject.ID, source.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		recovered, err := world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), sourceProject.ID, source.ID, recycleFixtureRevision(t, world, admin, sourceProject.ID, source.ID))
		must(t, err)
		afterFlow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), sourceProject.ID, source.ID)
		must(t, err)
		if afterFlow.Revision != source.Revision+2 || !recovered.Revision.Valid() || afterFlow.WorkflowID != beforeFlow.WorkflowID || !reflect.DeepEqual(afterFlow.Attempts, beforeFlow.Attempts) {
			t.Fatalf("recovery changed the pinned workflow or its attempts: before=%+v after=%+v", beforeFlow, afterFlow)
		}
	})

	t.Run("cross-space links block until explicitly unlinked", func(t *testing.T) {
		ctx := t.Context()
		sourceProject := createLifecycleLinkProject(t, world, admin, "跨空间回收来源")
		targetProject := createLifecycleLinkProject(t, world, admin, "跨空间回收目标")
		source, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), sourceProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "跨空间上游", WorkflowID: "regular"}, "")
		must(t, err)
		target, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), targetProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "跨空间下游", WorkflowID: "regular"}, "")
		must(t, err)
		relation, err := crossSpace.CreateCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), sourceProject.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
			Name: "下游关系", ReverseName: "上游关系",
			Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: sourceProject.SpaceID, ProjectID: sourceProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
			Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: targetProject.SpaceID, ProjectID: targetProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		})
		must(t, err)
		relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), targetProject.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		link, err := crossSpace.CreateCrossSpaceRecordLink(ctx, notificationCrossSpaceActor(admin), sourceProject.ID, source.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: targetProject.ID, TargetRecordID: target.ID,
		})
		must(t, err)
		requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), sourceProject.ID, source.ID, lifecycleFixtureRevision(t, world, admin, sourceProject.ID, source.ID)), http.StatusConflict, "record_delete_blocked")
		requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), targetProject.ID, target.ID, lifecycleFixtureRevision(t, world, admin, targetProject.ID, target.ID)), http.StatusConflict, "record_delete_blocked")
		must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, notificationCrossSpaceActor(admin), sourceProject.ID, source.ID, link.ID))
		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), sourceProject.ID, source.ID, lifecycleFixtureRevision(t, world, admin, sourceProject.ID, source.ID)))
	})
}

func createLifecycleLinkProject(t *testing.T, world *projectfixture.World, actor testworld.Actor, name string) definitionmodel.Project {
	t.Helper()
	ctx, caller := t.Context(), definitionActorForAPITest(t, actor)
	space, err := world.Definition.CreateSpace(ctx, caller, name)
	must(t, err)
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, caller,
		configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, projectfixture.SampleDefinition())
	must(t, err)
	return project
}
