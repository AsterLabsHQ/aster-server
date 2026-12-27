package server_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectHierarchyTreesLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "层级树定义")
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "空白项目", SpaceID: space.ID})
	must(t, err)
	initial, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	if len(initial.Configuration.HierarchyTrees) != 0 {
		t.Fatalf("blank project has hierarchy trees: %+v", initial.Configuration.HierarchyTrees)
	}
	save := func(t *testing.T, definition configmodel.ProjectDefinition) configmodel.ProjectDefinitionDraft {
		t.Helper()
		current, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
		must(t, err)
		draft, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID, configmodel.SaveProjectDefinitionDraftInput{
			Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: definition,
		})
		must(t, err)
		return draft
	}
	preview := func(t *testing.T, draft configmodel.ProjectDefinitionDraft) configmodel.ProjectDefinitionPublishPreview {
		t.Helper()
		result, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		})
		must(t, err)
		return result
	}
	definition := viewFixtureHierarchyDefinition()
	draft := save(t, definition)
	if !reflect.DeepEqual(draft.Configuration.HierarchyTrees, definition.HierarchyTrees) {
		t.Fatalf("draft changed layer order or identifiers: %+v", draft.Configuration.HierarchyTrees)
	}
	confirmation := preview(t, draft)
	if !confirmation.CanPublish || confirmation.PreviewHash == "" || !slices.ContainsFunc(confirmation.Changes, func(change configmodel.ProjectDefinitionPublishChange) bool {
		return change.Kind == "hierarchy_tree"
	}) {
		t.Fatalf("preview omitted hierarchy tree definition changes: %+v", confirmation)
	}
	published, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, PreviewHash: confirmation.PreviewHash,
	})
	must(t, err)
	checkRelease := func(projectID string, revision int64) {
		t.Helper()
		release, err := repo.Definition.ProjectDefinitionRelease(ctx, definitionActorForAPITest(t, admin), projectID, revision)
		must(t, err)
		if !reflect.DeepEqual(release.Configuration.HierarchyTrees, definition.HierarchyTrees) {
			t.Fatalf("release did not retain the hierarchy tree definition: %+v", release.Configuration.HierarchyTrees)
		}
	}
	checkRelease(project.ID, published.Revision)
	template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "层级树模板"})
	must(t, err)
	derived, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "模板派生的项目", SpaceID: space.ID, TemplateID: template.ID})
	must(t, err)
	checkRelease(derived.ID, 1)

	for _, test := range []struct {
		name string
		edit func(*configmodel.ProjectDefinition)
	}{
		{"removed relation", func(config *configmodel.ProjectDefinition) { config.Relations = nil }},
		{"ordinary relation", func(config *configmodel.ProjectDefinition) { config.Relations[0].Hierarchy = false }},
		{"disabled task type", func(config *configmodel.ProjectDefinition) { config.Types[1].Disabled = true }},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := viewFixtureHierarchyDefinition()
			test.edit(&invalid)
			pending := save(t, invalid)
			blocked := preview(t, pending)
			if blocked.CanPublish || blocked.PreviewHash != "" || !slices.ContainsFunc(blocked.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool {
				return issue.Location != nil && issue.Location.Section == "hierarchyTrees" && issue.Location.ID == "delivery"
			}) {
				t.Fatalf("preview omitted the affected hierarchy tree: %+v", blocked)
			}
			_, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID, configmodel.PublishProjectDefinitionDraftInput{
				Revision: pending.Revision, BaseProjectRevision: pending.BaseProjectRevision,
			})
			if err == nil {
				t.Fatal("published a definition with an invalid hierarchy tree reference")
			}
			current, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
			must(t, err)
			if current.Revision != published.Revision {
				t.Fatalf("rejected publication changed the live definition to %d", current.Revision)
			}
		})
	}

	pending, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	tooDeep := viewFixtureHierarchyDefinition()
	tooDeep.HierarchyTrees[0].Levels = make([]configmodel.ProjectHierarchyTreeLevel, 10)
	for i := range tooDeep.HierarchyTrees[0].Levels {
		tooDeep.HierarchyTrees[0].Levels[i] = definition.HierarchyTrees[0].Levels[0]
	}
	_, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: pending.Revision, BaseProjectRevision: pending.BaseProjectRevision, Configuration: tooDeep,
	})
	requireViewStatus(t, err, http.StatusBadRequest)
}

func TestProjectHierarchyTreesTemplateUpgradeOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "层级树模板升级")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{Name: "交付树标准", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	publish := func(revision int64, definition configmodel.ProjectDefinition) configmodel.ProjectTemplateRelease {
		t.Helper()
		draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: revision, Name: template.Name, Definition: &definition,
		})
		must(t, err)
		release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		return release
	}
	definition := viewFixtureHierarchyDefinition()
	first := publish(1, definition)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
		})
		must(t, err)
		return project
	}
	clean, changed := createProject("直接接收模板更新"), createProject("自定义层级树")
	_, err = editViewFixtureDefinition(t, ctx, repo, admin, changed.ID, func(draft *configmodel.ProjectDefinition) {
		draft.HierarchyTrees[0].Name = "项目自己的树名"
	})
	must(t, err)
	definition.HierarchyTrees[0].Name = "模板的新树名"
	definition.HierarchyTrees[0].Levels = definition.HierarchyTrees[0].Levels[1:]
	second := publish(first.DraftRevision, definition)
	input := configmodel.ProjectTemplateUpgradeInput{TemplateRevision: second.Revision, Projects: []configmodel.ProjectTemplateUpgradeSelection{
		{ProjectID: clean.ID}, {ProjectID: changed.ID},
	}}
	preview, err := repo.Definition.PreviewTemplateUpgrade(ctx, definitionActorForAPITest(t, admin), template.ID, input)
	must(t, err)
	if len(preview.Projects) != 2 || preview.Projects[0].Status != "ready" || preview.Projects[1].Status != "conflicts" ||
		!slices.ContainsFunc(preview.Projects[1].Changes, func(change configmodel.ProjectTemplateUpgradeChange) bool {
			return change.ID == "definition.hierarchyTrees/delivery" && change.Action == "conflict"
		}) {
		t.Fatalf("upgrade preview did not report the conflict by tree ID: %+v", preview)
	}
	result, err := repo.Definition.ApplyTemplateUpgrade(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	must(t, err)
	if len(result.Projects) != 2 || result.Projects[0].Status != "published" || result.Projects[1].Status != "drafted" {
		t.Fatalf("failed to publish only the conflict-free tree upgrade: %+v", result)
	}
	current, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), clean.ID)
	must(t, err)
	if !reflect.DeepEqual(current.Configuration.HierarchyTrees, definition.HierarchyTrees) {
		t.Fatalf("clean upgrade changed the incoming layers: %+v", current.Configuration.HierarchyTrees)
	}
	local, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), changed.ID)
	must(t, err)
	if len(local.Configuration.HierarchyTrees) != 2 || local.Configuration.HierarchyTrees[0].Name != "项目自己的树名" {
		t.Fatalf("drafted conflict lost the project-owned tree: %+v", local.Configuration.HierarchyTrees)
	}
}
