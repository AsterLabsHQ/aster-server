package store_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectTemplateViewCriteriaOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "共享视图条件模板空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member.MemberID, "member")
	must(t, err)
	definition := rollupFixture()
	portfolio := &definition.Types[0]
	portfolio.RoleIDs = []string{"finance"}
	definition.Types[2].FieldBindings[0].ReadRoleIDs = nil
	definition.Fields = append(definition.Fields,
		store.ProjectField{ID: "score", Key: "score", Name: "项目金额", Kind: "formula",
			Formula: &store.FormulaDefinition{ResultKind: "number", Expression: store.FormulaExpression{Op: "rollup", RollupID: "direct-amount"}}},
		store.ProjectField{ID: "category", Key: "category", Name: "项目分类", Kind: "select",
			Options: []store.Option{{ID: "ordinary", Label: "常规"}}},
		store.ProjectField{ID: "contact", Key: "contact", Name: "项目联系人", Kind: "member"},
		store.ProjectField{ID: "internal-number", Key: "internal-number", Name: "内部数字", Kind: "number"},
	)
	portfolio.FieldBindings = []store.ProjectFieldBinding{{FieldID: "score"}, {FieldID: "category"}, {FieldID: "contact"},
		{FieldID: "internal-number", ReadRoleIDs: []string{"finance"}}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	source, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "配置共享视图的来源项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), source.ID, member.MemberID, "editor")
	must(t, err)
	createView := func(name string, filter *store.RecordQueryFilter, sort *store.RecordFormulaSort) store.SavedView {
		t.Helper()
		input := store.ViewInput{Name: name, TypeID: "portfolio", Mode: "list", Visibility: "shared", Filter: filter, FormulaSort: sort}
		if filter != nil && filter.FieldID == "internal-number" {
			input.CriteriaAudience = "project_administrators"
		}
		view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), source.ID, input)
		must(t, err)
		return view
	}
	portableFilter := &store.RecordQueryFilter{All: []store.RecordQueryFilter{
		{FieldID: "category", Operator: "eq", Value: json.RawMessage(`"ordinary"`)},
		{FieldID: "score", Operator: "gt", Value: json.RawMessage("1.200")},
	}}
	portable := createView("可保存的金额筛选", portableFilter, &store.RecordFormulaSort{FieldID: "score", Direction: "desc"})
	protected := createView("保护的字段条件", &store.RecordQueryFilter{FieldID: "internal-number", Operator: "eq", Value: json.RawMessage("12345")}, nil)
	containsMember := createView("绑定来源项目成员", &store.RecordQueryFilter{FieldID: "contact", Operator: "eq", Value: json.RawMessage(`"zhou"`)}, nil)
	memberPresence := createView("是否具有联系人", &store.RecordQueryFilter{FieldID: "contact", Operator: "is_set"}, nil)
	sourceConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), source.ID)
	must(t, err)
	sourceConfig.Modules = []store.Module{{ID: "portfolio-entry", Name: "组合入口", TypeID: "portfolio", DefaultViewID: protected.ID}}
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), source.ID, projectContent(sourceConfig))
	must(t, err)

	preview, err := definitionServiceForTest(repo).PreviewProjectTemplateCapture(ctx, definitionActorForTest(admin), source.ID)
	must(t, err)
	capturedByID := func(views []store.ProjectTemplateSharedView, id string) store.ProjectTemplateSharedView {
		index := slices.IndexFunc(views, func(view store.ProjectTemplateSharedView) bool { return view.SourceID == id })
		if index < 0 {
			return store.ProjectTemplateSharedView{}
		}
		return views[index]
	}
	captured := capturedByID(preview.SharedViews, portable.ID)
	if !reflect.DeepEqual(captured.Filter, portable.Filter) || !reflect.DeepEqual(captured.FormulaSort, portable.FormulaSort) ||
		capturedByID(preview.SharedViews, protected.ID).SourceID == "" || capturedByID(preview.SharedViews, memberPresence.ID).SourceID == "" ||
		capturedByID(preview.SharedViews, containsMember.ID).SourceID != "" || len(preview.SharedViews) != 3 {
		t.Fatalf("capture omitted portable criteria or included an explicit project member: %+v", preview.SharedViews)
	}
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		Name: "共享视图另存模板", ProjectID: source.ID, DraftOnly: true, CapturePreviewHash: preview.PreviewHash,
	})
	must(t, err)
	draft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(admin), template.ID)
	must(t, err)
	first, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	visible, err := definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(member), template.ID, first.Revision)
	must(t, err)
	if len(visible.SharedViews) != 2 || capturedByID(visible.SharedViews, protected.ID).SourceID != "" ||
		capturedByID(visible.SharedViews, portable.ID).SourceID == "" || visible.Configuration.Modules[0].DefaultViewID != "" {
		t.Fatalf("non-admin template projection disclosed protected criteria or left a dangling module default: %+v", visible)
	}
	if len(first.SharedViews) != 3 || first.Configuration.Modules[0].DefaultViewID != protected.ID {
		t.Fatalf("admin release lost valid views or actual module default: %+v", first)
	}

	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "从共享视图模板创建", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	copiedViews, err := newTestViewsReader(t, db, repo).Views(ctx, admin, project.ID)
	must(t, err)
	viewIndex := slices.IndexFunc(copiedViews, func(view store.SavedView) bool { return view.Name == portable.Name })
	if viewIndex < 0 || len(copiedViews) != 3 {
		t.Fatalf("created project omitted portable shared views: %+v", copiedViews)
	}
	copied := copiedViews[viewIndex]
	if copied.ID == portable.ID || !reflect.DeepEqual(copied.Filter, portable.Filter) || !reflect.DeepEqual(copied.FormulaSort, portable.FormulaSort) {
		t.Fatalf("restored view lost criteria or reused a source ID: %+v", copied)
	}
	createAmount := func(title, amount string) string {
		t.Helper()
		root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "portfolio", Title: title,
			Values: map[string]json.RawMessage{"category": json.RawMessage(`"ordinary"`)}}, "")
		must(t, err)
		work, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "work", Title: title + "的交付",
			Values: map[string]json.RawMessage{"amount": json.RawMessage(amount)}}, "")
		must(t, err)
		_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.Link{RelationID: "portfolio-work", SourceID: root.ID, TargetID: work.ID})
		must(t, err)
		return root.ID
	}
	createAmount("不满足阈值", "1.1")
	middle := createAmount("仅满足旧阈值", "1.3")
	top := createAmount("满足新旧阈值", "2.3")
	checkQuery := func(want ...string) {
		t.Helper()
		page, err := queryRecords(repo, ctx, admin, project.ID, store.RecordQueryInput{ViewID: copied.ID})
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
		config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
		must(t, err)
		for i := range config.Modules {
			if config.Modules[i].ID == "portfolio-entry" {
				config.Modules[i].DefaultViewID = copied.ID
			}
		}
		config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
		must(t, err)
		extra, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "work", Title: "另一个公开交付项",
			Values: map[string]json.RawMessage{"amount": json.RawMessage("0")}}, "")
		must(t, err)
		_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.Link{RelationID: "portfolio-work", SourceID: top, TargetID: extra.ID})
		must(t, err)

		local, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
		must(t, err)
		const newRollup = "new-direct-count"
		local.Configuration.Rollups = append(local.Configuration.Rollups, store.ProjectRollup{ID: newRollup, Name: "直接关联交付项数量",
			SourceTypeID: "portfolio", Operation: "count", Path: []store.ProjectRollupHop{{RelationID: "portfolio-work", Direction: "forward"}}})
		for i := range local.Configuration.Fields {
			if local.Configuration.Fields[i].ID == "score" {
				local.Configuration.Fields[i].Formula.Expression.RollupID = newRollup
			}
		}
		local, err = definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.SaveProjectDefinitionDraftInput{
			Revision: local.Revision, BaseProjectRevision: config.Revision, Configuration: local.Configuration})
		must(t, err)
		preview, err := definitionServiceForTest(repo).PreviewProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.PreviewProjectDefinitionDraftInput{
			Revision: local.Revision, BaseProjectRevision: local.BaseProjectRevision})
		must(t, err)
		if !preview.CanPublish || len(preview.Issues) != 0 {
			t.Fatalf("candidate public rollup invalidated the module default view: %+v", preview.Issues)
		}
		published, err := definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.PublishProjectDefinitionDraftInput{
			Revision: local.Revision, BaseProjectRevision: local.BaseProjectRevision, PreviewHash: preview.PreviewHash})
		must(t, err)
		if !slices.ContainsFunc(published.Modules, func(module store.Module) bool {
			return module.ID == "portfolio-entry" && module.DefaultViewID == copied.ID
		}) {
			t.Fatalf("publication lost the module's default view: %+v", published.Modules)
		}
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
		must(t, err)
		page, err := queryRecords(repo, ctx, member, project.ID, store.RecordQueryInput{ViewID: copied.ID})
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
	nextDraft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
		Name: draft.Name, DraftRevision: draft.DraftRevision, SharedViews: &draft.SharedViews,
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: nextDraft.DraftRevision})
	must(t, err)
}
