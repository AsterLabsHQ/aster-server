package store_test

import (
	"encoding/json"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectTemplateCaptureExcludesFixedViewsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), "固定视图模板隔离空间")
	must(t, err)
	release := publishDefinitionFixture(t, repo, actor, space.ID, store.ProjectDefinition{
		Revision: 1, Types: []store.ProjectWorkItemType{{ID: "request", Key: "request", Name: "需求"}},
	})
	source, err := createProjectFromDefinition(ctx, repo, actor, store.CreateProjectInput{
		Name: "包含来源清单的项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	record, err := createRecordForTest(repo, ctx, actor, source.ID, store.CreateRecordInput{TypeID: "request", Title: "仅在来源项目中的事项"}, "")
	must(t, err)
	records := []string{record.ID}
	fixed, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(actor), source.ID, store.ViewInput{
		Name: "来源固定清单", TypeID: "request", Mode: "list", Visibility: "shared", Scope: "fixed", RecordIDs: &records,
	})
	must(t, err)
	conditional, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(actor), source.ID, store.ViewInput{
		Name: "普通条件视图", TypeID: "request", Mode: "list", Visibility: "shared",
	})
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), source.ID)
	must(t, err)
	config.Modules = []store.Module{{ID: "requests", Name: "需求入口", TypeID: "request", DefaultViewID: fixed.ID}}
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(actor), source.ID, projectContent(config))
	must(t, err)
	preview, err := definitionServiceForTest(repo).PreviewProjectTemplateCapture(ctx, definitionActorForTest(actor), source.ID)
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
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(actor), store.CreateTemplateInput{
		Name: "新项目的可复用视图", ProjectID: source.ID, DraftOnly: true, CapturePreviewHash: preview.PreviewHash,
	})
	must(t, err)
	draft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(actor), template.ID)
	must(t, err)
	published, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(actor), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	target, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(actor), store.CreateProjectInput{
		Name: "从可复用视图创建", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: published.Revision,
	})
	must(t, err)
	views, err := newTestViewsReader(t, db, repo).Views(ctx, actor, target.ID)
	must(t, err)
	if len(views) != 1 || views[0].Name != conditional.Name || views[0].Scope != "" || views[0].RecordIDs != nil {
		t.Fatalf("created project widened or copied a fixed source view: %+v", views)
	}
}
