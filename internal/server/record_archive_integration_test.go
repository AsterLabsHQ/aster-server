package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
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
	shot, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "shot", Title: "归档角色镜头"}, "")
	must(t, err)
	const startDate = "2026-12-05"
	assetInput := workitemmodel.CreateWorkItemInput{TypeID: "asset", Title: "已关联素材",
		Values:      map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)},
		AssigneeIDs: []string{editor.MemberID, "chen"}, Schedule: &workitemmodel.Schedule{StartDate: startDate},
	}
	asset, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, assetInput, "")
	must(t, err)
	assetInput.Title, assetInput.AssigneeIDs = "第二个素材", nil
	other, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, assetInput, "")
	must(t, err)
	task, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: "可归档任务", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	link := workitemmodel.Link{RelationID: "cast", SourceID: shot.ID, TargetID: asset.ID}
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), project.ID, link)
	must(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, viewer), project.ID, asset.ID, lifecycleFixtureRevision(t, world, viewer, project.ID, asset.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), project.ID, asset.ID, lifecycleFixtureRevision(t, world, editor, project.ID, asset.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_lifecycle_topology_authority_required")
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
	myWork, err := world.WorkItems.MyWork(ctx, workItemActorForAPITest(t, editor), workitemmodel.MyWorkQuery{})
	must(t, err)
	if slices.ContainsFunc(myWork.Items, func(item workitemmodel.MyWorkItem) bool {
		return item.Record.ID == asset.ID || item.Record.ID == task.ID
	}) {
		t.Fatal("archived assignments appeared in my work")
	}
	page, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != task.ID || page.NextCursor == "" {
		t.Fatalf("wrong archive first page: %+v", page)
	}
	page, err = world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordPageQuery{Limit: 1, Cursor: page.NextCursor})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != asset.ID || page.NextCursor != "" {
		t.Fatalf("wrong archive second page: %+v", page)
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
	parent, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "母工作项"}, "")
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

	parentRace, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "并发归档"}, "")
	must(t, err)
	archiving, creating := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, parentRace.ID, lifecycleFixtureRevision(t, world, actor, project.ID, parentRace.ID), true)
		archiving <- err
	}()
	go func() {
		_, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "并发子任务", OwnerID: parentRace.ID}, "")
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
