package server_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordRecoverSQLGoSelectorParityOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	otherEditor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}

	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "回收站恢复选择器一致性")
	must(t, err)
	for _, actor := range []testworld.Actor{editor, otherEditor, viewer} {
		_, err = world.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	group, err := world.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "恢复组", MemberIDs: []string{editor.MemberID, viewer.MemberID},
	})
	must(t, err)

	const grouped, creator, assignee, editors, empty, unconfigured = "recover-group", "recover-creator",
		"recover-assignee", "recover-editor", "recover-empty", "recover-unconfigured"
	definition := projectfixture.SampleDefinition()
	for _, id := range []string{grouped, creator, assignee, editors, empty, unconfigured} {
		definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: id, Key: id, Name: id})
	}
	release := publishAPITestTemplate(t, world, admin, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{
		Name: "列表与预览恢复权限", SpaceID: space.ID,
	}, release)
	must(t, err)
	for _, membership := range []struct {
		actor testworld.Actor
		role  string
	}{{editor, "editor"}, {otherEditor, "editor"}, {viewer, "viewer"}} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, membership.actor.MemberID, membership.role)
		must(t, err)
	}

	createDeleted := func(actor testworld.Actor, input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, input, "")
		must(t, err)
		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, world, admin, project.ID, item.ID)))
		return item
	}
	groupItem := createDeleted(admin, workitemmodel.CreateWorkItemInput{TypeID: grouped, Title: "组授权"})
	creatorItem := createDeleted(editor, workitemmodel.CreateWorkItemInput{TypeID: creator, Title: "创建人授权"})
	assigneeItem := createDeleted(admin, workitemmodel.CreateWorkItemInput{
		TypeID: assignee, Title: "执行人授权", AssigneeIDs: []string{editor.MemberID},
	})
	editorItem := createDeleted(admin, workitemmodel.CreateWorkItemInput{TypeID: editors, Title: "项目编辑者授权"})
	emptyItem := createDeleted(admin, workitemmodel.CreateWorkItemInput{TypeID: empty, Title: "显式空授权"})
	legacyItem := createDeleted(admin, workitemmodel.CreateWorkItemInput{TypeID: unconfigured, Title: "没有配置恢复规则"})
	roleItem := createDeleted(admin, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "同工作项角色授权", RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	})
	otherRoleItem := createDeleted(admin, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "其他工作项角色不能授权本条",
		RoleAssignments: map[string][]string{"qa": {otherEditor.MemberID}, "developer": {editor.MemberID}},
	})
	items := []workitemmodel.Record{groupItem, creatorItem, assigneeItem, editorItem, emptyItem, legacyItem, roleItem, otherRoleItem}

	assertProjectDenied := func(t *testing.T, actor testworld.Actor, revision int64) {
		t.Helper()
		_, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.RecordPageQuery{})
		requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
		_, err = world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, actor), project.ID, batchRecycleInput(t, world, actor, project.ID, "recover", revision, groupItem))
		requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	}
	before, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	unconfiguredPage, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(unconfiguredPage.Items) != 0 || unconfiguredPage.NextCursor != "" {
		t.Fatalf("unconfigured recover rules exposed entries to the editor: %+v", unconfiguredPage)
	}
	assertBatchRecycleBlock(t, world, editor, project.ID, batchRecycleInput(t, world, editor, project.ID, "recover", before.Revision, groupItem),
		groupItem.ID, "record_not_found")

	rules := map[string]*configmodel.WorkItemActionRule{
		grouped:  {GroupIDs: []string{group.ID}},
		creator:  {Creator: true},
		assignee: {Assignees: true},
		editors:  {ProjectEditors: true},
		empty:    {},
		"bug":    {RoleIDs: []string{"qa"}},
	}
	config, err := editAPITestProjectDefinition(t, world, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		for i := range definition.Types {
			kind := &definition.Types[i]
			if rule := rules[kind.ID]; rule != nil {
				// BatchUpdate is open, so the per-row action choice is solely Recover.
				kind.ActionPolicy = &configmodel.WorkItemActionPolicy{Recover: rule}
			}
		}
	})
	must(t, err)
	t.Run("viewer remains denied even in the recovery group", func(t *testing.T) {
		assertProjectDenied(t, viewer, config.Revision)
	})

	for _, test := range []struct {
		name     string
		actor    testworld.Actor
		expected []workitemmodel.Record
	}{
		{"editor with group creator assignee and record role", editor, []workitemmodel.Record{groupItem, creatorItem, assigneeItem, editorItem, roleItem}},
		{"other editor only has the role on the other row", otherEditor, []workitemmodel.Record{editorItem, otherRoleItem}},
		{"administrator includes explicit empty and unconfigured", admin, items},
	} {
		t.Run(test.name, func(t *testing.T) {
			expected := make(map[string]bool, len(test.expected))
			for _, item := range test.expected {
				expected[item.ID] = true
			}
			page, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, test.actor), project.ID, workitemmodel.RecordPageQuery{})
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

			preview, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, test.actor), project.ID,
				batchRecycleInput(t, world, test.actor, project.ID, "recover", config.Revision, items...))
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
