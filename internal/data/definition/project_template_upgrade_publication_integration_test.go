package definition_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectTemplateUpgradeOrdinaryDraftPublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "模板升级事务")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{Name: "首版模板", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	definition := configmodel.ProjectDefinition{Types: []configmodel.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "工单"}}}
	views := []configmodel.ProjectTemplateSharedView{{SourceID: "queue-view", ViewInput: configmodel.ViewInput{
		Name: "模板队列", Visibility: "shared", TypeID: "issue", Mode: "list",
	}}}
	modules := []configmodel.Module{{ID: "queue", TypeID: "issue", Name: "处理队列", DefaultViewID: "queue-view"}}
	firstDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definition, Modules: &modules, SharedViews: &views,
	})
	must(t, err)
	first, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: firstDraft.DraftRevision})
	must(t, err)
	projects := make([]definitionmodel.Project, 0, 2)
	for _, name := range []string{"确认升级", "担心共享视图变化"} {
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: template.ID})
		must(t, err)
		projects = append(projects, project)
	}
	definition.Types[0].Name, views[0].Name, modules[0].Name = "服务工单", "模板分派队列", "分派队列"
	secondDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: firstDraft.DraftRevision, Name: template.Name, Definition: &definition, Modules: &modules, SharedViews: &views,
	})
	must(t, err)
	second, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: secondDraft.DraftRevision})
	must(t, err)
	input := configmodel.ProjectTemplateUpgradeInput{TemplateRevision: second.Revision, Projects: []configmodel.ProjectTemplateUpgradeSelection{
		{ProjectID: projects[0].ID}, {ProjectID: projects[1].ID},
	}}
	preview, err := repo.Definition.PreviewTemplateUpgrade(ctx, definitionActorForTest(owner), template.ID, input)
	must(t, err)
	staged, err := repo.Definition.ApplyTemplateUpgrade(ctx, definitionActorForTest(owner), template.ID, configmodel.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash,
	})
	must(t, err)
	assertOrigin := func(projectID string, revision int64) {
		t.Helper()
		var actual int64
		must(t, db.QueryRowContext(ctx, `SELECT template_revision FROM projects WHERE (tenant_id,id)=($1,$2)`,
			owner.TenantID, projectID).Scan(&actual))
		if actual != revision {
			t.Fatalf("project %s origin = %d, want %d", projectID, actual, revision)
		}
	}
	for i, project := range projects {
		if staged.Projects[i].DraftRevision < 1 {
			t.Fatalf("upgrade was not staged for %s: %+v", project.ID, staged.Projects[i])
		}
		assertOrigin(project.ID, first.Revision)
	}
	project := projects[0]
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if draft.TemplateUpgrade == nil || draft.TemplateUpgrade.TemplateRevision != second.Revision {
		t.Fatalf("ordinary project draft did not show pending upgrade: %+v", draft)
	}
	draft.Configuration.Types[0].Name = "本地服务工单"
	edited, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	if edited.TemplateUpgrade == nil || edited.Revision != draft.Revision+1 {
		t.Fatalf("draft edits lost pending template provenance: %+v", edited)
	}
	projectPreview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: edited.Revision, BaseProjectRevision: edited.BaseProjectRevision,
	})
	must(t, err)
	if !projectPreview.CanPublish || projectPreview.TemplateUpgrade == nil {
		t.Fatalf("pending project draft could not preview: %+v", projectPreview)
	}
	config, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: edited.Revision, BaseProjectRevision: edited.BaseProjectRevision, PreviewHash: projectPreview.PreviewHash,
	})
	must(t, err)
	savedViews, err := readTemplateViews(ctx, repo, testSubject(owner), project.ID)
	must(t, err)
	if len(savedViews) != 1 || len(config.Modules) != 1 || len(config.Types) != 1 ||
		config.Types[0].Name != "本地服务工单" || config.Modules[0].Name != "分派队列" ||
		config.Modules[0].DefaultViewID != savedViews[0].ID || savedViews[0].Name != "模板分派队列" {
		t.Fatalf("publication did not combine edited definition with staged project content: %+v / %+v", config, savedViews)
	}
	assertOrigin(project.ID, second.Revision)
	publishedDraft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if publishedDraft.TemplateUpgrade != nil {
		t.Fatalf("published draft retained an open upgrade: %+v", publishedDraft.TemplateUpgrade)
	}

	project = projects[1]
	draft, err = repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	projectPreview, err = repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	if !projectPreview.CanPublish {
		t.Fatalf("second draft should be publishable before view edits: %+v", projectPreview)
	}
	savedViews, err = readTemplateViews(ctx, repo, testSubject(owner), project.ID)
	must(t, err)
	update := savedViews[0].ViewInput
	update.Name = "项目自行修改了队列"
	_, err = repo.Views.UpdateView(ctx, viewActor(owner), project.ID, savedViews[0].ID, viewsmodel.ProjectViewEditInput{ViewInput: update, Revision: savedViews[0].SettingsRevision})
	must(t, err)
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, PreviewHash: projectPreview.PreviewHash,
	})
	requireDomainError(t, err, http.StatusConflict, "stale_project_template_upgrade_draft")
	assertOrigin(project.ID, first.Revision)
	unchanged, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if unchanged.Revision != draft.BaseProjectRevision || unchanged.Modules[0].Name != "处理队列" {
		t.Fatalf("stale view committed an unrelated upgrade write: %+v", unchanged)
	}
	restored, err := repo.Definition.RestoreProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, unchanged.Revision, configmodel.RestoreProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: unchanged.Revision,
	})
	must(t, err)
	current, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if current.TemplateUpgrade != nil || current.Revision != restored.Revision {
		t.Fatalf("restoring a published project definition retained the stale upgrade: %+v", current)
	}
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: restored.Revision, BaseProjectRevision: restored.BaseProjectRevision,
	})
	must(t, err)
	assertOrigin(project.ID, first.Revision)
	input.Projects = []configmodel.ProjectTemplateUpgradeSelection{{ProjectID: project.ID}}
	preview, err = repo.Definition.PreviewTemplateUpgrade(ctx, definitionActorForTest(owner), template.ID, input)
	must(t, err)
	if preview.Projects[0].Status == "blocked" {
		t.Fatalf("the restored project could not start another upgrade: %+v", preview.Projects[0])
	}
}
