package server_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestFoundationLocalRelatedViewFieldSemanticsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor := definitionActorForAPITest(t, admin)
	space, err := repo.Definition.CreateSpace(ctx, actor, "同项目关联视图")
	must(t, err)
	priority := func(operand string) *viewsmodel.RecordQueryFilter {
		return &viewsmodel.RecordQueryFilter{FieldID: "level", Operator: "eq", Value: json.RawMessage(`"` + operand + `"`)}
	}
	view := configmodel.ProjectDetailRelatedView{ID: "high-priority", Name: "高优先级",
		Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: "tasks", Name: "任务", TypeID: "task"}},
		Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "field", ID: "level", Name: "优先级", FieldKind: "select",
			Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "tasks", FieldID: "priority"}}}},
		DefaultOperations: &viewsmodel.RecordRelatedViewOperations{Filter: priority("高")},
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "anchor", Key: "anchor", Name: "锚点", DetailFormID: "detail"},
			{ID: "task", Key: "task", Name: "任务", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "priority"}}},
		},
		Fields: []configmodel.ProjectField{{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []configmodel.Option{
			{ID: "urgent", Label: "高"}, {ID: "normal", Label: "低"},
		}}},
		Forms: []configmodel.ProjectForm{{ID: "detail", Key: "detail", Name: "详情", Context: "detail", TypeID: "anchor",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "tab", Name: "任务", RelatedViews: []configmodel.ProjectDetailRelatedView{view}}}}}},
	})
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, actor, configmodel.CreateProjectInput{Name: "关联视图", SpaceID: space.ID}, release)
	must(t, err)
	create := func(kind, title, option string) string {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}
		if option != "" {
			input.Values = map[string]json.RawMessage{"priority": json.RawMessage(`"` + option + `"`)}
		}
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record.ID
	}
	anchor, high, low := create("anchor", "总览", ""), create("task", "A", "urgent"), create("task", "B", "normal")
	check := func(filter *viewsmodel.RecordQueryFilter, want string) {
		t.Helper()
		page, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, admin), project.ID, anchor, view.ID, workitemmodel.RecordRelatedViewQuery{Filter: filter})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].RecordID != want || page.DefaultsApplied != (filter == nil) {
			t.Errorf("filter %v got %+v (defaults=%v), want record %s", filter, page.Items, page.DefaultsApplied, want)
		}
		raw, err := json.Marshal(page)
		must(t, err)
		if bytes.Contains(raw, []byte("choiceBindings")) || bytes.Contains(raw, []byte("relatedViewBindings")) {
			t.Fatalf("private identities exposed: %s", raw)
		}
	}
	edit := func(change func(*configmodel.ProjectDefinition)) {
		t.Helper()
		_, err := editViewFixtureDefinition(t, ctx, repo, admin, project.ID, change)
		must(t, err)
	}
	check(nil, high)
	edit(func(d *configmodel.ProjectDefinition) {
		options := d.Fields[0].Options
		options[0].Label, options[1].Label = options[1].Label, options[0].Label
	})
	check(nil, high)
	check(priority("高"), low)
	edit(func(d *configmodel.ProjectDefinition) {
		d.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations.SortColumnID = "title"
	})
	check(nil, high)
	edit(func(d *configmodel.ProjectDefinition) {
		d.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations.Filter = nil
	})
	edit(func(d *configmodel.ProjectDefinition) {
		d.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations.Filter = priority("高")
	})
	check(nil, low)
}
