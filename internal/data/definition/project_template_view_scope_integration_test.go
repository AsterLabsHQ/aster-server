package definition_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectTemplateCaptureExcludesFixedViewsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "固定视图模板隔离空间")
	must(t, err)
	release := publishDefinitionTemplate(t, repo, actor, space.ID, configmodel.ProjectDefinition{
		Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "request", Key: "request", Name: "需求"}},
	})
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{
		Name: "包含来源清单的项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "仅在来源项目中的事项"}, "")
	must(t, err)
	records := []string{record.ID}
	fixed, err := repo.Views.CreateView(ctx, viewActor(actor), source.ID, configmodel.ViewInput{
		Name: "来源固定清单", TypeID: "request", Mode: "list", Visibility: "shared", Scope: "fixed", RecordIDs: &records,
	})
	must(t, err)
	conditional, err := repo.Views.CreateView(ctx, viewActor(actor), source.ID, configmodel.ViewInput{
		Name: "普通条件视图", TypeID: "request", Mode: "list", Visibility: "shared",
	})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(actor), source.ID)
	must(t, err)
	config.Modules = []configmodel.Module{{ID: "requests", Name: "需求入口", TypeID: "request", DefaultViewID: fixed.ID}}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), source.ID, projectContent(config))
	must(t, err)
	preview, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(actor), source.ID)
	must(t, err)
	if len(preview.SharedViews) != 1 || preview.SharedViews[0].SourceID != conditional.ID || preview.Configuration.Modules[0].DefaultViewID != "" {
		t.Fatalf("capture retained fixed view or its module reference: %+v", preview)
	}
	encoded, err := json.Marshal(preview)
	must(t, err)
	for _, private := range []string{fixed.ID, record.ID, fixed.Name} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("preview disclosed source fixed view membership: %s", private)
		}
	}
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(actor), configmodel.CreateTemplateInput{
		Name: "新项目的可复用视图", ProjectID: source.ID, DraftOnly: true, CapturePreviewHash: preview.PreviewHash,
	})
	must(t, err)
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(actor), template.ID)
	must(t, err)
	published, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(actor), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	target, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{
		Name: "从可复用视图创建", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: published.Revision,
	})
	must(t, err)
	views, err := readTemplateViews(ctx, repo, testSubject(actor), target.ID)
	must(t, err)
	if len(views) != 1 || views[0].Name != conditional.Name || views[0].Scope != "condition" || views[0].RecordIDs != nil {
		t.Fatalf("created project widened or copied a fixed source view: %+v", views)
	}
}
