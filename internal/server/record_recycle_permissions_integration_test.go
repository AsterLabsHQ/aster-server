package server_test

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func assertPermissionGroupRevocationOverlap(t *testing.T, db *sql.DB, editor testworld.Actor, projectID, groupID string, status int, code string, write func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	before := actionPolicyCounts(t, db, editor.TenantID, projectID)
	revocation, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer revocation.Rollback()
	var blocker int
	must(t, revocation.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM tenant_permission_groups
		WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, editor.TenantID, groupID).Scan(&blocker))
	_, err = revocation.ExecContext(ctx, `DELETE FROM tenant_permission_group_members
		WHERE (tenant_id,group_id,member_id)=($1,$2,$3)`, editor.TenantID, groupID, editor.MemberID)
	must(t, err)
	result := make(chan error, 1)
	go func() {
		result <- write(ctx)
	}()
	pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "", result)
	must(t, revocation.Commit())
	select {
	case err := <-result:
		requireDomainError(t, err, status, code)
	case <-ctx.Done():
		t.Fatalf("record command did not finish after group revocation: %v", ctx.Err())
	}
	if after := actionPolicyCounts(t, db, editor.TenantID, projectID); after != before {
		t.Fatalf("write racing with permission revocation committed side effects: %v -> %v", before, after)
	}
}

func TestRecordRecyclePermissionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	otherEditor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	app := testworld.Actor{TenantID: admin.TenantID, AppID: "app", InstallationID: "installation"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "项目回收站授权空间")
	must(t, err)
	for _, actor := range []testworld.Actor{editor, otherEditor, viewer} {
		_, err = world.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	group, err := world.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "工作项回收组", MemberIDs: []string{editor.MemberID, viewer.MemberID},
	})
	must(t, err)
	const creatorType, groupType, hiddenType, legacyType = "creator-recycle", "group-recycle", "hidden-recycle", "old-recycle"
	draft := projectfixture.NodeFlowDefinition()
	draft.Types = append(draft.Types,
		configmodel.ProjectWorkItemType{ID: creatorType, Key: creatorType, Name: "创建人可操作"},
		configmodel.ProjectWorkItemType{ID: groupType, Key: groupType, Name: "权限组可恢复"},
		configmodel.ProjectWorkItemType{ID: hiddenType, Key: hiddenType, Name: "仅参与人员可见", Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: legacyType, Key: legacyType, Name: "未知配置的既有类型"},
		configmodel.ProjectWorkItemType{ID: "private-child", Key: "private-child", Name: "受限子任务", Visibility: "participants", IsTask: true},
	)
	initial := publishAPITestTemplate(t, world, admin, space.ID, draft)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "回收工作项权限", SpaceID: space.ID}, initial)
	must(t, err)
	for _, member := range []struct {
		actor testworld.Actor
		role  string
	}{{editor, "editor"}, {otherEditor, "editor"}, {viewer, "viewer"}} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.actor.MemberID, member.role)
		must(t, err)
	}
	create := func(actor testworld.Actor, input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, input, "")
		must(t, err)
		return item
	}
	remove := func(actor testworld.Actor, item workitemmodel.Record) {
		t.Helper()
		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, lifecycleFixtureRevision(t, world, actor, project.ID, item.ID)))
	}
	recover := func(actor testworld.Actor, item workitemmodel.Record) workitemfixture.RecordRecycleBinEntry {
		t.Helper()
		entry, err := world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, recycleFixtureRevision(t, world, actor, project.ID, item.ID))
		must(t, err)
		return entry
	}
	list := func(actor testworld.Actor, input workitemmodel.RecordPageQuery) workitemfixture.RecordRecycleBinPage {
		t.Helper()
		page, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, actor), project.ID, input)
		must(t, err)
		return page
	}
	assertItems := func(page workitemfixture.RecordRecycleBinPage, records ...workitemmodel.Record) {
		t.Helper()
		if len(page.Items) != len(records) {
			t.Fatalf("unexpected recycle entries: %+v", page)
		}
		for i, item := range page.Items {
			if item.ID != records[i].ID || item.Title != records[i].Title || !item.Revision.Valid() {
				t.Fatalf("incorrect recycle entry or hidden row leaked: %+v", page)
			}
		}
	}
	legacy := create(admin, workitemmodel.CreateWorkItemInput{TypeID: legacyType, Title: "旧配置默认只让管理员处理"})
	mine := create(editor, workitemmodel.CreateWorkItemInput{TypeID: creatorType, Title: "我创建的旧工作项"})
	archived := create(editor, workitemmodel.CreateWorkItemInput{TypeID: creatorType, Title: "我创建且已归档的旧工作项"})
	archived, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, world, admin, project.ID, archived.ID), true)
	must(t, err)
	roleItem := create(admin, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "由当前流程负责人管理旧实例",
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}},
	})
	remove(admin, legacy)
	assertItems(list(editor, workitemmodel.RecordPageQuery{}))
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), project.ID, mine.ID, lifecycleFixtureRevision(t, world, editor, project.ID, mine.ID)), http.StatusForbidden, "record_action_forbidden")
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, legacy.ID, recycleFixtureRevision(t, world, editor, project.ID, legacy.ID))
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	assertItems(list(admin, workitemmodel.RecordPageQuery{}), legacy)

	liveDraft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	if liveDraft.BaseProjectRevision != 1 {
		t.Fatalf("expected first project publication, got %d", liveDraft.BaseProjectRevision)
	}
	draft = liveDraft.Configuration
	for i := range draft.Types {
		kind := &draft.Types[i]
		switch kind.ID {
		case creatorType:
			kind.ActionPolicy = &configmodel.WorkItemActionPolicy{
				Delete: &configmodel.WorkItemActionRule{Creator: true}, Recover: &configmodel.WorkItemActionRule{Creator: true},
				Archive: &configmodel.WorkItemActionRule{}, Restore: &configmodel.WorkItemActionRule{},
			}
		case groupType:
			kind.ActionPolicy = &configmodel.WorkItemActionPolicy{
				Delete: &configmodel.WorkItemActionRule{Assignees: true}, Recover: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}},
			}
		case hiddenType:
			kind.ActionPolicy = &configmodel.WorkItemActionPolicy{
				Delete: &configmodel.WorkItemActionRule{ProjectEditors: true}, Recover: &configmodel.WorkItemActionRule{ProjectEditors: true},
			}
		case "delivery":
			kind.ActionPolicy = &configmodel.WorkItemActionPolicy{
				Delete: &configmodel.WorkItemActionRule{RoleIDs: []string{"lead"}}, Recover: &configmodel.WorkItemActionRule{RoleIDs: []string{"lead"}},
			}
		}
	}
	_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, draft)
	must(t, err)
	assertItems(list(editor, workitemmodel.RecordPageQuery{}))
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), project.ID, mine.ID, lifecycleFixtureRevision(t, world, editor, project.ID, mine.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), project.ID, archived.ID, lifecycleFixtureRevision(t, world, editor, project.ID, archived.ID), false)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")

	other := create(admin, workitemmodel.CreateWorkItemInput{TypeID: creatorType, Title: "其他创建人的可读工作项"})
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), project.ID, other.ID, lifecycleFixtureRevision(t, world, editor, project.ID, other.ID)), http.StatusForbidden, "record_action_forbidden")
	groupItem := create(admin, workitemmodel.CreateWorkItemInput{
		TypeID: groupType, Title: "由指派成员删除、由权限组恢复", AssigneeIDs: []string{editor.MemberID},
	})
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, otherEditor), project.ID, groupItem.ID, lifecycleFixtureRevision(t, world, otherEditor, project.ID, groupItem.ID)), http.StatusForbidden, "record_action_forbidden")
	for _, expected := range []struct {
		actor   testworld.Actor
		allowed bool
		reason  string
	}{{editor, false, "record_lifecycle_topology_authority_required"}, {otherEditor, false, "record_action_forbidden"}} {
		preview, err := world.Definition.PreviewProjectPermissions(ctx, definitionActorForAPITest(t, admin), project.ID, definitionfixture.ProjectPermissionPreviewInput{
			MemberID: expected.actor.MemberID, TypeID: groupType, RecordID: groupItem.ID,
		})
		must(t, err)
		if preview.Record == nil || !preview.Record.Read.Allowed || preview.Record.Delete.Allowed != expected.allowed || preview.Record.Delete.Reason != expected.reason {
			t.Fatalf("delete preview did not match enforcement for %s: %+v", expected.actor.MemberID, preview.Record)
		}
	}
	private := create(admin, workitemmodel.CreateWorkItemInput{TypeID: hiddenType, Title: "宽动作授权不可替代行可见性"})
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), project.ID, private.ID, lifecycleFixtureRevision(t, world, editor, project.ID, private.ID)), http.StatusNotFound, "record_not_found")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, viewer), project.ID, groupItem.ID, lifecycleFixtureRevision(t, world, viewer, project.ID, groupItem.ID)), http.StatusForbidden, "project_admin_required")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, app), project.ID, groupItem.ID, lifecycleFixtureRevision(t, world, app, project.ID, groupItem.ID)), http.StatusForbidden, "application_operation_forbidden")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), project.ID, mine.ID,
		lifecycleFixtureRevision(t, world, editor, project.ID, mine.ID)), http.StatusForbidden, "record_lifecycle_topology_authority_required")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), project.ID, groupItem.ID,
		lifecycleFixtureRevision(t, world, editor, project.ID, groupItem.ID)), http.StatusForbidden, "record_lifecycle_topology_authority_required")
	remove(admin, mine)
	remove(admin, other)
	remove(admin, groupItem)
	remove(admin, private)

	first := list(editor, workitemmodel.RecordPageQuery{Limit: 1})
	assertItems(first, groupItem)
	if first.NextCursor == "" || first.Items[0].DeletedByMemberID != admin.MemberID {
		t.Fatalf("first authorized row lost cursor or its deletion author: %+v", first)
	}
	last := list(editor, workitemmodel.RecordPageQuery{Limit: 1, Cursor: first.NextCursor})
	assertItems(last, mine)
	if last.NextCursor != "" {
		t.Fatalf("hidden rows created a continuation: %+v", last)
	}
	_, err = world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, otherEditor), project.ID, workitemmodel.RecordPageQuery{Limit: 1, Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	assertItems(list(otherEditor, workitemmodel.RecordPageQuery{Limit: 1}))
	for _, item := range []workitemmodel.Record{private, other, legacy} {
		_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, recycleFixtureRevision(t, world, editor, project.ID, item.ID))
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	for _, denied := range []struct {
		actor testworld.Actor
		code  string
	}{{viewer, "project_admin_required"}, {app, "application_operation_forbidden"}} {
		_, err = world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, denied.actor), project.ID, workitemmodel.RecordPageQuery{})
		requireDomainError(t, err, http.StatusForbidden, denied.code)
		_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, denied.actor), project.ID, groupItem.ID, recycleFixtureRevision(t, world, denied.actor, project.ID, groupItem.ID))
		requireDomainError(t, err, http.StatusForbidden, denied.code)
	}
	group, err = world.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, group.ID, identitymodel.UpdateTenantPermissionGroupInput{
		Name: group.Name, Active: true, Revision: group.Revision, MemberIDs: []string{viewer.MemberID},
	})
	must(t, err)
	assertItems(list(editor, workitemmodel.RecordPageQuery{}), mine)
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, groupItem.ID, recycleFixtureRevision(t, world, editor, project.ID, groupItem.ID))
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	group, err = world.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, group.ID, identitymodel.UpdateTenantPermissionGroupInput{
		Name: group.Name, Active: true, Revision: group.Revision, MemberIDs: []string{editor.MemberID, viewer.MemberID},
	})
	must(t, err)
	assertItems(list(editor, workitemmodel.RecordPageQuery{}), groupItem, mine)
	assertPermissionGroupRevocationOverlap(t, db, editor, project.ID, group.ID, http.StatusNotFound, "record_not_found", func(ctx context.Context) error {
		_, err := world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, groupItem.ID, recycleFixtureRevision(t, world, editor, project.ID, groupItem.ID))
		return err
	})
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, groupItem.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	assertItems(list(editor, workitemmodel.RecordPageQuery{}), mine)
	_, err = world.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, group.ID, identitymodel.UpdateTenantPermissionGroupInput{
		Name: group.Name, Active: true, Revision: group.Revision, MemberIDs: []string{editor.MemberID, viewer.MemberID},
	})
	must(t, err)
	assertItems(list(editor, workitemmodel.RecordPageQuery{}), groupItem, mine)
	if entry := recover(editor, groupItem); !entry.Revision.Valid() || entry.ArchivedAt != nil {
		t.Fatalf("group authorization did not recover the original active item: %+v", entry)
	}
	remove(admin, archived)
	if entry := recover(editor, archived); entry.ArchivedAt == nil || !entry.ArchivedAt.Equal(*archived.ArchivedAt) {
		t.Fatalf("recover authorization changed ordinary archive state: %+v", entry)
	}
	archivePage, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(archivePage.Items, func(item workitemmodel.Record) bool { return item.ID == archived.ID }) {
		t.Fatalf("recover authorization did not return the work item to the archive: %+v", archivePage.Items)
	}
	remove(admin, roleItem)
	assertItems(list(editor, workitemmodel.RecordPageQuery{}), roleItem, mine)
	if entry := recover(editor, roleItem); !entry.Revision.Valid() {
		t.Fatalf("current workflow role did not recover the original workflow instance: %+v", entry)
	}
	flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, editor), project.ID, roleItem.ID)
	must(t, err)
	if flow.WorkflowID != roleItem.WorkflowID {
		t.Fatalf("recovery repinned a preserved workflow instance: %+v", flow)
	}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, mine.ID, recycleFixtureRevision(t, world, editor, project.ID, mine.ID))
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.RecordPageQuery{})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	assertItems(list(editor, workitemmodel.RecordPageQuery{}), mine)
	recover(editor, mine)
	assertItems(list(editor, workitemmodel.RecordPageQuery{}))
	parent := create(editor, workitemmodel.CreateWorkItemInput{TypeID: creatorType, Title: "有受限依赖的工作项"})
	child := create(admin, workitemmodel.CreateWorkItemInput{TypeID: "private-child", OwnerID: parent.ID, Title: "编辑者不可见的子任务"})
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, child.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	err = world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), project.ID, parent.ID, lifecycleFixtureRevision(t, world, editor, project.ID, parent.ID))
	requireDomainError(t, err, http.StatusForbidden, "record_lifecycle_topology_authority_required")
}
