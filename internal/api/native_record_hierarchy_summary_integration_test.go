package api_test

import (
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/platform/schema"
	queryworkitem "ones.local/backend/internal/query/workitem"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/testworld/workitemqueryfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestRecordHierarchyReadVisibilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "层级查询"})
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Types[1].Visibility = "participants"
	one := 1
	definition.Relations = append(definition.Relations,
		configmodel.Relation{ID: "bug_children", Name: "下级缺陷", ReverseName: "上级缺陷",
			SourceTypeID: "bug", TargetTypeID: "bug", TargetMax: &one, Hierarchy: true},
		configmodel.Relation{ID: "private_children", Name: "内部子项", ReverseName: "公开父项",
			SourceTypeID: "bug", TargetTypeID: "requirement", TargetMax: &one, Hierarchy: true},
		configmodel.Relation{ID: "private_parent", Name: "公开子项", ReverseName: "内部父项",
			SourceTypeID: "requirement", TargetTypeID: "bug", TargetMax: &one, Hierarchy: true},
		configmodel.Relation{ID: "related_bug", Name: "关联缺陷", ReverseName: "被关联缺陷",
			SourceTypeID: "bug", TargetTypeID: "bug"},
	)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	credential := installViewFixtureApp(t, repo, admin, project, "层级读取应用", "viewer", []string{openplatform.ApplicationScopeWorkItemsRead})
	app := issueViewFixtureApp(t, repo, credential, nil)

	create := func(typeID, title string) workitemkit.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemkit.CreateWorkItemInput{TypeID: typeID, Title: title}, "")
		must(t, err)
		return item
	}
	root := create("bug", "公开父项")
	child := create("bug", "公开子项")
	hidden := create("requirement", "内部子项")
	descendant := create("bug", "内部父项下的公开子项")
	archived := create("bug", "已归档子项")
	deleted := create("bug", "已删除子项")
	related := create("bug", "普通关联项")
	storeReplacementTestLink(t, repo, admin, project.ID, "bug_children", root.ID, child.ID)
	storeReplacementTestLink(t, repo, admin, project.ID, "private_children", root.ID, hidden.ID)
	storeReplacementTestLink(t, repo, admin, project.ID, "private_parent", hidden.ID, descendant.ID)
	storeReplacementTestLink(t, repo, admin, project.ID, "bug_children", root.ID, archived.ID)
	storeReplacementTestLink(t, repo, admin, project.ID, "bug_children", root.ID, deleted.ID)
	storeReplacementTestLink(t, repo, admin, project.ID, "related_bug", root.ID, related.ID)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, deleted.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, deleted.ID)))

	assertSummary := func(id string, parent *queryworkitem.RecordHierarchyParent, count *int64, wantParent *queryworkitem.RecordHierarchyParent, wantCount int64) {
		t.Helper()
		if count == nil || *count != wantCount {
			t.Fatalf("work item %s has child count %v, want %d", id, count, wantCount)
		}
		if (parent == nil) != (wantParent == nil) || (parent != nil && *parent != *wantParent) {
			t.Fatalf("work item %s has parent %+v, want %+v", id, parent, wantParent)
		}
	}
	publicParent := &queryworkitem.RecordHierarchyParent{ID: root.ID, Title: root.Title, RelationID: "bug_children"}
	privateParent := &queryworkitem.RecordHierarchyParent{ID: hidden.ID, Title: hidden.Title, RelationID: "private_parent"}
	for _, member := range []struct {
		name           string
		actor          testworld.Actor
		rootChildCount int64
		wantPrivate    *queryworkitem.RecordHierarchyParent
	}{
		{"project admin", admin, 2, privateParent},
		{"project viewer", viewer, 1, nil},
		{"application", app, 1, nil},
	} {
		t.Run(member.name, func(t *testing.T) {
			want := map[string]struct {
				parent *queryworkitem.RecordHierarchyParent
				count  int64
			}{
				root.ID:       {nil, member.rootChildCount},
				child.ID:      {publicParent, 0},
				descendant.ID: {member.wantPrivate, 0},
				related.ID:    {nil, 0},
			}
			for id, expected := range want {
				item, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, member.actor), project.ID, id)
				must(t, err)
				assertSummary(id, (*queryworkitem.RecordHierarchyParent)(item.Parent), item.ChildCount, expected.parent, expected.count)
			}
			page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, member.actor), project.ID, queryworkitem.RecordQueryInput{TypeIDs: []string{"bug"}})
			must(t, err)
			if len(page.Items) != len(want) {
				t.Fatalf("expected %d active bug records, got %+v", len(want), page.Items)
			}
			for _, item := range page.Items {
				expected, exists := want[item.ID]
				if !exists {
					t.Fatalf("unexpected list item: %+v", item)
				}
				assertSummary(item.ID, item.Parent, item.ChildCount, expected.parent, expected.count)
			}
			if !member.actor.IsApplication() {
				workspace, err := repo.WorkItems.Workspace(ctx, workItemActorForAPITest(t, member.actor), project.ID)
				must(t, err)
				for _, item := range workspace.Records {
					if expected, exists := want[item.ID]; exists {
						assertSummary(item.ID, (*queryworkitem.RecordHierarchyParent)(item.Parent), item.ChildCount, expected.parent, expected.count)
					}
				}
			}
		})
	}
	other, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "另一层级查询项目"})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), other.ID, definition)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), other.ID, viewer.MemberID, "admin")
	must(t, err)
	otherRoot, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, other.ID, workitemkit.CreateWorkItemInput{TypeID: "bug", Title: "另一公开父项"}, "")
	must(t, err)
	otherHidden, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, other.ID, workitemkit.CreateWorkItemInput{TypeID: "requirement", Title: "另一内部子项"}, "")
	must(t, err)
	storeReplacementTestLink(t, repo, admin, other.ID, "private_children", otherRoot.ID, otherHidden.ID)
	filter := workitemqueryfixture.RecordQueryInput{TypeIDs: []string{"bug"}, Search: "公开父项"}
	across, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, viewer), workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: other.ID, Query: filter},
		{ProjectID: project.ID, Query: filter},
	}})
	must(t, err)
	if len(across.Items) != 2 {
		t.Fatalf("expected both projects' root records: %+v", across.Items)
	}
	for _, item := range across.Items {
		if item.ID != root.ID && item.ID != otherRoot.ID {
			t.Fatalf("unexpected cross-project item: %+v", item)
		}
		assertSummary(item.ID, item.Parent, item.ChildCount, nil, 1)
	}
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, root.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, root.ID), true)
	must(t, err)
	item, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, child.ID)
	must(t, err)
	assertSummary(item.ID, (*queryworkitem.RecordHierarchyParent)(item.Parent), item.ChildCount, nil, 0)
}
