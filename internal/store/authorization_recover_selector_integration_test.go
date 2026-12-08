package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordRecoverSQLGoSelectorParityOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newIdentityStoreForTest(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	otherEditor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "fang"}

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "回收站恢复选择器一致性")
	must(t, err)
	for _, actor := range []store.Principal{editor, otherEditor, viewer} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	group, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, store.CreateTenantPermissionGroupInput{
		Name: "恢复组", MemberIDs: []string{editor.MemberID, viewer.MemberID},
	})
	must(t, err)

	const grouped, creator, assignee, editors, empty, unconfigured = "recover-group", "recover-creator",
		"recover-assignee", "recover-editor", "recover-empty", "recover-unconfigured"
	definition := sampleProjectDefinition()
	for _, id := range []string{grouped, creator, assignee, editors, empty, unconfigured} {
		definition.Types = append(definition.Types, store.ProjectWorkItemType{ID: id, Key: id, Name: id})
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "列表与预览恢复权限", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	for _, membership := range []struct {
		actor store.Principal
		role  string
	}{{editor, "editor"}, {otherEditor, "editor"}, {viewer, "viewer"}} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, membership.actor.MemberID, membership.role)
		must(t, err)
	}

	createDeleted := func(actor store.Principal, input store.CreateRecordInput) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, actor, project.ID, input, "")
		must(t, err)
		must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID)))
		return item
	}
	groupItem := createDeleted(admin, store.CreateRecordInput{TypeID: grouped, Title: "组授权"})
	creatorItem := createDeleted(editor, store.CreateRecordInput{TypeID: creator, Title: "创建人授权"})
	assigneeItem := createDeleted(admin, store.CreateRecordInput{
		TypeID: assignee, Title: "执行人授权", AssigneeIDs: []string{editor.MemberID},
	})
	editorItem := createDeleted(admin, store.CreateRecordInput{TypeID: editors, Title: "项目编辑者授权"})
	emptyItem := createDeleted(admin, store.CreateRecordInput{TypeID: empty, Title: "显式空授权"})
	legacyItem := createDeleted(admin, store.CreateRecordInput{TypeID: unconfigured, Title: "没有配置恢复规则"})
	roleItem := createDeleted(admin, store.CreateRecordInput{
		TypeID: "bug", Title: "同工作项角色授权", RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	})
	otherRoleItem := createDeleted(admin, store.CreateRecordInput{
		TypeID: "bug", Title: "其他工作项角色不能授权本条",
		RoleAssignments: map[string][]string{"qa": {otherEditor.MemberID}, "developer": {editor.MemberID}},
	})
	items := []store.Record{groupItem, creatorItem, assigneeItem, editorItem, emptyItem, legacyItem, roleItem, otherRoleItem}

	assertProjectDenied := func(t *testing.T, actor store.Principal, revision int64) {
		t.Helper()
		_, err := readWorkItemRecycleBin(repo, ctx, actor, project.ID, store.RecordPageQuery{})
		requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
		_, err = previewWorkItemBatchLifecycle(repo, ctx, actor, project.ID, batchRecycleInput(t, repo, actor, project.ID, "recover", revision, groupItem))
		requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	}
	before, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	unconfiguredPage, err := readWorkItemRecycleBin(repo, ctx, editor, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(unconfiguredPage.Items) != 0 || unconfiguredPage.NextCursor != "" {
		t.Fatalf("unconfigured recover rules exposed entries to the editor: %+v", unconfiguredPage)
	}
	assertBatchRecycleBlock(t, repo, editor, project.ID, batchRecycleInput(t, repo, editor, project.ID, "recover", before.Revision, groupItem),
		groupItem.ID, "record_not_found")

	rules := map[string]*store.WorkItemActionRule{
		grouped:  {GroupIDs: []string{group.ID}},
		creator:  {Creator: true},
		assignee: {Assignees: true},
		editors:  {ProjectEditors: true},
		empty:    {},
		"bug":    {RoleIDs: []string{"qa"}},
	}
	config, err := editProjectDefinition(ctx, repo, admin, project.ID, func(definition *store.ProjectDefinition) {
		for i := range definition.Types {
			kind := &definition.Types[i]
			if rule := rules[kind.ID]; rule != nil {
				// BatchUpdate is open, so the per-row action choice is solely Recover.
				kind.ActionPolicy = &store.WorkItemActionPolicy{Recover: rule}
			}
		}
	})
	must(t, err)
	t.Run("viewer remains denied even in the recovery group", func(t *testing.T) {
		assertProjectDenied(t, viewer, config.Revision)
	})

	for _, test := range []struct {
		name     string
		actor    store.Principal
		expected []store.Record
	}{
		{"editor with group creator assignee and record role", editor, []store.Record{groupItem, creatorItem, assigneeItem, editorItem, roleItem}},
		{"other editor only has the role on the other row", otherEditor, []store.Record{editorItem, otherRoleItem}},
		{"administrator includes explicit empty and unconfigured", admin, items},
	} {
		t.Run(test.name, func(t *testing.T) {
			expected := make(map[string]bool, len(test.expected))
			for _, item := range test.expected {
				expected[item.ID] = true
			}
			page, err := readWorkItemRecycleBin(repo, ctx, test.actor, project.ID, store.RecordPageQuery{})
			must(t, err)
			if len(page.Items) != len(expected) || page.NextCursor != "" {
				t.Fatalf("unexpected recovery candidates: %+v, want %v", page, expected)
			}
			listed := make(map[string]bool, len(page.Items))
			for _, entry := range page.Items {
				if listed[entry.ID] || !expected[entry.ID] || !entry.Revision.Valid() {
					t.Fatalf("SQL list did not authorize this exact record revision: %+v", entry)
				}
				listed[entry.ID] = true
			}

			preview, err := previewWorkItemBatchLifecycle(repo, ctx, test.actor, project.ID,
				batchRecycleInput(t, repo, test.actor, project.ID, "recover", config.Revision, items...))
			must(t, err)
			wantAll := len(expected) == len(items)
			if len(preview.Items) != len(items) || preview.CanApply != wantAll || (preview.PreviewHash != "") != wantAll {
				t.Fatalf("unexpected batch summary: %+v", preview)
			}
			for _, item := range preview.Items {
				want := expected[item.ID]
				code := ""
				if !want {
					code = "record_not_found"
				}
				if item.Allowed != want || item.WillChange != want || item.Code != code || listed[item.ID] != want {
					t.Fatalf("Go recovery decision disagreed with intended SQL candidates: item=%+v listed=%t want=%t", item, listed[item.ID], want)
				}
			}
		})
	}
}
