package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordArchiveOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createAPITestProjectInOwnSpace(t, world, actor, configmodel.CreateProjectInput{Name: "归档测试项目", TemplateID: "content"})
	must(t, err)
	actor.RequestID = "archive-integration"
	viewer := testworld.Actor{TenantID: actor.TenantID, MemberID: "fang"}
	editor := testworld.Actor{TenantID: actor.TenantID, MemberID: "zhou"}
	for _, member := range []struct{ id, role string }{{viewer.MemberID, "viewer"}, {editor.MemberID, "editor"}, {"chen", "editor"}} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, actor), project.ID, member.id, member.role)
		must(t, err)
	}
	limit := 1
	_, err = editAPITestProjectDefinition(t, world, actor, project.ID, func(definition *configmodel.ProjectDefinition) {
		for i := range definition.Relations {
			if definition.Relations[i].ID == "cast" {
				definition.Relations[i].SourceMax = &limit
			}
		}
	})
	must(t, err)
	shot, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "shot", Title: "归档角色镜头"}, "")
	must(t, err)
	const startDate = "2026-12-05"
	assetInput := workitemmodel.CreateWorkItemInput{TypeID: "asset", Title: "已关联素材",
		Values:      map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)},
		AssigneeIDs: []string{editor.MemberID, "chen"}, Schedule: &workitemmodel.Schedule{StartDate: startDate},
	}
	asset, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, assetInput, "")
	must(t, err)
	assetInput.Title, assetInput.AssigneeIDs = "第二个素材", nil
	other, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, assetInput, "")
	must(t, err)
	task, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: "可归档任务", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	link := workitemmodel.Link{RelationID: "cast", SourceID: shot.ID, TargetID: asset.ID}
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), project.ID, link)
	must(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, viewer), project.ID, asset.ID, lifecycleFixtureRevision(t, world, viewer, project.ID, asset.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), project.ID, asset.ID, lifecycleFixtureRevision(t, world, editor, project.ID, asset.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	activeRevision := lifecycleFixtureRevision(t, world, actor, project.ID, asset.ID)
	archivedAsset, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, asset.ID, activeRevision, true)
	must(t, err)
	if archivedAsset.Revision != asset.Revision+1 || archivedAsset.ArchivedAt == nil ||
		archivedAsset.ID != asset.ID || !slices.Equal(archivedAsset.AssigneeIDs, asset.AssigneeIDs) {
		t.Fatalf("archive did not retain the work item identity or assignments: %+v", archivedAsset)
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, asset.ID, activeRevision, true)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	again, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, asset.ID, lifecycleFixtureRevision(t, world, actor, project.ID, asset.ID), true)
	must(t, err)
	if again.Revision != archivedAsset.Revision || !again.ArchivedAt.Equal(*archivedAsset.ArchivedAt) {
		t.Fatalf("unchanged archive state was revised: %+v", again)
	}
	workspace, err := world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, viewer), project.ID)
	must(t, err)
	projectRecords, err := world.ProjectRecords(ctx, workItemActorForAPITest(t, viewer), project.ID)
	must(t, err)
	projectLinks, err := world.ProjectLinks(ctx, workItemActorForAPITest(t, viewer), project.ID, projectRecords)
	must(t, err)
	if workspace.Role != "viewer" || len(projectLinks) != 0 {
		t.Fatalf("unexpected viewer role or links to an archived record: role=%s links=%+v", workspace.Role, projectLinks)
	}
	for _, record := range projectRecords {
		if record.ID == asset.ID {
			t.Fatalf("active record list included the archived item: %+v", record)
		}
	}
	name := "不应允许编辑归档项"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, asset.ID, workitemtx.UpdateRecordTxInput{Revision: archivedAsset.Revision, Title: &name})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), project.ID, link)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	requireDomainError(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, actor), project.ID, link), http.StatusConflict, "record_link_archived")
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.Link{RelationID: "cast", SourceID: shot.ID, TargetID: other.ID})
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	requireDomainError(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, actor), project.ID, editor.MemberID), http.StatusConflict, "member_has_assignments")
	archivedTask, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, task.ID, lifecycleFixtureRevision(t, world, actor, project.ID, task.ID), true)
	must(t, err)
	myWork, err := world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, editor), workitemmodel.MyWorkQuery{})
	must(t, err)
	if slices.ContainsFunc(myWork.Items, func(item workitemmodel.MyWorkItem) bool {
		return item.Record.ID == asset.ID || item.Record.ID == task.ID
	}) {
		t.Fatal("archived assignments appeared in my work")
	}
	page, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != task.ID || page.Items[0].ArchivedByMemberID != actor.MemberID || page.NextCursor == "" {
		t.Fatalf("wrong archive first page: %+v", page)
	}
	page, err = world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordPageQuery{Limit: 1, Cursor: page.NextCursor})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != asset.ID || page.NextCursor != "" {
		t.Fatalf("wrong archive second page: %+v", page)
	}
	for _, reader := range []testworld.Actor{viewer, editor, actor} {
		detail, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, reader), project.ID, asset.ID)
		must(t, err)
		if detail.ArchivedAt == nil || detail.Title != asset.Title || detail.WorkItemRevision != lifecycleFixtureRevision(t, world, reader, project.ID, asset.ID) {
			t.Fatalf("%s got a wrong archived item: %+v", reader.MemberID, detail)
		}
		capabilities, err := world.WorkItems.RecordCapabilities(ctx, workItemActorForAPITest(t, reader), project.ID, []string{asset.ID, other.ID})
		must(t, err)
		archived, active := capabilities.Items[0], capabilities.Items[1]
		want := map[testworld.Actor][]string{actor: {"unarchive", "delete"}, editor: {"unarchive"}}[reader]
		if archived.Code != "" || !slices.Equal(archived.Actions, want) || len(archived.WritableFieldIDs) != 0 ||
			active.Code != "" || slices.Contains(active.Actions, "unarchive") {
			t.Fatalf("%s got wrong actions for an archived and an active item: %+v", reader.MemberID, capabilities.Items)
		}
	}
	_, err = world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.RecordPageQuery{Cursor: "garbage"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.RecordPageQuery{Limit: 101})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_limit")
	_, err = world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, testworld.Actor{TenantID: "another-tenant", MemberID: actor.MemberID}), project.ID, workitemmodel.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_failed_archived_assignment_cleanup
		CHECK (event_type <> 'work_item.assignees_changed') NOT VALID`)
	must(t, err)
	removeErr := world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, actor), project.ID, editor.MemberID)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_failed_archived_assignment_cleanup`)
	must(t, err)
	if removeErr == nil {
		t.Fatal("forced assignment event failure did not abort member removal")
	}
	unchanged, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(unchanged.Items) != 2 || unchanged.Items[0].Revision != archivedTask.Revision || unchanged.Items[1].Revision != archivedAsset.Revision ||
		!slices.Equal(unchanged.Items[0].AssigneeIDs, archivedTask.AssigneeIDs) || !slices.Equal(unchanged.Items[1].AssigneeIDs, archivedAsset.AssigneeIDs) {
		t.Fatalf("failed membership removal changed archived records: %+v", unchanged)
	}
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, actor), project.ID, editor.MemberID))
	_, err = world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	var assignmentEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE tenant_id = $1 AND project_id = $2 AND (
			(resource_id = $3 AND event_type = 'work_item.assignees_changed' AND resource_revision = $4
				AND details = '{"previousAssigneeIds":["chen","zhou"],"assigneeIds":["chen"]}') OR
			(resource_id = $5 AND event_type = 'work_item.assignees_changed' AND resource_revision = $6
				AND details = '{"previousAssigneeIds":["zhou"],"assigneeIds":[]}')
		)`, actor.TenantID, project.ID, asset.ID, archivedAsset.Revision+1, task.ID, archivedTask.Revision+1).Scan(&assignmentEvents))
	if assignmentEvents != 2 {
		t.Fatalf("archived assignment cleanup wrote incorrect activity: %d", assignmentEvents)
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, asset.ID, archivedAsset.WorkItemRevision, false)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	restorableRevision := lifecycleFixtureRevision(t, world, actor, project.ID, asset.ID)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_failed_restore CHECK (event_type <> 'work_item.restored') NOT VALID`)
	must(t, err)
	_, restoreErr := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, asset.ID, restorableRevision, false)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_failed_restore`)
	must(t, err)
	if restoreErr == nil {
		t.Fatal("forced event failure did not abort the restore")
	}
	restored, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, asset.ID, restorableRevision, false)
	must(t, err)
	if restored.ID != asset.ID || restored.Revision != archivedAsset.Revision+2 || restored.ArchivedAt != nil ||
		restored.TypeID != asset.TypeID || restored.Status != asset.Status || !slices.Equal(restored.AssigneeIDs, []string{"chen"}) ||
		restored.Schedule == nil || restored.Schedule.StartDate != startDate || string(restored.Values["asset_class"]) != `"character"` {
		t.Fatalf("restore did not return the preserved data: %+v", restored)
	}
	workspace, err = world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, actor), project.ID)
	must(t, err)
	restoredItems, err := world.ProjectRecords(ctx, workItemActorForAPITest(t, actor), project.ID)
	must(t, err)
	restoredLinks, err := world.ProjectLinks(ctx, workItemActorForAPITest(t, actor), project.ID, restoredItems)
	must(t, err)
	if workspace.Role != "admin" || !slices.Equal(restoredLinks, []workitemmodel.Link{link}) {
		t.Fatalf("restore did not expose the original link: %+v", restoredLinks)
	}
	var lifecycleEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox e JOIN audit_events a ON a.id = e.event_id
		WHERE e.tenant_id = $1 AND e.project_id = $2 AND a.resource_id = $3 AND e.payload->'data' = a.details
		  AND ((e.event_type = 'work_item.archived' AND (a.details->>'archivedAt')::timestamptz = $4)
		  OR (e.event_type = 'work_item.restored' AND (a.details->>'previousArchivedAt')::timestamptz = $4))`,
		actor.TenantID, project.ID, asset.ID, archivedAsset.ArchivedAt).Scan(&lifecycleEvents))
	if lifecycleEvents != 2 {
		t.Fatalf("expected two matching lifecycle events: %d", lifecycleEvents)
	}
}

func TestArchivedDependenciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createAPITestProjectInOwnSpace(t, world, actor, configmodel.CreateProjectInput{Name: "归档前后置依赖", TemplateID: "software"})
	must(t, err)
	parent, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "母工作项"}, "")
	must(t, err)
	pack, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, actor), project.ID, parent.ID, "requirement_delivery", planningmodel.CreateTaskTemplateApplyInput{})
	must(t, err)
	first, second := pack.Items[0], pack.Items[1]
	archive := func(record workitemmodel.Record, archived bool) workitemmodel.Record {
		t.Helper()
		updated, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, lifecycleFixtureRevision(t, world, actor, project.ID, record.ID), archived)
		must(t, err)
		return updated
	}
	move := func(record workitemmodel.Record, status string) workitemmodel.Record {
		t.Helper()
		updated, err := world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &status})
		must(t, err)
		return updated
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, parent.ID, lifecycleFixtureRevision(t, world, actor, project.ID, parent.ID), true)
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, first.ID, lifecycleFixtureRevision(t, world, actor, project.ID, first.ID), true)
	requireDomainError(t, err, http.StatusConflict, "record_has_active_dependents")
	second = archive(second, true)
	first = archive(first, true)
	second = archive(second, false)
	inProgress := "in_progress"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, second.ID, workitemtx.UpdateRecordTxInput{Revision: second.Revision, Status: &inProgress})
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	first = archive(first, false)
	first = move(move(first, "in_progress"), "done")
	first = archive(first, true)
	second = move(second, "in_progress")
	first = archive(first, false)
	first = move(first, "in_progress")
	second = archive(second, true)
	first = archive(first, true)
	parent = archive(parent, true)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, second.ID, lifecycleFixtureRevision(t, world, actor, project.ID, second.ID), false)
	requireDomainError(t, err, http.StatusConflict, "record_owner_archived")
	parent = archive(parent, false)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, second.ID, lifecycleFixtureRevision(t, world, actor, project.ID, second.ID), false)
	requireDomainError(t, err, http.StatusConflict, "record_predecessor_archived")
	first = archive(first, false)
	second = archive(second, false)
	if second.Status != "in_progress" || second.OwnerID != parent.ID || !slices.Equal(second.PredecessorIDs, []string{first.ID}) {
		t.Fatalf("dependency or state lost after restoration: %+v", second)
	}

	parentRace, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "并发归档"}, "")
	must(t, err)
	archiving, creating := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, parentRace.ID, lifecycleFixtureRevision(t, world, actor, project.ID, parentRace.ID), true)
		archiving <- err
	}()
	go func() {
		_, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "并发子任务", OwnerID: parentRace.ID}, "")
		creating <- err
	}()
	archiveErr, createErr := <-archiving, <-creating
	if archiveErr == nil {
		requireDomainError(t, createErr, http.StatusNotFound, "record_not_found")
	} else {
		must(t, createErr)
		requireDomainError(t, archiveErr, http.StatusConflict, "record_has_active_children")
	}
}

func TestRecordTerminationAndFreezeLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "term-lifecycle"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	policyEditor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}

	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "终止冻结空间")
	must(t, err)
	def := projectfixture.SampleDefinition()
	def.Types[0].TerminationReasons = []configmodel.TerminationReason{
		{ID: "dup", Name: "重复缺陷"},
		{ID: "retired", Name: "已弃用", Disabled: true},
	}
	def.Types = append(def.Types, configmodel.ProjectWorkItemType{
		ID: "task", Key: "task", Name: "子任务", IsTask: true,
		WorkflowIDs: []string{"regular"}, DefaultWorkflowID: "regular",
	})
	// Publish template and verify template copy keeps terminationReasons.
	templateRelease := publishAPITestTemplate(t, world, admin, space.ID, def)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "终止冻结项目", SpaceID: space.ID}, templateRelease)
	must(t, err)
	schemaResp, err := world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, admin), project.ID)
	must(t, err)
	if len(schemaResp.Types) == 0 || len(schemaResp.Types[0].TerminationReasons) != 2 || schemaResp.Types[0].TerminationReasons[0].ID != "dup" {
		t.Fatalf("template copy did not keep terminationReasons: %+v", schemaResp.Types)
	}

	for _, member := range []struct{ id, role string }{{viewer.MemberID, "viewer"}, {editor.MemberID, "editor"}, {policyEditor.MemberID, "editor"}} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.id, member.role)
		must(t, err)
	}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	agentMember, err := world.Identity.CreateTenantMember(ctx, identityTestSubject(t, admin), "term-agent", identitybiz.CreateTenantMemberInput{
		Name: "终止智能体", Kind: "agent",
	})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, agentMember.ID, "editor")
	must(t, err)
	agentActor := workItemActorForAPITest(t, testworld.Actor{TenantID: admin.TenantID, MemberID: agentMember.ID})
	appSub, err := authz.NewInstallationSubject(admin.TenantID, "app-term", "inst-term")
	must(t, err)
	appActor := workitemmodel.Actor{Subject: appSub, RequestID: "app-term-req"}

	adminAct := workItemActorForAPITest(t, admin)
	viewerAct := workItemActorForAPITest(t, viewer)
	editorAct := workItemActorForAPITest(t, editor)
	policyEditorAct := workItemActorForAPITest(t, policyEditor)

	bug, err := world.WorkItems.CreateWorkItem(ctx, adminAct, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:      "bug",
		Title:       "带原因终止缺陷",
		AssigneeIDs: []string{editor.MemberID},
		Values:      map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
	}, "")
	must(t, err)
	must(t, world.WorkItems.SetRecordFollower(ctx, viewerAct, project.ID, bug.ID, viewer.MemberID, true))

	// Rights: viewer, editor (without archive rule), application, and agent are refused on terminate.
	_, err = world.WorkItems.TerminateRecord(ctx, viewerAct, project.ID, bug.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, viewer, project.ID, bug.ID), ReasonID: "dup",
	})
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.WorkItems.FreezeRecord(ctx, viewerAct, project.ID, bug.ID, workitemmodel.FreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, viewer, project.ID, bug.ID),
	})
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.WorkItems.TerminateRecord(ctx, editorAct, project.ID, bug.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, editor, project.ID, bug.ID), ReasonID: "dup",
	})
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = world.WorkItems.TerminateRecord(ctx, appActor, project.ID, bug.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, bug.ID), ReasonID: "dup",
	})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = world.WorkItems.FreezeRecord(ctx, appActor, project.ID, bug.ID, workitemmodel.FreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, bug.ID),
	})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = world.WorkItems.TerminateRecord(ctx, agentActor, project.ID, bug.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, bug.ID), ReasonID: "dup",
	})
	requireDomainError(t, err, http.StatusForbidden, "agent_token_read_only")
	_, err = world.WorkItems.FreezeRecord(ctx, agentActor, project.ID, bug.ID, workitemmodel.FreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, bug.ID),
	})
	requireDomainError(t, err, http.StatusForbidden, "agent_token_read_only")

	// Reason validation: missing, unknown, disabled, and note > 1000 characters fail.
	rev := currentWorkItemRevision(t, world, admin, project.ID, bug.ID)
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, bug.ID, workitemmodel.TerminateRecordInput{Revision: rev})
	requireDomainError(t, err, http.StatusBadRequest, "termination_reason_required")
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, bug.ID, workitemmodel.TerminateRecordInput{Revision: rev, ReasonID: "missing"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_termination_reason")
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, bug.ID, workitemmodel.TerminateRecordInput{Revision: rev, ReasonID: "retired"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_termination_reason")
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, bug.ID, workitemmodel.TerminateRecordInput{
		Revision: rev, ReasonID: "dup", Note: strings.Repeat("字", 1001),
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_lifecycle_note")

	// Open sub-task blocks terminating the parent; terminating the sub-task first unblocks it.
	subtask, err := world.WorkItems.CreateWorkItem(ctx, adminAct, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: "未完成子任务", OwnerID: bug.ID,
	}, "")
	must(t, err)
	// Task type has no termination reasons -> passing a reasonId is refused.
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, subtask.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, subtask.ID), ReasonID: "dup",
	})
	requireDomainError(t, err, http.StatusBadRequest, "termination_reason_not_allowed")
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, bug.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, bug.ID), ReasonID: "dup",
	})
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, subtask.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, subtask.ID),
	})
	must(t, err)

	// Editor can freeze and unfreeze (uses update + project editor right).
	frozen, err := world.WorkItems.FreezeRecord(ctx, editorAct, project.ID, bug.ID, workitemmodel.FreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, editor, project.ID, bug.ID), Note: "内部冻结说明",
	})
	must(t, err)
	if frozen.Freeze == nil || frozen.Freeze.MemberID != editor.MemberID || frozen.Freeze.Note != "内部冻结说明" {
		t.Fatalf("freeze state missing: %+v", frozen.Freeze)
	}
	// Repeat freeze is idempotent (no revision bump, no second event).
	frozenAgain, err := world.WorkItems.FreezeRecord(ctx, editorAct, project.ID, bug.ID, workitemmodel.FreezeRecordInput{
		Revision: frozen.WorkItemRevision, Note: "重复冻结",
	})
	must(t, err)
	if frozenAgain.Revision != frozen.Revision {
		t.Fatalf("repeat freeze bumped revision from %d to %d", frozen.Revision, frozenAgain.Revision)
	}
	// Frozen item stays in MyWork.
	myWorkFrozen, err := world.WorkItemProjects.MyWork(ctx, editorAct, workitemmodel.MyWorkQuery{})
	must(t, err)
	if !slices.ContainsFunc(myWorkFrozen.Items, func(item workitemmodel.MyWorkItem) bool { return item.Record.ID == bug.ID }) {
		t.Fatal("frozen item disappeared from my work")
	}
	// Frozen capabilities: unfreeze + terminate (for admin), no update/batchUpdate/transition/changeType, no writableFieldIds.
	frozenCaps, err := world.WorkItems.RecordCapabilities(ctx, adminAct, project.ID, []string{bug.ID})
	must(t, err)
	if !slices.Contains(frozenCaps.Items[0].Actions, workitemmodel.RecordCapabilityUnfreeze) ||
		!slices.Contains(frozenCaps.Items[0].Actions, workitemmodel.RecordCapabilityTerminate) ||
		slices.Contains(frozenCaps.Items[0].Actions, workitemmodel.RecordCapabilityUpdate) ||
		slices.Contains(frozenCaps.Items[0].Actions, workitemmodel.RecordCapabilityBatchUpdate) ||
		slices.Contains(frozenCaps.Items[0].Actions, workitemmodel.RecordCapabilityTransition) ||
		slices.Contains(frozenCaps.Items[0].Actions, workitemmodel.RecordCapabilityChangeType) ||
		len(frozenCaps.Items[0].WritableFieldIDs) != 0 {
		t.Fatalf("unexpected frozen capabilities: %+v", frozenCaps.Items[0])
	}

	// Terminate the frozen item with reason and internal note.
	preTermRev := currentWorkItemRevision(t, world, admin, project.ID, bug.ID)
	terminated, err := world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, bug.ID, workitemmodel.TerminateRecordInput{
		Revision: preTermRev, ReasonID: "dup", Note: "内部敏感终止备注",
	})
	must(t, err)
	if terminated.Termination == nil || terminated.Termination.ReasonID != "dup" ||
		terminated.Termination.Note != "内部敏感终止备注" || terminated.Freeze == nil {
		t.Fatalf("unexpected terminated+frozen state: term=%+v freeze=%+v", terminated.Termination, terminated.Freeze)
	}
	// Stale revision fails with 409 stale_revision.
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, bug.ID, workitemmodel.TerminateRecordInput{
		Revision: preTermRev, ReasonID: "dup",
	})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	// Repeat terminate is idempotent and writes no second event.
	termAgain, err := world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, bug.ID, workitemmodel.TerminateRecordInput{
		Revision: terminated.WorkItemRevision, ReasonID: "dup",
	})
	must(t, err)
	if termAgain.Revision != terminated.Revision {
		t.Fatalf("repeat terminate bumped revision from %d to %d", terminated.Revision, termAgain.Revision)
	}
	// Terminated item leaves open MyWork.
	myWorkTerm, err := world.WorkItemProjects.MyWork(ctx, editorAct, workitemmodel.MyWorkQuery{})
	must(t, err)
	if slices.ContainsFunc(myWorkTerm.Items, func(item workitemmodel.MyWorkItem) bool { return item.Record.ID == bug.ID }) {
		t.Fatal("terminated item stayed in my work")
	}
	// Capabilities while frozen+terminated: resume and unfreeze, no update/transition/changeType/terminate.
	termCaps, err := world.WorkItems.RecordCapabilities(ctx, adminAct, project.ID, []string{bug.ID})
	must(t, err)
	if !slices.Contains(termCaps.Items[0].Actions, workitemmodel.RecordCapabilityResume) ||
		!slices.Contains(termCaps.Items[0].Actions, workitemmodel.RecordCapabilityUnfreeze) ||
		slices.Contains(termCaps.Items[0].Actions, workitemmodel.RecordCapabilityTerminate) ||
		slices.Contains(termCaps.Items[0].Actions, workitemmodel.RecordCapabilityUpdate) ||
		len(termCaps.Items[0].WritableFieldIDs) != 0 {
		t.Fatalf("unexpected terminated+frozen capabilities: %+v", termCaps.Items[0])
	}

	// Copy of terminated+frozen item succeeds and starts open.
	copied, err := world.WorkItems.CopyWorkItem(ctx, adminAct, project.ID, bug.ID, workitemmodel.CopyWorkItemInput{}, "")
	must(t, err)
	if copied.Record.Termination != nil || copied.Record.Freeze != nil {
		t.Fatalf("copied item retained termination or freeze: term=%+v freeze=%+v", copied.Record.Termination, copied.Record.Freeze)
	}

	// List query shows open and terminated items by default, and built-in state filter works.
	defaultPage, err := world.WorkItemQuery.QueryRecords(ctx, workitemquery.MemberCaller(identityTestSubject(t, admin)), project.ID, workitemquery.RecordQueryInput{
		TypeIDs: []string{"bug"}, Limit: 20,
	})
	must(t, err)
	if len(defaultPage.Items) != 2 {
		t.Fatalf("default list query expected 2 bugs (terminated + open copy), got %d", len(defaultPage.Items))
	}
	for _, item := range defaultPage.Items {
		if item.ID == bug.ID && (item.Termination == nil || item.Termination.ReasonID != "dup" || item.Freeze == nil || item.CanEdit) {
			t.Fatalf("list query item missing termination/freeze or still editable: %+v", item)
		}
	}
	onlyTerminated, err := world.WorkItemQuery.QueryRecords(ctx, workitemquery.MemberCaller(identityTestSubject(t, admin)), project.ID, workitemquery.RecordQueryInput{
		TypeIDs: []string{"bug"}, Limit: 20,
		Filter: &workitemquery.RecordQueryFilter{Property: "state", Operator: "any_of", Value: json.RawMessage(`["terminated"]`)},
	})
	must(t, err)
	if len(onlyTerminated.Items) != 1 || onlyTerminated.Items[0].ID != bug.ID {
		t.Fatalf("state any_of [terminated] got %+v", onlyTerminated.Items)
	}
	excludeTerminated, err := world.WorkItemQuery.QueryRecords(ctx, workitemquery.MemberCaller(identityTestSubject(t, admin)), project.ID, workitemquery.RecordQueryInput{
		TypeIDs: []string{"bug"}, Limit: 20,
		Filter: &workitemquery.RecordQueryFilter{Property: "state", Operator: "none_of", Value: json.RawMessage(`["terminated"]`)},
	})
	must(t, err)
	if len(excludeTerminated.Items) != 1 || excludeTerminated.Items[0].ID != copied.Record.ID {
		t.Fatalf("state none_of [terminated] got %+v", excludeTerminated.Items)
	}

	// Events, history, hidden note on customer subscription payload, and follower notifications.
	var outboxPayload []byte
	var termEventCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), (array_agg(payload ORDER BY position DESC))[1]
		FROM event_outbox WHERE tenant_id=$1 AND project_id=$2 AND event_type=$3 AND payload#>>'{resource,id}'=$4`,
		admin.TenantID, project.ID, eventmodel.RecordTerminatedEvent, bug.ID).Scan(&termEventCount, &outboxPayload))
	if termEventCount != 1 {
		t.Fatalf("expected exactly 1 work_item.terminated outbox event, got %d", termEventCount)
	}
	projected, err := eventmodel.ProjectSubscriptionEvent(outboxPayload)
	must(t, err)
	if string(projected.Data["reasonId"]) != `"dup"` || projected.Data["note"] != nil {
		t.Fatalf("customer event projection leaked note or dropped reasonId: %s", projected.Data)
	}
	history, err := world.WorkItems.RecordHistory(ctx, viewerAct, project.ID, bug.ID, workitemmodel.RecordPageQuery{Limit: 20})
	must(t, err)
	foundTermHistory := false
	for _, entry := range history.Items {
		if entry.Type == eventmodel.RecordTerminatedEvent {
			foundTermHistory = true
			var entryData map[string]any
			must(t, json.Unmarshal(entry.Data, &entryData))
			if entryData["reasonId"] != "dup" || entryData["note"] != "内部敏感终止备注" {
				t.Fatalf("history entry missing reasonId or note: %s", entry.Data)
			}
		}
	}
	if !foundTermHistory {
		t.Fatal("work_item.terminated missing from record history")
	}
	notices, err := world.Notifications.MemberNotifications(ctx, identityTestSubject(t, viewer), notificationfixture.MemberNotificationQuery{
		ProjectID: project.ID,
	})
	must(t, err)
	if !slices.ContainsFunc(notices.Items, func(n notificationfixture.MemberNotification) bool { return n.RecordID == bug.ID }) {
		t.Fatalf("follower did not receive termination/freeze notification: %+v", notices.Items)
	}

	// Removing reason from definition keeps reasonId on the old terminated item.
	_, err = editAPITestProjectDefinition(t, world, admin, project.ID, func(d *configmodel.ProjectDefinition) {
		d.Types[0].TerminationReasons = nil
		d.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{
			Restore: &configmodel.WorkItemActionRule{ProjectEditors: true},
		}
	})
	must(t, err)
	reloaded, err := world.WorkItems.Record(ctx, adminAct, project.ID, bug.ID)
	must(t, err)
	if reloaded.Termination == nil || reloaded.Termination.ReasonID != "dup" {
		t.Fatalf("removed termination reason disappeared from old record: %+v", reloaded.Termination)
	}

	// Resuming keeps the freeze; editor with restore policy rule is allowed.
	resumed, err := world.WorkItems.ResumeRecord(ctx, policyEditorAct, project.ID, bug.ID, workitemmodel.ResumeRecordInput{
		Revision: currentWorkItemRevision(t, world, policyEditor, project.ID, bug.ID), Note: "恢复处理",
	})
	must(t, err)
	if resumed.Termination != nil || resumed.Freeze == nil {
		t.Fatalf("resume did not clear termination while preserving freeze: term=%+v freeze=%+v", resumed.Termination, resumed.Freeze)
	}
	// Repeat resume is idempotent.
	resumedAgain, err := world.WorkItems.ResumeRecord(ctx, policyEditorAct, project.ID, bug.ID, workitemmodel.ResumeRecordInput{
		Revision: resumed.WorkItemRevision,
	})
	must(t, err)
	if resumedAgain.Revision != resumed.Revision {
		t.Fatalf("repeat resume bumped revision from %d to %d", resumed.Revision, resumedAgain.Revision)
	}
	// Unfreeze clears freeze; repeat unfreeze is idempotent.
	unfrozen, err := world.WorkItems.UnfreezeRecord(ctx, editorAct, project.ID, bug.ID, workitemmodel.UnfreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, editor, project.ID, bug.ID),
	})
	must(t, err)
	if unfrozen.Freeze != nil {
		t.Fatalf("unfreeze did not clear freeze: %+v", unfrozen.Freeze)
	}
	unfrozenAgain, err := world.WorkItems.UnfreezeRecord(ctx, editorAct, project.ID, bug.ID, workitemmodel.UnfreezeRecordInput{
		Revision: unfrozen.WorkItemRevision,
	})
	must(t, err)
	if unfrozenAgain.Revision != unfrozen.Revision {
		t.Fatalf("repeat unfreeze bumped revision from %d to %d", unfrozen.Revision, unfrozenAgain.Revision)
	}

	// Done item cannot be terminated (409 record_already_completed).
	doneStatus := "closed"
	_, err = world.WorkItems.UpdateWorkItem(ctx, adminAct, project.ID, copied.Record.ID, workitemmodel.UpdateWorkItemInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, copied.Record.ID), Status: &doneStatus,
	})
	must(t, err)
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, copied.Record.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, copied.Record.ID),
	})
	requireDomainError(t, err, http.StatusConflict, "record_already_completed")

	// Archived item is refused with 409 record_archived for all 4 commands.
	archived, err := world.WorkItems.SetRecordArchived(ctx, adminAct, project.ID, copied.Record.ID,
		lifecycleFixtureRevision(t, world, admin, project.ID, copied.Record.ID), true)
	must(t, err)
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, archived.ID, workitemmodel.TerminateRecordInput{Revision: archived.WorkItemRevision})
	requireDomainError(t, err, http.StatusConflict, "record_archived")
	_, err = world.WorkItems.ResumeRecord(ctx, adminAct, project.ID, archived.ID, workitemmodel.ResumeRecordInput{Revision: archived.WorkItemRevision})
	requireDomainError(t, err, http.StatusConflict, "record_archived")
	_, err = world.WorkItems.FreezeRecord(ctx, adminAct, project.ID, archived.ID, workitemmodel.FreezeRecordInput{Revision: archived.WorkItemRevision})
	requireDomainError(t, err, http.StatusConflict, "record_archived")
	_, err = world.WorkItems.UnfreezeRecord(ctx, adminAct, project.ID, archived.ID, workitemmodel.UnfreezeRecordInput{Revision: archived.WorkItemRevision})
	requireDomainError(t, err, http.StatusConflict, "record_archived")
}

func TestRecordTerminationAndFreezeBlockedWritersOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "term-writers"}
	project, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: "写拦截验证", TemplateID: "content"})
	must(t, err)
	// Enable plan baselines on asset so baseline writes reach the mutability guard instead of plan_baseline_disabled.
	cfg, err := editAPITestProjectDefinition(t, world, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		for i := range definition.Types {
			if definition.Types[i].ID == "asset" {
				definition.Types[i].Baseline = &configmodel.ProjectWorkItemBaselinePolicy{Enabled: true}
			}
		}
	})
	must(t, err)
	adminAct := workItemActorForAPITest(t, admin)
	planAct := planningActorForAPITest(t, admin)

	shot, err := world.WorkItems.CreateWorkItem(ctx, adminAct, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "shot", Title: "关联镜头"}, "")
	must(t, err)
	target, err := world.WorkItems.CreateWorkItem(ctx, adminAct, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "asset", Title: "受保护素材", Values: map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)},
	}, "")
	must(t, err)
	otherShot, err := world.WorkItems.CreateWorkItem(ctx, adminAct, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "shot", Title: "另一镜头"}, "")
	must(t, err)
	existingLink := workitemmodel.Link{RelationID: "cast", SourceID: shot.ID, TargetID: target.ID}
	_, err = world.WorkItems.CreateLink(ctx, adminAct, project.ID, existingLink)
	must(t, err)

	assertBlocked := func(wantCode string) {
		t.Helper()
		rev := currentWorkItemRevision(t, world, admin, project.ID, target.ID)
		newTitle := "尝试修改标题"
		_, err := world.WorkItems.UpdateWorkItem(ctx, adminAct, project.ID, target.ID, workitemmodel.UpdateWorkItemInput{
			Revision: rev, Title: &newTitle,
		})
		requireDomainError(t, err, http.StatusConflict, wantCode)

		nextStatus := target.Workflow.Statuses[1].ID
		_, err = world.WorkItems.UpdateWorkItem(ctx, adminAct, project.ID, target.ID, workitemmodel.UpdateWorkItemInput{
			Revision: rev, Status: &nextStatus,
		})
		requireDomainError(t, err, http.StatusConflict, wantCode)

		// Adding a sub-task under the blocked item is refused.
		_, err = world.WorkItems.CreateWorkItem(ctx, adminAct, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "task", Title: "新增子任务", OwnerID: target.ID,
		}, "")
		requireDomainError(t, err, http.StatusConflict, wantCode)

		// Adding and removing links are refused.
		_, err = world.WorkItems.CreateLink(ctx, adminAct, project.ID, workitemmodel.Link{
			RelationID: "cast", SourceID: otherShot.ID, TargetID: target.ID,
		})
		requireDomainError(t, err, http.StatusConflict, wantCode)
		requireDomainError(t, world.WorkItems.DeleteLink(ctx, adminAct, project.ID, existingLink), http.StatusConflict, wantCode)

		// Type change is refused.
		_, err = world.WorkItems.PreviewRecordTypeChange(ctx, adminAct, project.ID, target.ID, workitemmodel.RecordTypeChangeInput{
			TargetTypeID: "shot", ExpectedRevision: rev,
		})
		requireDomainError(t, err, http.StatusConflict, wantCode)

		// Workflow migration preview reports per-item refusal.
		migPreview, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, adminAct, project.ID, workitemmodel.RecordWorkflowMigrationInput{
			ExpectedConfigRevision: cfg.Revision,
			Records:                []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: target.ID, ExpectedRevision: rev}},
		})
		must(t, err)
		if migPreview.CanApply || len(migPreview.Items) != 1 || !slices.ContainsFunc(migPreview.Items[0].Issues, func(issue configmodel.ConfigurationIssue) bool {
			return issue.Code == wantCode
		}) {
			t.Fatalf("workflow migration preview did not report %s: %+v", wantCode, migPreview)
		}

		// Batch update preview reports per-item refusal.
		batchPreview, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, adminAct, project.ID, workitemmodel.RecordBatchUpdateInput{
			ExpectedConfigRevision: cfg.Revision,
			Items:                  []workitemmodel.RecordBatchUpdateItem{{ID: target.ID, Revision: rev, Title: &newTitle}},
		})
		must(t, err)
		if batchPreview.CanApply || len(batchPreview.Items) != 1 || batchPreview.Items[0].Code != wantCode {
			t.Fatalf("batch update preview did not report %s: %+v", wantCode, batchPreview)
		}

		// Planning mutations (baseline creation, plan update) are refused.
		_, err = world.Planning.CreateRecordPlanBaseline(ctx, planAct, project.ID, target.ID, planningmodel.CreateRecordPlanBaselineInput{Name: "基线"})
		requireDomainError(t, err, http.StatusConflict, wantCode)

		// Allowed operations: reading, comments, followers.
		_, err = world.WorkItems.Record(ctx, adminAct, project.ID, target.ID)
		must(t, err)
		_, err = world.WorkItems.CreateRecordComment(ctx, adminAct, project.ID, target.ID, workitemmodel.CreateRecordCommentInput{Body: "允许评论-" + wantCode}, "")
		must(t, err)
		must(t, world.WorkItems.SetRecordFollower(ctx, adminAct, project.ID, target.ID, admin.MemberID, true))
	}

	// 1) Frozen only -> 409 record_frozen.
	_, err = world.WorkItems.FreezeRecord(ctx, adminAct, project.ID, target.ID, workitemmodel.FreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, target.ID),
	})
	must(t, err)
	assertBlocked("record_frozen")

	// 2) Frozen + Terminated -> 409 record_terminated (terminated wins).
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, target.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, target.ID),
	})
	must(t, err)
	assertBlocked("record_terminated")

	// 3) Unfreeze while still terminated -> still 409 record_terminated.
	_, err = world.WorkItems.UnfreezeRecord(ctx, adminAct, project.ID, target.ID, workitemmodel.UnfreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, target.ID),
	})
	must(t, err)
	assertBlocked("record_terminated")

	// Archiving a terminated item stays allowed.
	archived, err := world.WorkItems.SetRecordArchived(ctx, adminAct, project.ID, target.ID,
		lifecycleFixtureRevision(t, world, admin, project.ID, target.ID), true)
	must(t, err)
	if archived.ArchivedAt == nil {
		t.Fatal("archiving a terminated work item did not set archivedAt")
	}
}

func TestRecordTerminationNodeFlowAndPredecessorOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "term-node-flow"}
	qaOne := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	qaTwo := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	dev := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}

	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "节点流终止空间")
	must(t, err)
	v1 := publishAPITestTemplate(t, world, admin, space.ID, projectfixture.NodeFlowDefinition())
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "节点流终止项目", SpaceID: space.ID}, v1)
	must(t, err)
	for _, member := range []testworld.Actor{qaOne, qaTwo, dev} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	adminAct := workItemActorForAPITest(t, admin)
	qaOneAct := workItemActorForAPITest(t, qaOne)
	qaTwoAct := workItemActorForAPITest(t, qaTwo)

	item, err := world.WorkItems.CreateWorkItem(ctx, adminAct, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "中断后恢复的节点流",
		RoleAssignments: map[string][]string{
			"lead":      {admin.MemberID},
			"developer": {dev.MemberID},
			"qa":        {qaOne.MemberID, qaTwo.MemberID},
		},
	}, "")
	must(t, err)

	// Advance intake -> build + verify (all-signer node), and record one of two confirmations.
	_, err = world.Nodes.ActOnRecordNode(ctx, adminAct, project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, admin, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm",
		Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	flowBefore, err := world.Nodes.ActOnRecordNode(ctx, qaOneAct, project.ID, item.ID, "verify", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, qaOne, project.ID, item.ID, "verify"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	findNode := func(flow workitemmodel.RecordNodeFlow, id string) configmodel.RecordNode {
		t.Helper()
		for _, n := range flow.Nodes {
			if n.NodeID == id {
				return n
			}
		}
		t.Fatalf("node %s not found in %+v", id, flow.Nodes)
		return configmodel.RecordNode{}
	}
	verifyBefore := findNode(flowBefore, "verify")
	if verifyBefore.State != "active" || len(verifyBefore.ConfirmedMemberIDs) != 1 {
		t.Fatalf("expected active verify node with 1 confirmation, got %+v", verifyBefore)
	}

	// Freeze blocks node actions and assignee edits with 409 record_frozen.
	_, err = world.WorkItems.FreezeRecord(ctx, adminAct, project.ID, item.ID, workitemmodel.FreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, item.ID),
	})
	must(t, err)
	_, err = world.Nodes.ActOnRecordNode(ctx, qaTwoAct, project.ID, item.ID, "verify", workitemmodel.RecordNodeActionInput{
		Revision: verifyBefore.ActionRevision, Attempt: verifyBefore.Attempt, Action: "confirm",
	})
	requireDomainError(t, err, http.StatusConflict, "record_frozen")
	_, err = world.WorkItems.UnfreezeRecord(ctx, adminAct, project.ID, item.ID, workitemmodel.UnfreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, item.ID),
	})
	must(t, err)

	// Terminating revokes the pending vote on verify and blocks node actions with 409 record_terminated.
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, item.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, item.ID),
	})
	must(t, err)
	flowTerm, err := world.Nodes.RecordNodeFlow(ctx, qaTwoAct, project.ID, item.ID)
	must(t, err)
	verifyTerm := findNode(flowTerm, "verify")
	if len(verifyTerm.ConfirmedMemberIDs) != 0 || verifyTerm.CanSubmit {
		t.Fatalf("expected revoked votes and non-submittable node while terminated, got %+v", verifyTerm)
	}
	_, err = world.Nodes.ActOnRecordNode(ctx, qaTwoAct, project.ID, item.ID, "verify", workitemmodel.RecordNodeActionInput{
		Revision: verifyBefore.ActionRevision, Attempt: verifyBefore.Attempt, Action: "confirm",
	})
	requireDomainError(t, err, http.StatusConflict, "record_terminated")

	// Resuming keeps the active attempt (same attempt number) without creating a new attempt; re-confirming advances the node.
	_, err = world.WorkItems.ResumeRecord(ctx, adminAct, project.ID, item.ID, workitemmodel.ResumeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, item.ID),
	})
	must(t, err)
	flowResumed, err := world.Nodes.RecordNodeFlow(ctx, qaOneAct, project.ID, item.ID)
	must(t, err)
	verifyResumed := findNode(flowResumed, "verify")
	if verifyResumed.State != "active" || verifyResumed.Attempt != verifyBefore.Attempt || len(verifyResumed.ConfirmedMemberIDs) != 0 {
		t.Fatalf("expected resumed verify node on same attempt with 0 votes, got %+v", verifyResumed)
	}
	_, err = world.Nodes.ActOnRecordNode(ctx, qaOneAct, project.ID, item.ID, "verify", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, qaOne, project.ID, item.ID, "verify"), Attempt: verifyResumed.Attempt, Action: "confirm",
	})
	must(t, err)
	flowAfter, err := world.Nodes.ActOnRecordNode(ctx, qaTwoAct, project.ID, item.ID, "verify", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, qaTwo, project.ID, item.ID, "verify"), Attempt: verifyResumed.Attempt, Action: "confirm",
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"验证通过"`)},
	})
	must(t, err)
	if findNode(flowAfter, "verify").State != "completed" {
		t.Fatalf("resumed verify node did not complete after both confirmations: %+v", findNode(flowAfter, "verify"))
	}

	// Predecessor dependency: terminating an unfinished predecessor does not block the successor.
	swProject, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: "前置终止依赖", TemplateID: "software"})
	must(t, err)
	parent, err := world.WorkItems.CreateWorkItem(ctx, adminAct, swProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "需求"}, "")
	must(t, err)
	pack, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, admin), swProject.ID, parent.ID, "requirement_delivery", planningmodel.CreateTaskTemplateApplyInput{})
	must(t, err)
	first, second := pack.Items[0], pack.Items[1]
	inProgress := "in_progress"
	_, err = world.WorkItems.UpdateRecord(ctx, adminAct, swProject.ID, second.ID, workitemtx.UpdateRecordTxInput{Revision: second.Revision, Status: &inProgress})
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, swProject.ID, first.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, swProject.ID, first.ID),
	})
	must(t, err)
	moved, err := world.WorkItems.UpdateRecord(ctx, adminAct, swProject.ID, second.ID, workitemtx.UpdateRecordTxInput{Revision: second.Revision, Status: &inProgress})
	must(t, err)
	if moved.Status != inProgress {
		t.Fatalf("successor could not start after predecessor termination: %+v", moved)
	}
}
