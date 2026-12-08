package store_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseRecordArchive(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "归档测试项目", TemplateID: "content"})
	must(t, err)
	actor.RequestID = "archive-integration"
	viewer := store.Principal{TenantID: actor.TenantID, MemberID: "fang"}
	editor := store.Principal{TenantID: actor.TenantID, MemberID: "zhou"}
	for _, member := range []struct{ id, role string }{{viewer.MemberID, "viewer"}, {editor.MemberID, "editor"}, {"chen", "editor"}} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(actor), project.ID, member.id, member.role)
		must(t, err)
	}
	limit := 1
	_, err = editProjectDefinition(ctx, repo, actor, project.ID, func(definition *store.ProjectDefinition) {
		for i := range definition.Relations {
			if definition.Relations[i].ID == "cast" {
				definition.Relations[i].SourceMax = &limit
			}
		}
	})
	must(t, err)
	shot, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "shot", Title: "归档角色镜头"}, "")
	must(t, err)
	const startDate = "2026-12-05"
	assetInput := store.CreateRecordInput{TypeID: "asset", Title: "已关联素材",
		Values:      map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)},
		AssigneeIDs: []string{editor.MemberID, "chen"}, Schedule: &store.Schedule{StartDate: startDate},
	}
	asset, err := createRecordForTest(repo, ctx, actor, project.ID, assetInput, "")
	must(t, err)
	assetInput.Title, assetInput.AssigneeIDs = "第二个素材", nil
	other, err := createRecordForTest(repo, ctx, actor, project.ID, assetInput, "")
	must(t, err)
	task, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{
		TypeID: "task", Title: "可归档任务", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	link := store.Link{RelationID: "cast", SourceID: shot.ID, TargetID: asset.ID}
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(actor), project.ID, link)
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, viewer, project.ID, asset.ID, lifecycleFixtureRevision(t, repo, viewer, project.ID, asset.ID), true)
	requireLifecycleError(t, err, http.StatusForbidden, "project_read_only")
	_, err = setWorkItemArchived(repo, ctx, editor, project.ID, asset.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, asset.ID), true)
	requireLifecycleError(t, err, http.StatusForbidden, "record_lifecycle_topology_authority_required")
	activeRevision := lifecycleFixtureRevision(t, repo, actor, project.ID, asset.ID)
	archivedAsset, err := setWorkItemArchived(repo, ctx, actor, project.ID, asset.ID, activeRevision, true)
	must(t, err)
	if archivedAsset.Revision != asset.Revision+1 || archivedAsset.ArchivedAt == nil ||
		archivedAsset.ID != asset.ID || !slices.Equal(archivedAsset.AssigneeIDs, asset.AssigneeIDs) {
		t.Fatalf("archive did not retain the work item identity or assignments: %+v", archivedAsset)
	}
	_, err = setWorkItemArchived(repo, ctx, actor, project.ID, asset.ID, activeRevision, true)
	requireLifecycleError(t, err, http.StatusConflict, "stale_revision")
	again, err := setWorkItemArchived(repo, ctx, actor, project.ID, asset.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, asset.ID), true)
	must(t, err)
	if again.Revision != archivedAsset.Revision || !again.ArchivedAt.Equal(*archivedAsset.ArchivedAt) {
		t.Fatalf("unchanged archive state was revised: %+v", again)
	}
	workspace, err := readWorkItemWorkspace(repo, ctx, viewer, project.ID)
	must(t, err)
	if workspace.Role != "viewer" || len(workspace.Links) != 0 || slices.ContainsFunc(workspace.Records, func(record store.Record) bool { return record.ID == asset.ID }) {
		t.Fatalf("active workspace leaked an archived work item or its connection: %+v", workspace)
	}
	name := "不应允许编辑归档项"
	_, err = updateRecordForTest(repo, ctx, editor, project.ID, asset.ID, store.UpdateRecordInput{Revision: archivedAsset.Revision, Title: &name})
	requireLifecycleError(t, err, http.StatusNotFound, "record_not_found")
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(actor), project.ID, link)
	requireLifecycleError(t, err, http.StatusNotFound, "record_not_found")
	requireLifecycleError(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(actor), project.ID, link), http.StatusConflict, "record_link_archived")
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(actor), project.ID, store.Link{RelationID: "cast", SourceID: shot.ID, TargetID: other.ID})
	requireLifecycleError(t, err, http.StatusConflict, "relation_limit")
	requireLifecycleError(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(actor), project.ID, editor.MemberID), http.StatusConflict, "member_has_assignments")
	archivedTask, err := setWorkItemArchived(repo, ctx, actor, project.ID, task.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, task.ID), true)
	must(t, err)
	myWork, err := readWorkItemMyWork(repo, ctx, editor, store.MyWorkQuery{})
	must(t, err)
	if slices.ContainsFunc(myWork.Items, func(item store.MyWorkItem) bool { return item.Record.ID == asset.ID || item.Record.ID == task.ID }) {
		t.Fatal("archived assignments appeared in my work")
	}
	page, err := readWorkItemArchivedRecords(repo, ctx, viewer, project.ID, store.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != task.ID || page.NextCursor == "" {
		t.Fatalf("wrong archive first page: %+v", page)
	}
	page, err = readWorkItemArchivedRecords(repo, ctx, viewer, project.ID, store.RecordPageQuery{Limit: 1, Cursor: page.NextCursor})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != asset.ID || page.NextCursor != "" {
		t.Fatalf("wrong archive second page: %+v", page)
	}
	_, err = readWorkItemArchivedRecords(repo, ctx, actor, project.ID, store.RecordPageQuery{Cursor: "garbage"})
	requireLifecycleError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = readWorkItemArchivedRecords(repo, ctx, actor, project.ID, store.RecordPageQuery{Limit: 101})
	requireLifecycleError(t, err, http.StatusBadRequest, "invalid_limit")
	_, err = readWorkItemArchivedRecords(repo, ctx, store.Principal{TenantID: "another-tenant", MemberID: actor.MemberID}, project.ID, store.RecordPageQuery{})
	requireLifecycleError(t, err, http.StatusNotFound, "project_not_found")
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_failed_archived_assignment_cleanup
		CHECK (event_type <> 'work_item.assignees_changed') NOT VALID`)
	must(t, err)
	removeErr := definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(actor), project.ID, editor.MemberID)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_failed_archived_assignment_cleanup`)
	must(t, err)
	if removeErr == nil {
		t.Fatal("forced assignment event failure did not abort member removal")
	}
	unchanged, err := readWorkItemArchivedRecords(repo, ctx, editor, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(unchanged.Items) != 2 || unchanged.Items[0].Revision != archivedTask.Revision || unchanged.Items[1].Revision != archivedAsset.Revision ||
		!slices.Equal(unchanged.Items[0].AssigneeIDs, archivedTask.AssigneeIDs) || !slices.Equal(unchanged.Items[1].AssigneeIDs, archivedAsset.AssigneeIDs) {
		t.Fatalf("failed membership removal changed archived records: %+v", unchanged)
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(actor), project.ID, editor.MemberID))
	_, err = readWorkItemArchivedRecords(repo, ctx, editor, project.ID, store.RecordPageQuery{})
	requireLifecycleError(t, err, http.StatusNotFound, "project_not_found")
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
	_, err = setWorkItemArchived(repo, ctx, actor, project.ID, asset.ID, archivedAsset.WorkItemRevision, false)
	requireLifecycleError(t, err, http.StatusConflict, "stale_revision")
	restorableRevision := lifecycleFixtureRevision(t, repo, actor, project.ID, asset.ID)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_failed_restore CHECK (event_type <> 'work_item.restored') NOT VALID`)
	must(t, err)
	_, restoreErr := setWorkItemArchived(repo, ctx, actor, project.ID, asset.ID, restorableRevision, false)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_failed_restore`)
	must(t, err)
	if restoreErr == nil {
		t.Fatal("forced event failure did not abort the restore")
	}
	restored, err := setWorkItemArchived(repo, ctx, actor, project.ID, asset.ID, restorableRevision, false)
	must(t, err)
	if restored.ID != asset.ID || restored.Revision != archivedAsset.Revision+2 || restored.ArchivedAt != nil ||
		restored.TypeID != asset.TypeID || restored.Status != asset.Status || !slices.Equal(restored.AssigneeIDs, []string{"chen"}) ||
		restored.Schedule == nil || restored.Schedule.StartDate != startDate || string(restored.Values["asset_class"]) != `"character"` {
		t.Fatalf("restore did not return the preserved data: %+v", restored)
	}
	workspace, err = readWorkItemWorkspace(repo, ctx, actor, project.ID)
	must(t, err)
	if workspace.Role != "admin" || !slices.Equal(workspace.Links, []store.Link{link}) {
		t.Fatalf("restore did not expose the original link: %+v", workspace.Links)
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

func exerciseArchivedDependencies(t *testing.T, repo *store.Store, actor store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "归档前后置依赖", TemplateID: "software"})
	must(t, err)
	parent, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "母工作项"}, "")
	must(t, err)
	pack, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, actor, project.ID, parent.ID, "requirement_delivery", store.ApplyTaskTemplateInput{})
	must(t, err)
	first, second := pack.Items[0], pack.Items[1]
	archive := func(record store.Record, archived bool) store.Record {
		t.Helper()
		updated, err := setWorkItemArchived(repo, ctx, actor, project.ID, record.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, record.ID), archived)
		must(t, err)
		return updated
	}
	move := func(record store.Record, status string) store.Record {
		t.Helper()
		updated, err := updateRecordForTest(repo, ctx, actor, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Status: &status})
		must(t, err)
		return updated
	}
	_, err = setWorkItemArchived(repo, ctx, actor, project.ID, parent.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, parent.ID), true)
	requireLifecycleError(t, err, http.StatusConflict, "record_has_active_children")
	_, err = setWorkItemArchived(repo, ctx, actor, project.ID, first.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, first.ID), true)
	requireLifecycleError(t, err, http.StatusConflict, "record_has_active_dependents")
	second = archive(second, true)
	first = archive(first, true)
	second = archive(second, false)
	inProgress := "in_progress"
	_, err = updateRecordForTest(repo, ctx, actor, project.ID, second.ID, store.UpdateRecordInput{Revision: second.Revision, Status: &inProgress})
	requireLifecycleError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	first = archive(first, false)
	first = move(move(first, "in_progress"), "done")
	first = archive(first, true)
	second = move(second, "in_progress")
	first = archive(first, false)
	first = move(first, "in_progress")
	second = archive(second, true)
	first = archive(first, true)
	parent = archive(parent, true)
	_, err = setWorkItemArchived(repo, ctx, actor, project.ID, second.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, second.ID), false)
	requireLifecycleError(t, err, http.StatusConflict, "record_owner_archived")
	parent = archive(parent, false)
	_, err = setWorkItemArchived(repo, ctx, actor, project.ID, second.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, second.ID), false)
	requireLifecycleError(t, err, http.StatusConflict, "record_predecessor_archived")
	first = archive(first, false)
	second = archive(second, false)
	if second.Status != "in_progress" || second.OwnerID != parent.ID || !slices.Equal(second.PredecessorIDs, []string{first.ID}) {
		t.Fatalf("dependency or state lost after restoration: %+v", second)
	}

	parentRace, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "并发归档"}, "")
	must(t, err)
	archiving, creating := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := setWorkItemArchived(repo, ctx, actor, project.ID, parentRace.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, parentRace.ID), true)
		archiving <- err
	}()
	go func() {
		_, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "task", Title: "并发子任务", OwnerID: parentRace.ID}, "")
		creating <- err
	}()
	archiveErr, createErr := <-archiving, <-creating
	if archiveErr == nil {
		requireLifecycleError(t, createErr, http.StatusNotFound, "record_not_found")
	} else {
		must(t, createErr)
		requireLifecycleError(t, archiveErr, http.StatusConflict, "record_has_active_children")
	}
}

func requireLifecycleError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var domain *store.Error
	if !errors.As(err, &domain) || domain.Status != status || domain.Code != code {
		t.Fatalf("wanted %s (%d), got %v", code, status, err)
	}
}
