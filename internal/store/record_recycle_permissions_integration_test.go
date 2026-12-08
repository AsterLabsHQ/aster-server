package store_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordRecyclePermissionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	otherEditor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "fang"}
	app := store.Principal{TenantID: admin.TenantID, AppID: "app", InstallationID: "installation"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "项目回收站授权空间")
	must(t, err)
	for _, actor := range []store.Principal{editor, otherEditor, viewer} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	group, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, store.CreateTenantPermissionGroupInput{
		Name: "工作项回收组", MemberIDs: []string{editor.MemberID, viewer.MemberID},
	})
	must(t, err)
	const creatorType, groupType, hiddenType, legacyType = "creator-recycle", "group-recycle", "hidden-recycle", "old-recycle"
	draft := nodeFlowConfiguration()
	draft.Types = append(draft.Types,
		store.ProjectWorkItemType{ID: creatorType, Key: creatorType, Name: "创建人可操作"},
		store.ProjectWorkItemType{ID: groupType, Key: groupType, Name: "权限组可恢复"},
		store.ProjectWorkItemType{ID: hiddenType, Key: hiddenType, Name: "仅参与人员可见", Visibility: "participants"},
		store.ProjectWorkItemType{ID: legacyType, Key: legacyType, Name: "未知配置的既有类型"},
		store.ProjectWorkItemType{ID: "private-child", Key: "private-child", Name: "受限子任务", Visibility: "participants", IsTask: true},
	)
	initial := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "回收工作项权限", SpaceID: space.ID}, initial.Revision)
	must(t, err)
	for _, member := range []struct {
		actor store.Principal
		role  string
	}{{editor, "editor"}, {otherEditor, "editor"}, {viewer, "viewer"}} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.actor.MemberID, member.role)
		must(t, err)
	}
	create := func(actor store.Principal, input store.CreateRecordInput) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, actor, project.ID, input, "")
		must(t, err)
		return item
	}
	remove := func(actor store.Principal, item store.Record) {
		t.Helper()
		must(t, deleteWorkItemRecord(repo, ctx, actor, project.ID, item.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, item.ID)))
	}
	recover := func(actor store.Principal, item store.Record) workitemfixture.RecordRecycleBinEntry {
		t.Helper()
		entry, err := restoreWorkItemFromRecycleBin(repo, ctx, actor, project.ID, item.ID, recycleFixtureRevision(t, repo, actor, project.ID, item.ID))
		must(t, err)
		return entry
	}
	list := func(actor store.Principal, input store.RecordPageQuery) workitemfixture.RecordRecycleBinPage {
		t.Helper()
		page, err := readWorkItemRecycleBin(repo, ctx, actor, project.ID, input)
		must(t, err)
		return page
	}
	assertItems := func(page workitemfixture.RecordRecycleBinPage, records ...store.Record) {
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
	legacy := create(admin, store.CreateRecordInput{TypeID: legacyType, Title: "旧配置默认只让管理员处理"})
	mine := create(editor, store.CreateRecordInput{TypeID: creatorType, Title: "我创建的旧工作项"})
	archived := create(editor, store.CreateRecordInput{TypeID: creatorType, Title: "我创建且已归档的旧工作项"})
	archived, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	roleItem := create(admin, store.CreateRecordInput{
		TypeID: "delivery", Title: "由当前流程负责人管理旧实例",
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}},
	})
	remove(admin, legacy)
	assertItems(list(editor, store.RecordPageQuery{}))
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, editor, project.ID, mine.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, mine.ID)), http.StatusForbidden, "record_action_forbidden")
	_, err = restoreWorkItemFromRecycleBin(repo, ctx, editor, project.ID, legacy.ID, recycleFixtureRevision(t, repo, editor, project.ID, legacy.ID))
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	assertItems(list(admin, store.RecordPageQuery{}), legacy)

	draft, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	for i := range draft.Types {
		kind := &draft.Types[i]
		switch kind.ID {
		case creatorType:
			kind.ActionPolicy = &store.WorkItemActionPolicy{
				Delete: &store.WorkItemActionRule{Creator: true}, Recover: &store.WorkItemActionRule{Creator: true},
				Archive: &store.WorkItemActionRule{}, Restore: &store.WorkItemActionRule{},
			}
		case groupType:
			kind.ActionPolicy = &store.WorkItemActionPolicy{
				Delete: &store.WorkItemActionRule{Assignees: true}, Recover: &store.WorkItemActionRule{GroupIDs: []string{group.ID}},
			}
		case hiddenType:
			kind.ActionPolicy = &store.WorkItemActionPolicy{
				Delete: &store.WorkItemActionRule{ProjectEditors: true}, Recover: &store.WorkItemActionRule{ProjectEditors: true},
			}
		case "delivery":
			kind.ActionPolicy = &store.WorkItemActionPolicy{
				Delete: &store.WorkItemActionRule{RoleIDs: []string{"lead"}}, Recover: &store.WorkItemActionRule{RoleIDs: []string{"lead"}},
			}
		}
	}
	second := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, 1, second.Revision)
	must(t, err)
	assertItems(list(editor, store.RecordPageQuery{}))
	_, err = setWorkItemArchived(repo, ctx, editor, project.ID, mine.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, mine.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = setWorkItemArchived(repo, ctx, editor, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, archived.ID), false)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")

	other := create(admin, store.CreateRecordInput{TypeID: creatorType, Title: "其他创建人的可读工作项"})
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, editor, project.ID, other.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, other.ID)), http.StatusForbidden, "record_action_forbidden")
	groupItem := create(admin, store.CreateRecordInput{
		TypeID: groupType, Title: "由指派成员删除、由权限组恢复", AssigneeIDs: []string{editor.MemberID},
	})
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, otherEditor, project.ID, groupItem.ID, lifecycleFixtureRevision(t, repo, otherEditor, project.ID, groupItem.ID)), http.StatusForbidden, "record_action_forbidden")
	for _, expected := range []struct {
		actor   store.Principal
		allowed bool
		reason  string
	}{{editor, false, "record_lifecycle_topology_authority_required"}, {otherEditor, false, "record_action_forbidden"}} {
		preview, err := definitionServiceForTest(repo).PreviewProjectPermissions(ctx, definitionActorForTest(admin), project.ID, definitionfixture.ProjectPermissionPreviewInput{
			MemberID: expected.actor.MemberID, TypeID: groupType, RecordID: groupItem.ID,
		})
		must(t, err)
		if preview.Record == nil || !preview.Record.Read.Allowed || preview.Record.Delete.Allowed != expected.allowed || preview.Record.Delete.Reason != expected.reason {
			t.Fatalf("delete preview did not match enforcement for %s: %+v", expected.actor.MemberID, preview.Record)
		}
	}
	private := create(admin, store.CreateRecordInput{TypeID: hiddenType, Title: "宽动作授权不可替代行可见性"})
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, editor, project.ID, private.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, private.ID)), http.StatusNotFound, "record_not_found")
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, viewer, project.ID, groupItem.ID, lifecycleFixtureRevision(t, repo, viewer, project.ID, groupItem.ID)), http.StatusForbidden, "project_admin_required")
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, app, project.ID, groupItem.ID, lifecycleFixtureRevision(t, repo, app, project.ID, groupItem.ID)), http.StatusForbidden, "application_operation_forbidden")
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, editor, project.ID, mine.ID,
		lifecycleFixtureRevision(t, repo, editor, project.ID, mine.ID)), http.StatusForbidden, "record_lifecycle_topology_authority_required")
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, editor, project.ID, groupItem.ID,
		lifecycleFixtureRevision(t, repo, editor, project.ID, groupItem.ID)), http.StatusForbidden, "record_lifecycle_topology_authority_required")
	remove(admin, mine)
	remove(admin, other)
	remove(admin, groupItem)
	remove(admin, private)

	first := list(editor, store.RecordPageQuery{Limit: 1})
	assertItems(first, groupItem)
	if first.NextCursor == "" || first.Items[0].DeletedByMemberID != admin.MemberID {
		t.Fatalf("first authorized row lost cursor or its deletion author: %+v", first)
	}
	last := list(editor, store.RecordPageQuery{Limit: 1, Cursor: first.NextCursor})
	assertItems(last, mine)
	if last.NextCursor != "" {
		t.Fatalf("hidden rows created a continuation: %+v", last)
	}
	_, err = readWorkItemRecycleBin(repo, ctx, otherEditor, project.ID, store.RecordPageQuery{Limit: 1, Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	assertItems(list(otherEditor, store.RecordPageQuery{Limit: 1}))
	for _, item := range []store.Record{private, other, legacy} {
		_, err = restoreWorkItemFromRecycleBin(repo, ctx, editor, project.ID, item.ID, recycleFixtureRevision(t, repo, editor, project.ID, item.ID))
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	for _, denied := range []struct {
		actor store.Principal
		code  string
	}{{viewer, "project_admin_required"}, {app, "application_operation_forbidden"}} {
		_, err = readWorkItemRecycleBin(repo, ctx, denied.actor, project.ID, store.RecordPageQuery{})
		requireDomainError(t, err, http.StatusForbidden, denied.code)
		_, err = restoreWorkItemFromRecycleBin(repo, ctx, denied.actor, project.ID, groupItem.ID, recycleFixtureRevision(t, repo, denied.actor, project.ID, groupItem.ID))
		requireDomainError(t, err, http.StatusForbidden, denied.code)
	}
	group, err = definitionServiceForTest(repo).UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Active: true, Revision: group.Revision, MemberIDs: []string{viewer.MemberID},
	})
	must(t, err)
	assertItems(list(editor, store.RecordPageQuery{}), mine)
	_, err = restoreWorkItemFromRecycleBin(repo, ctx, editor, project.ID, groupItem.ID, recycleFixtureRevision(t, repo, editor, project.ID, groupItem.ID))
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	group, err = definitionServiceForTest(repo).UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Active: true, Revision: group.Revision, MemberIDs: []string{editor.MemberID, viewer.MemberID},
	})
	must(t, err)
	assertItems(list(editor, store.RecordPageQuery{}), groupItem, mine)
	assertPermissionGroupRevocationOverlap(t, db, editor, project.ID, group.ID, http.StatusNotFound, "record_not_found", func(ctx context.Context) error {
		_, err := restoreWorkItemFromRecycleBin(repo, ctx, editor, project.ID, groupItem.ID, recycleFixtureRevision(t, repo, editor, project.ID, groupItem.ID))
		return err
	})
	_, err = readWorkItemRecord(repo, ctx, admin, project.ID, groupItem.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	assertItems(list(editor, store.RecordPageQuery{}), mine)
	_, err = definitionServiceForTest(repo).UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Active: true, Revision: group.Revision, MemberIDs: []string{editor.MemberID, viewer.MemberID},
	})
	must(t, err)
	assertItems(list(editor, store.RecordPageQuery{}), groupItem, mine)
	if entry := recover(editor, groupItem); !entry.Revision.Valid() || entry.ArchivedAt != nil {
		t.Fatalf("group authorization did not recover the original active item: %+v", entry)
	}
	remove(admin, archived)
	if entry := recover(editor, archived); entry.ArchivedAt == nil || !entry.ArchivedAt.Equal(*archived.ArchivedAt) {
		t.Fatalf("recover authorization changed ordinary archive state: %+v", entry)
	}
	archivePage, err := readWorkItemArchivedRecords(repo, ctx, editor, project.ID, store.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(archivePage.Items, func(item store.Record) bool { return item.ID == archived.ID }) {
		t.Fatalf("recover authorization did not return the work item to the archive: %+v", archivePage.Items)
	}
	remove(admin, roleItem)
	assertItems(list(editor, store.RecordPageQuery{}), roleItem, mine)
	if entry := recover(editor, roleItem); !entry.Revision.Valid() {
		t.Fatalf("current workflow role did not recover the original workflow instance: %+v", entry)
	}
	flow, err := repo.RecordNodeFlow(ctx, editor, project.ID, roleItem.ID)
	must(t, err)
	if flow.WorkflowID != roleItem.WorkflowID {
		t.Fatalf("recovery repinned a preserved workflow instance: %+v", flow)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = restoreWorkItemFromRecycleBin(repo, ctx, editor, project.ID, mine.ID, recycleFixtureRevision(t, repo, editor, project.ID, mine.ID))
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = readWorkItemRecycleBin(repo, ctx, editor, project.ID, store.RecordPageQuery{})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	assertItems(list(editor, store.RecordPageQuery{}), mine)
	recover(editor, mine)
	assertItems(list(editor, store.RecordPageQuery{}))
	parent := create(editor, store.CreateRecordInput{TypeID: creatorType, Title: "有受限依赖的工作项"})
	child := create(admin, store.CreateRecordInput{TypeID: "private-child", OwnerID: parent.ID, Title: "编辑者不可见的子任务"})
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, child.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	err = deleteWorkItemRecord(repo, ctx, editor, project.ID, parent.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, parent.ID))
	requireDomainError(t, err, http.StatusForbidden, "record_lifecycle_topology_authority_required")
}
