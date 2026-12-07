package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func hierarchyTreeDefinition() store.ProjectDefinition {
	return store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{
			{ID: "issue", Key: "issue", Name: "工作项"},
			{ID: "task", Key: "task", Name: "任务", IsTask: true},
		},
		Relations: []store.Relation{{ID: "sub-issue", Name: "子项", ReverseName: "父项",
			SourceTypeID: "issue", TargetTypeID: "issue", Hierarchy: true}},
		HierarchyTrees: []store.ProjectHierarchyTree{
			{ID: "delivery", Name: "交付层级", RootTypeID: "issue", Levels: []store.ProjectHierarchyTreeLevel{
				{Kind: "hierarchy", TypeID: "issue", RelationID: "sub-issue"},
				{Kind: "hierarchy", TypeID: "issue", RelationID: "sub-issue"},
				{Kind: "task", TypeID: "task"},
			}},
			{ID: "single", Name: "根层工作项", RootTypeID: "issue", Levels: []store.ProjectHierarchyTreeLevel{}},
		},
	}
}

func TestProjectHierarchyTreesLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "层级树定义")
	must(t, err)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "空白项目", SpaceID: space.ID})
	must(t, err)
	initial, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	if len(initial.Configuration.HierarchyTrees) != 0 {
		t.Fatalf("blank project has hierarchy trees: %+v", initial.Configuration.HierarchyTrees)
	}
	save := func(t *testing.T, definition store.ProjectDefinition) store.ProjectDefinitionDraft {
		t.Helper()
		current, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
		must(t, err)
		draft, err := definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.SaveProjectDefinitionDraftInput{
			Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: definition,
		})
		must(t, err)
		return draft
	}
	preview := func(t *testing.T, draft store.ProjectDefinitionDraft) store.ProjectDefinitionPublishPreview {
		t.Helper()
		result, err := definitionServiceForTest(repo).PreviewProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.PreviewProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		})
		must(t, err)
		return result
	}
	definition := hierarchyTreeDefinition()
	draft := save(t, definition)
	if !reflect.DeepEqual(draft.Configuration.HierarchyTrees, definition.HierarchyTrees) {
		t.Fatalf("draft changed layer order or identifiers: %+v", draft.Configuration.HierarchyTrees)
	}
	confirmation := preview(t, draft)
	if !confirmation.CanPublish || confirmation.PreviewHash == "" || !slices.ContainsFunc(confirmation.Changes, func(change store.ProjectDefinitionPublishChange) bool {
		return change.Kind == "hierarchy_tree"
	}) {
		t.Fatalf("preview omitted hierarchy tree definition changes: %+v", confirmation)
	}
	published, err := definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, PreviewHash: confirmation.PreviewHash,
	})
	must(t, err)
	checkRelease := func(projectID string, revision int64) {
		t.Helper()
		release, err := definitionServiceForTest(repo).ProjectDefinitionRelease(ctx, definitionActorForTest(admin), projectID, revision)
		must(t, err)
		if !reflect.DeepEqual(release.Configuration.HierarchyTrees, definition.HierarchyTrees) {
			t.Fatalf("release did not retain the hierarchy tree definition: %+v", release.Configuration.HierarchyTrees)
		}
	}
	checkRelease(project.ID, published.Revision)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{ProjectID: project.ID, Name: "层级树模板"})
	must(t, err)
	derived, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "模板派生的项目", SpaceID: space.ID, TemplateID: template.ID})
	must(t, err)
	checkRelease(derived.ID, 1)

	for _, test := range []struct {
		name string
		edit func(*store.ProjectDefinition)
	}{
		{"removed relation", func(config *store.ProjectDefinition) { config.Relations = nil }},
		{"ordinary relation", func(config *store.ProjectDefinition) { config.Relations[0].Hierarchy = false }},
		{"disabled task type", func(config *store.ProjectDefinition) { config.Types[1].Disabled = true }},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := cloneDefinition(definition)
			test.edit(&invalid)
			pending := save(t, invalid)
			blocked := preview(t, pending)
			if blocked.CanPublish || blocked.PreviewHash != "" || !slices.ContainsFunc(blocked.Issues, func(issue store.ProjectDefinitionPublishIssue) bool {
				return issue.Location != nil && issue.Location.Section == "hierarchyTrees" && issue.Location.ID == "delivery"
			}) {
				t.Fatalf("preview omitted the affected hierarchy tree: %+v", blocked)
			}
			_, err := definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.PublishProjectDefinitionDraftInput{
				Revision: pending.Revision, BaseProjectRevision: pending.BaseProjectRevision,
			})
			if err == nil {
				t.Fatal("published a definition with an invalid hierarchy tree reference")
			}
			current, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
			must(t, err)
			if current.Revision != published.Revision {
				t.Fatalf("rejected publication changed the live definition to %d", current.Revision)
			}
		})
	}

	pending, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	tooDeep := cloneDefinition(definition)
	tooDeep.HierarchyTrees[0].Levels = make([]store.ProjectHierarchyTreeLevel, 10)
	for i := range tooDeep.HierarchyTrees[0].Levels {
		tooDeep.HierarchyTrees[0].Levels[i] = definition.HierarchyTrees[0].Levels[0]
	}
	_, err = definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.SaveProjectDefinitionDraftInput{
		Revision: pending.Revision, BaseProjectRevision: pending.BaseProjectRevision, Configuration: tooDeep,
	})
	requireStatus(t, err, http.StatusBadRequest)
}

func TestProjectHierarchyTreesTemplateUpgradeOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "层级树模板升级")
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{Name: "交付树标准", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	publish := func(revision int64, definition store.ProjectDefinition) store.ProjectTemplateRelease {
		t.Helper()
		draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: revision, Name: template.Name, Definition: &definition,
		})
		must(t, err)
		release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		return release
	}
	definition := hierarchyTreeDefinition()
	first := publish(1, definition)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
		})
		must(t, err)
		return project
	}
	clean, changed := createProject("直接接收模板更新"), createProject("自定义层级树")
	_, err = editProjectDefinition(ctx, repo, admin, changed.ID, func(draft *store.ProjectDefinition) {
		draft.HierarchyTrees[0].Name = "项目自己的树名"
	})
	must(t, err)
	definition.HierarchyTrees[0].Name = "模板的新树名"
	definition.HierarchyTrees[0].Levels = definition.HierarchyTrees[0].Levels[1:]
	second := publish(first.DraftRevision, definition)
	input := store.ProjectTemplateUpgradeInput{TemplateRevision: second.Revision, Projects: []store.ProjectTemplateUpgradeSelection{
		{ProjectID: clean.ID}, {ProjectID: changed.ID},
	}}
	preview, err := definitionServiceForTest(repo).PreviewTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, input)
	must(t, err)
	if len(preview.Projects) != 2 || preview.Projects[0].Status != "ready" || preview.Projects[1].Status != "conflicts" ||
		!slices.ContainsFunc(preview.Projects[1].Changes, func(change store.ProjectTemplateUpgradeChange) bool {
			return change.ID == "definition.hierarchyTrees/delivery" && change.Action == "conflict"
		}) {
		t.Fatalf("upgrade preview did not report the conflict by tree ID: %+v", preview)
	}
	result, err := definitionServiceForTest(repo).ApplyTemplateUpgrade(ctx, definitionActorForTest(admin), template.ID, store.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	must(t, err)
	if len(result.Projects) != 2 || result.Projects[0].Status != "published" || result.Projects[1].Status != "drafted" {
		t.Fatalf("failed to publish only the conflict-free tree upgrade: %+v", result)
	}
	current, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), clean.ID)
	must(t, err)
	if !reflect.DeepEqual(current.Configuration.HierarchyTrees, definition.HierarchyTrees) {
		t.Fatalf("clean upgrade changed the incoming layers: %+v", current.Configuration.HierarchyTrees)
	}
	local, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), changed.ID)
	must(t, err)
	if len(local.Configuration.HierarchyTrees) != 2 || local.Configuration.HierarchyTrees[0].Name != "项目自己的树名" {
		t.Fatalf("drafted conflict lost the project-owned tree: %+v", local.Configuration.HierarchyTrees)
	}
}
