package definition_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestProjectTemplateViewCriteriaOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "共享视图条件模板空间")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member.MemberID, "member")
	must(t, err)
	definition := rollupFixture()
	portfolio := &definition.Types[0]
	portfolio.RoleIDs = []string{"finance"}
	definition.Types[2].FieldBindings[0].ReadRoleIDs = nil
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: "score", Key: "score", Name: "项目金额", Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "rollup", RollupID: "direct-amount"}}},
		configmodel.ProjectField{ID: "category", Key: "category", Name: "项目分类", Kind: "select",
			Options: []configmodel.Option{{ID: "ordinary", Label: "常规"}}},
		configmodel.ProjectField{ID: "contact", Key: "contact", Name: "项目联系人", Kind: "member"},
		configmodel.ProjectField{ID: "internal-number", Key: "internal-number", Name: "内部数字", Kind: "number"},
	)
	portfolio.FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "score"}, {FieldID: "category"}, {FieldID: "contact"},
		{FieldID: "internal-number", ReadRoleIDs: []string{"finance"}}}
	release := publishDefinitionTemplate(t, repo, admin, space.ID, definition)
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "配置共享视图的来源项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), source.ID, member.MemberID, "editor")
	must(t, err)
	createView := func(name string, filter *viewsmodel.RecordQueryFilter, sort *viewsmodel.RecordFormulaSort) viewsmodel.SavedView {
		t.Helper()
		input := configmodel.ViewInput{Name: name, TypeID: "portfolio", Mode: "list", Visibility: "shared", Filter: filter, FormulaSort: sort}
		if filter != nil && filter.FieldID == "internal-number" {
			input.CriteriaAudience = "project_administrators"
		}
		view, err := repo.Views.CreateView(ctx, viewActor(admin), source.ID, input)
		must(t, err)
		return view
	}
	portableFilter := &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{
		{FieldID: "category", Operator: "eq", Value: json.RawMessage(`"ordinary"`)},
		{FieldID: "score", Operator: "gt", Value: json.RawMessage("1.200")},
	}}
	portable := createView("可保存的金额筛选", portableFilter, &viewsmodel.RecordFormulaSort{FieldID: "score", Direction: "desc"})
	protected := createView("保护的字段条件", &viewsmodel.RecordQueryFilter{FieldID: "internal-number", Operator: "eq", Value: json.RawMessage("12345")}, nil)
	containsMember := createView("绑定来源项目成员", &viewsmodel.RecordQueryFilter{FieldID: "contact", Operator: "eq", Value: json.RawMessage(`"zhou"`)}, nil)
	memberPresence := createView("是否具有联系人", &viewsmodel.RecordQueryFilter{FieldID: "contact", Operator: "is_set"}, nil)
	sourceConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), source.ID)
	must(t, err)
	sourceConfig.Modules = []configmodel.Module{{ID: "portfolio-entry", Name: "组合入口", TypeID: "portfolio", DefaultViewID: protected.ID}}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), source.ID, projectContent(sourceConfig))
	must(t, err)

	preview, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(admin), source.ID)
	must(t, err)
	capturedByID := func(views []configmodel.ProjectTemplateSharedView, id string) configmodel.ProjectTemplateSharedView {
		index := slices.IndexFunc(views, func(view configmodel.ProjectTemplateSharedView) bool { return view.SourceID == id })
		if index < 0 {
			return configmodel.ProjectTemplateSharedView{}
		}
		return views[index]
	}
	captured := capturedByID(preview.SharedViews, portable.ID)
	if !reflect.DeepEqual(captured.Filter, portable.Filter) || !reflect.DeepEqual(captured.FormulaSort, portable.FormulaSort) ||
		capturedByID(preview.SharedViews, protected.ID).SourceID == "" || capturedByID(preview.SharedViews, memberPresence.ID).SourceID == "" ||
		capturedByID(preview.SharedViews, containsMember.ID).SourceID != "" || len(preview.SharedViews) != 3 {
		t.Fatalf("capture omitted portable criteria or included an explicit project member: %+v", preview.SharedViews)
	}
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		Name: "共享视图另存模板", ProjectID: source.ID, DraftOnly: true, CapturePreviewHash: preview.PreviewHash,
	})
	must(t, err)
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(admin), template.ID)
	must(t, err)
	first, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	visible, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(member), template.ID, first.Revision)
	must(t, err)
	if len(visible.SharedViews) != 2 || capturedByID(visible.SharedViews, protected.ID).SourceID != "" ||
		capturedByID(visible.SharedViews, portable.ID).SourceID == "" || visible.Configuration.Modules[0].DefaultViewID != "" {
		t.Fatalf("non-admin template projection disclosed protected criteria or left a dangling module default: %+v", visible)
	}
	if len(first.SharedViews) != 3 || first.Configuration.Modules[0].DefaultViewID != protected.ID {
		t.Fatalf("admin release lost valid views or actual module default: %+v", first)
	}

	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "从共享视图模板创建", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	copiedViews, err := readTemplateViews(ctx, repo, testSubject(admin), project.ID)
	must(t, err)
	viewIndex := slices.IndexFunc(copiedViews, func(view viewsmodel.SavedView) bool { return view.Name == portable.Name })
	if viewIndex < 0 || len(copiedViews) != 3 {
		t.Fatalf("created project omitted portable shared views: %+v", copiedViews)
	}
	copied := copiedViews[viewIndex]
	if copied.ID == portable.ID || !reflect.DeepEqual(copied.Filter, portable.Filter) || !reflect.DeepEqual(copied.FormulaSort, portable.FormulaSort) {
		t.Fatalf("restored view lost criteria or reused a source ID: %+v", copied)
	}
	createAmount := func(title, amount string) string {
		t.Helper()
		root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "portfolio", Title: title,
			Values: map[string]json.RawMessage{"category": json.RawMessage(`"ordinary"`)}}, "")
		must(t, err)
		work, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "work", Title: title + "的交付",
			Values: map[string]json.RawMessage{"amount": json.RawMessage(amount)}}, "")
		must(t, err)
		_, err = repo.WorkItems.CreateLink(ctx, workItemActor(admin), project.ID, workitemmodel.Link{RelationID: "portfolio-work", SourceID: root.ID, TargetID: work.ID})
		must(t, err)
		return root.ID
	}
	createAmount("不满足阈值", "1.1")
	middle := createAmount("仅满足旧阈值", "1.3")
	top := createAmount("满足新旧阈值", "2.3")
	checkQuery := func(want ...string) {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, workItemQueryCaller(admin), project.ID, workitemqueryfixture.RecordQueryInput{ViewID: copied.ID})
		must(t, err)
		got := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			got = append(got, item.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("restored view query IDs = %v, want %v", got, want)
		}
	}
	checkQuery(top, middle)
	t.Run("module default view uses candidate rollup", func(t *testing.T) {
		ctx := t.Context()
		config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
		must(t, err)
		for i := range config.Modules {
			if config.Modules[i].ID == "portfolio-entry" {
				config.Modules[i].DefaultViewID = copied.ID
			}
		}
		config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
		must(t, err)
		extra, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "work", Title: "另一个公开交付项",
			Values: map[string]json.RawMessage{"amount": json.RawMessage("0")}}, "")
		must(t, err)
		_, err = repo.WorkItems.CreateLink(ctx, workItemActor(admin), project.ID, workitemmodel.Link{RelationID: "portfolio-work", SourceID: top, TargetID: extra.ID})
		must(t, err)

		local, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
		must(t, err)
		const newRollup = "new-direct-count"
		local.Configuration.Rollups = append(local.Configuration.Rollups, configmodel.ProjectRollup{ID: newRollup, Name: "直接关联交付项数量",
			SourceTypeID: "portfolio", Operation: "count", Path: []configmodel.ProjectRollupHop{{RelationID: "portfolio-work", Direction: "forward"}}})
		for i := range local.Configuration.Fields {
			if local.Configuration.Fields[i].ID == "score" {
				local.Configuration.Fields[i].Formula.Expression.RollupID = newRollup
			}
		}
		local, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.SaveProjectDefinitionDraftInput{
			Revision: local.Revision, BaseProjectRevision: config.Revision, Configuration: local.Configuration})
		must(t, err)
		preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
			Revision: local.Revision, BaseProjectRevision: local.BaseProjectRevision})
		must(t, err)
		if !preview.CanPublish || len(preview.Issues) != 0 {
			t.Fatalf("candidate public rollup invalidated the module default view: %+v", preview.Issues)
		}
		published, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.PublishProjectDefinitionDraftInput{
			Revision: local.Revision, BaseProjectRevision: local.BaseProjectRevision, PreviewHash: preview.PreviewHash})
		must(t, err)
		if !slices.ContainsFunc(published.Modules, func(module configmodel.Module) bool {
			return module.ID == "portfolio-entry" && module.DefaultViewID == copied.ID
		}) {
			t.Fatalf("publication lost the module's default view: %+v", published.Modules)
		}
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
		must(t, err)
		page, err := repo.WorkItemQuery.QueryRecords(ctx, workItemQueryCaller(member), project.ID, workitemqueryfixture.RecordQueryInput{ViewID: copied.ID})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].ID != top {
			t.Fatalf("the default view did not query by the newly published rollup: %+v", page.Items)
		}
	})
	for i := range draft.SharedViews {
		if draft.SharedViews[i].SourceID == portable.ID {
			draft.SharedViews[i].Filter.All[1].Value = json.RawMessage("2.200")
		}
	}
	nextDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		Name: draft.Name, DraftRevision: draft.DraftRevision, SharedViews: &draft.SharedViews,
	})
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: nextDraft.DraftRevision})
	must(t, err)
}
