package store_test

import (
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestBusinessLineViewFilterSurvivesTemplateImportOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	source, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "共享视图来源空间")
	must(t, err)
	target, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "共享视图落地空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), source.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: []store.BusinessLineDefinition{
		{ID: "source-line", Name: "原审批业务", RoutingKey: "review", Active: true},
	}})
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), target.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: []store.BusinessLineDefinition{
		{ID: "local-department", Name: "目标审批业务", RoutingKey: "review", Active: true},
		{ID: "child-department", ParentID: "local-department", Name: "后续协作", Active: true},
		{ID: "source-line", Name: "同名标识的独立业务", RoutingKey: "other", Active: true},
	}})
	must(t, err)
	config := store.ProjectDefinition{Revision: 1, Types: []store.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "事项"}}}
	release := publishDefinitionFixture(t, repo, admin, source.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "来源视图项目", SpaceID: source.ID}, release.Revision)
	must(t, err)
	portable := &store.BusinessLineFilter{RoutingKeys: []string{"review"}, IncludeDescendants: true, IncludeUnassigned: true}
	shared, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "共享审批视图", Visibility: "shared", TypeID: "issue", Mode: "list", BusinessLineFilter: portable,
	})
	must(t, err)
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "原空间本地视图", Visibility: "shared", TypeID: "issue", Mode: "list",
		BusinessLineFilter: &store.BusinessLineFilter{LineIDs: []string{"source-line"}},
	})
	must(t, err)
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "个人审批视图", Visibility: "private", TypeID: "issue", Mode: "list", BusinessLineFilter: portable,
	})
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{Name: "复用共享审批视图", ProjectID: project.ID})
	must(t, err)
	published, err := definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(admin), template.ID, template.Revision)
	must(t, err)
	if len(published.SharedViews) != 1 || published.SharedViews[0].SourceID != shared.ID ||
		!reflect.DeepEqual(published.SharedViews[0].BusinessLineFilter, portable) {
		t.Fatalf("project snapshot did not preserve just the portable shared filter: %+v", published.SharedViews)
	}

	destination, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		Name: "目标空间的审批模板", SpaceID: target.ID, DraftOnly: true,
	})
	must(t, err)
	selection := store.ProjectTemplateImportInput{
		SourceTemplateID: template.ID, SourceTemplateRevision: template.Revision, ExpectedDraftRevision: 1,
		Selections: []store.ProjectTemplateImportReference{{Kind: "sharedView", ID: shared.ID}},
	}
	preflight, err := definitionServiceForTest(repo).PreviewProjectTemplateImport(ctx, definitionActorForTest(admin), destination.ID, selection)
	must(t, err)
	if !preflight.CanImport {
		t.Fatalf("portable project view was not importable in another space: %+v", preflight)
	}
	draft, err := definitionServiceForTest(repo).ImportProjectTemplate(ctx, definitionActorForTest(admin), destination.ID, selection, preflight.PreviewHash)
	must(t, err)
	compiled, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), destination.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	newProject, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "目标审批项目", SpaceID: target.ID, TemplateID: destination.ID, TemplateRevision: compiled.Revision,
	})
	must(t, err)
	views, err := newTestViewsReader(t, db, repo).Views(ctx, admin, newProject.ID)
	must(t, err)
	if len(views) != 1 || views[0].ID == shared.ID || !reflect.DeepEqual(views[0].BusinessLineFilter, portable) || views[0].Stale {
		t.Fatalf("destination did not adopt the view as its own configurable shared view: %+v", views)
	}
	for _, line := range []string{"local-department", "child-department", "source-line", ""} {
		_, err := createRecordForTest(repo, ctx, admin, newProject.ID, store.CreateRecordInput{TypeID: "issue", Title: "目标事项", BusinessLineID: line}, "")
		must(t, err)
	}
	hits, err := queryRecords(repo, ctx, admin, newProject.ID, store.RecordQueryInput{ViewID: views[0].ID})
	must(t, err)
	found := make(map[string]bool, len(hits.Items))
	for _, item := range hits.Items {
		found[item.BusinessLineID] = true
	}
	if want := (map[string]bool{"local-department": true, "child-department": true, "": true}); !reflect.DeepEqual(found, want) {
		t.Fatalf("filter retained source-local IDs or dropped the destination subtree: %v", found)
	}
}
