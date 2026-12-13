package definition_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectHierarchyTreeSelectiveTemplateImportOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "层级树选择导入")
	must(t, err)
	createDraft := func(name string, definition configmodel.ProjectDefinition) configmodel.ProjectTemplateDraft {
		t.Helper()
		template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{SpaceID: space.ID, Name: name, DraftOnly: true})
		must(t, err)
		draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: 1, Name: name, Definition: &definition,
		})
		must(t, err)
		return draft
	}
	sourceDefinition := hierarchyTreeDefinition()
	source := createDraft("含层级树的模板", sourceDefinition)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), source.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: source.DraftRevision})
	must(t, err)
	target := createDraft("已有同名类型的草稿", configmodel.ProjectDefinition{Types: []configmodel.ProjectWorkItemType{
		{ID: "task", Key: "task", Name: "本地普通事项"},
	}})
	selectedTree := configmodel.ProjectTemplateImportReference{Kind: "hierarchyTree", ID: "delivery"}
	rootType := configmodel.ProjectTemplateImportReference{Kind: "type", ID: "issue"}
	childRelation := configmodel.ProjectTemplateImportReference{Kind: "relation", ID: "sub-issue"}
	taskType := configmodel.ProjectTemplateImportReference{Kind: "type", ID: "task"}
	input := configmodel.ProjectTemplateImportInput{
		SourceTemplateID: source.ID, SourceTemplateRevision: release.Revision, ExpectedDraftRevision: target.DraftRevision,
		Selections: []configmodel.ProjectTemplateImportReference{selectedTree},
	}
	preview, err := repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(admin), target.ID, input)
	must(t, err)
	if preview.CanImport || preview.PreviewHash != "" || !slices.ContainsFunc(preview.Items, func(item configmodel.ProjectTemplateImportItem) bool {
		return item.ProjectTemplateImportReference == taskType && item.Action == "conflict" && item.ConflictReason == "id_in_use" && !item.Selected
	}) {
		t.Fatalf("tree preview omitted the unselected conflicting task dependency: %+v", preview)
	}
	unchanged, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(admin), target.ID)
	must(t, err)
	if !reflect.DeepEqual(unchanged, target) {
		t.Fatal("the blocked import preview changed the target draft")
	}
	input.Renames = []configmodel.ProjectTemplateImportRename{
		{ProjectTemplateImportReference: rootType, TargetKey: "portfolio", TargetName: "组合"},
		{ProjectTemplateImportReference: childRelation, TargetName: "子组合"},
		{ProjectTemplateImportReference: taskType, TargetKey: "portfolio-task", TargetName: "组合执行任务"},
	}
	preview, err = repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(admin), target.ID, input)
	must(t, err)
	if !preview.CanImport || preview.PreviewHash == "" || len(preview.Items) != 4 {
		t.Fatalf("selecting one tree did not produce exactly its dependency closure: %+v", preview)
	}
	items := make(map[configmodel.ProjectTemplateImportReference]configmodel.ProjectTemplateImportItem)
	for _, item := range preview.Items {
		items[item.ProjectTemplateImportReference] = item
		if item.Action != "add" || item.Selected != (item.ProjectTemplateImportReference == selectedTree) {
			t.Fatalf("unexpected selection or action: %+v", item)
		}
	}
	if dependencies := items[selectedTree].Dependencies; len(dependencies) != 3 || !slices.Contains(dependencies, rootType) ||
		!slices.Contains(dependencies, childRelation) || !slices.Contains(dependencies, taskType) {
		t.Fatalf("tree dependencies were lost or the repeated reference was duplicated: %+v", dependencies)
	}
	for _, reference := range []configmodel.ProjectTemplateImportReference{rootType, childRelation, taskType} {
		if mapped := items[reference].TargetID; mapped == "" || mapped == reference.ID {
			t.Fatalf("dependency %+v did not receive a new ID", reference)
		}
	}
	imported, err := repo.Definition.ImportProjectTemplate(ctx, definitionActorForTest(admin), target.ID, input, preview.PreviewHash)
	must(t, err)
	if imported.Definition == nil {
		t.Fatal("the import response omitted its definition")
	}
	rootID, relationID, taskID := items[rootType].TargetID, items[childRelation].TargetID, items[taskType].TargetID
	want := sourceDefinition.HierarchyTrees[0]
	want.RootTypeID = rootID
	want.Levels = []configmodel.ProjectHierarchyTreeLevel{
		{Kind: "hierarchy", TypeID: rootID, RelationID: relationID},
		{Kind: "hierarchy", TypeID: rootID, RelationID: relationID},
		{Kind: "task", TypeID: taskID},
	}
	if !reflect.DeepEqual(imported.Definition.HierarchyTrees, []configmodel.ProjectHierarchyTree{want}) ||
		len(imported.Definition.Relations) != 1 || imported.Definition.Relations[0].ID != relationID ||
		imported.Definition.Relations[0].SourceTypeID != rootID || imported.Definition.Relations[0].TargetTypeID != rootID ||
		!imported.Definition.Relations[0].Hierarchy {
		t.Fatalf("import did not preserve tree order and rewrite dependencies: %+v", imported.Definition)
	}
	if !slices.ContainsFunc(imported.Definition.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == taskID && kind.IsTask }) ||
		!slices.ContainsFunc(imported.Definition.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == taskType.ID && !kind.IsTask }) {
		t.Fatalf("remapped task type replaced the conflicting local type: %+v", imported.Definition.Types)
	}
	published, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), target.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: imported.DraftRevision})
	must(t, err)
	if published.Definition == nil || !reflect.DeepEqual(published.Definition.HierarchyTrees, []configmodel.ProjectHierarchyTree{want}) {
		t.Fatalf("template publication changed the imported hierarchy tree: %+v", published.Definition)
	}
}

func TestProjectHierarchyTreesRequireAllRuntimeDependenciesVisibleOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "受保护的层级树类型", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "层级树定义可见性")
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "不同受众的层级树", SpaceID: space.ID})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	definition := hierarchyTreeDefinition()
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: "private-root", Key: "private-root", Name: "受限根项", ReadGroupIDs: []string{group.ID}},
		configmodel.ProjectWorkItemType{ID: "private-child", Key: "private-child", Name: "受限子项", ReadGroupIDs: []string{group.ID}},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, ReadGroupIDs: []string{group.ID}},
	)
	definition.Relations = append(definition.Relations, configmodel.Relation{ID: "private-link", Name: "受限子项", ReverseName: "所属公开工作项",
		SourceTypeID: "issue", TargetTypeID: "private-child", Hierarchy: true})
	publicTrees := slices.Clone(definition.HierarchyTrees)
	definition.HierarchyTrees = append(definition.HierarchyTrees,
		configmodel.ProjectHierarchyTree{ID: "hidden-root-tree", Name: "受限根层树", RootTypeID: "private-root", Levels: []configmodel.ProjectHierarchyTreeLevel{}},
		configmodel.ProjectHierarchyTree{ID: "hidden-link-tree", Name: "受限关系层树", RootTypeID: "issue", Levels: []configmodel.ProjectHierarchyTreeLevel{
			{Kind: "hierarchy", TypeID: "issue", RelationID: "sub-issue"},
			{Kind: "hierarchy", TypeID: "private-child", RelationID: "private-link"},
		}},
		configmodel.ProjectHierarchyTree{ID: "hidden-task-tree", Name: "受限任务层树", RootTypeID: "issue", Levels: []configmodel.ProjectHierarchyTreeLevel{
			{Kind: "task", TypeID: "private-task"},
		}},
	)
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	read := func(actor testworld.Actor) *configmodel.ProjectDefinition {
		t.Helper()
		workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(actor), project.ID)
		must(t, err)
		if workspace.Definition == nil {
			t.Fatal("workspace omitted its definition")
		}
		return workspace.Definition
	}
	if actual := read(admin).HierarchyTrees; !reflect.DeepEqual(actual, definition.HierarchyTrees) {
		t.Fatalf("administrator lost tree definitions: %+v", actual)
	}
	visible := read(reader)
	if !reflect.DeepEqual(visible.HierarchyTrees, publicTrees) || slices.ContainsFunc(visible.Relations, func(relation configmodel.Relation) bool {
		return relation.ID == "private-link"
	}) {
		t.Fatalf("runtime projection exposed or shortened a tree with hidden dependencies: %+v", visible)
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{admin.MemberID, reader.MemberID},
	})
	must(t, err)
	if actual := read(reader).HierarchyTrees; !reflect.DeepEqual(actual, definition.HierarchyTrees) {
		t.Fatalf("gaining access to all dependencies did not restore the full trees: %+v", actual)
	}
}
