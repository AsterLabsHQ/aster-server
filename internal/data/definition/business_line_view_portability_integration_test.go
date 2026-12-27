package definition_test

import (
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestBusinessLineViewFilterSurvivesTemplateImportOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	source, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "共享视图来源空间")
	must(t, err)
	target, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "共享视图落地空间")
	must(t, err)
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), source.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: []definitionmodel.BusinessLineDefinition{
		{ID: "source-line", Name: "原审批业务", RoutingKey: "review", Active: true},
	}})
	must(t, err)
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), target.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: []definitionmodel.BusinessLineDefinition{
		{ID: "local-department", Name: "目标审批业务", RoutingKey: "review", Active: true},
		{ID: "child-department", ParentID: "local-department", Name: "后续协作", Active: true},
		{ID: "source-line", Name: "同名标识的独立业务", RoutingKey: "other", Active: true},
	}})
	must(t, err)
	config := configmodel.ProjectDefinition{Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "事项"}}}
	release := publishDefinitionTemplate(t, repo, admin, source.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "来源视图项目", SpaceID: source.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	portable := &viewsmodel.BusinessLineFilter{RoutingKeys: []string{"review"}, IncludeDescendants: true, IncludeUnassigned: true}
	shared, err := repo.Views.CreateView(ctx, viewActor(admin), project.ID, configmodel.ViewInput{
		Name: "共享审批视图", Visibility: "shared", TypeID: "issue", Mode: "list", BusinessLineFilter: portable,
	})
	must(t, err)
	_, err = repo.Views.CreateView(ctx, viewActor(admin), project.ID, configmodel.ViewInput{
		Name: "原空间本地视图", Visibility: "shared", TypeID: "issue", Mode: "list",
		BusinessLineFilter: &viewsmodel.BusinessLineFilter{LineIDs: []string{"source-line"}},
	})
	must(t, err)
	_, err = repo.Views.CreateView(ctx, viewActor(admin), project.ID, configmodel.ViewInput{
		Name: "个人审批视图", Visibility: "private", TypeID: "issue", Mode: "list", BusinessLineFilter: portable,
	})
	must(t, err)
	template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(admin), configmodel.CreateTemplateInput{Name: "复用共享审批视图", ProjectID: project.ID})
	must(t, err)
	published, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(admin), template.ID, template.Revision)
	must(t, err)
	if len(published.SharedViews) != 1 || published.SharedViews[0].SourceID != shared.ID ||
		!reflect.DeepEqual(published.SharedViews[0].BusinessLineFilter, portable) {
		t.Fatalf("project snapshot did not preserve just the portable shared filter: %+v", published.SharedViews)
	}

	destination, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		Name: "目标空间的审批模板", SpaceID: target.ID, DraftOnly: true,
	})
	must(t, err)
	selection := configmodel.ProjectTemplateImportInput{
		SourceTemplateID: template.ID, SourceTemplateRevision: template.Revision, ExpectedDraftRevision: 1,
		Selections: []configmodel.ProjectTemplateImportReference{{Kind: "sharedView", ID: shared.ID}},
	}
	preflight, err := repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(admin), destination.ID, selection)
	must(t, err)
	if !preflight.CanImport {
		t.Fatalf("portable project view was not importable in another space: %+v", preflight)
	}
	draft, err := repo.Definition.ImportProjectTemplate(ctx, definitionActorForTest(admin), destination.ID, selection, preflight.PreviewHash)
	must(t, err)
	compiled, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), destination.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	newProject, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "目标审批项目", SpaceID: target.ID, TemplateID: destination.ID, TemplateRevision: compiled.Revision,
	})
	must(t, err)
	views, err := readTemplateViews(ctx, repo, testSubject(admin), newProject.ID)
	must(t, err)
	if len(views) != 1 || views[0].ID == shared.ID || !reflect.DeepEqual(views[0].BusinessLineFilter, portable) || views[0].Stale {
		t.Fatalf("destination did not adopt the view as its own configurable shared view: %+v", views)
	}
	for _, line := range []string{"local-department", "child-department", "source-line", ""} {
		_, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), newProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "目标事项", BusinessLineID: line}, "")
		must(t, err)
	}
	hits, err := repo.WorkItemQuery.QueryRecords(ctx, workItemQueryCaller(admin), newProject.ID, workitemqueryfixture.RecordQueryInput{ViewID: views[0].ID})
	must(t, err)
	found := make(map[string]bool, len(hits.Items))
	for _, item := range hits.Items {
		found[item.BusinessLineID] = true
	}
	if want := (map[string]bool{"local-department": true, "child-department": true, "": true}); !reflect.DeepEqual(found, want) {
		t.Fatalf("filter retained source-local IDs or dropped the destination subtree: %v", found)
	}
}
