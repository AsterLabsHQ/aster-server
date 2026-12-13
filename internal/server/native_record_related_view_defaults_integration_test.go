package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordRelatedViewDefaultsOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &relatedViewCapabilityTracer{}
	repo := projectfixture.New(pgfixture.OpenWithTracer(t, ctx, trace))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const mixedView, hiddenView, secretToken = "default-ready", "default-secret", "internal-default-operand"
	view := configmodel.ProjectDetailRelatedView{ID: mixedView, Name: "交付",
		Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: "deliveries", Name: "交付", TypeID: "delivery"}},
		Columns: []configmodel.ProjectRelatedViewColumn{
			{Kind: "title"}, {Kind: "aggregate", AggregateFieldID: "rank"},
			{Kind: "field", ID: "stage", Name: "发布状态", FieldKind: "select",
				Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "deliveries", FieldID: "stage"}}},
			{Kind: "field", ID: "secret", Name: "内部分类", FieldKind: "text",
				Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "deliveries", FieldID: "secret"}}},
		},
		DefaultOperations: &workitemfixture.RecordRelatedViewOperations{SortColumnID: "rank", SortDirection: "desc", GroupColumnID: "secret",
			Filter: &viewsmodel.RecordQueryFilter{Any: []viewsmodel.RecordQueryFilter{
				{FieldID: "stage", Operator: "eq", Value: json.RawMessage(`"Ready"`)},
				{FieldID: "secret", Operator: "eq", Value: json.RawMessage(`"` + secretToken + `"`)},
			}}},
	}
	hidden := view
	hidden.ID, hidden.Name = hiddenView, "内部分类为空"
	hidden.DefaultOperations = &workitemfixture.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{FieldID: "secret", Operator: "is_empty"}}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "带默认操作的关联视图")
	must(t, err)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "anchor", Key: "anchor", Name: "锚点", DetailFormID: "detail"},
			{ID: "delivery", Key: "delivery", Name: "交付", RoleIDs: []string{"reviewer"},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "effort"}, {FieldID: "stage"}, {FieldID: "secret", ReadRoleIDs: []string{"reviewer"}}}},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "内部审核员"}},
		Fields: []configmodel.ProjectField{
			{ID: "effort", Key: "effort", Name: "投入", Kind: "number"},
			{ID: "stage", Key: "stage", Name: "发布状态", Kind: "select",
				Options: []configmodel.Option{{ID: "ready", Label: "Ready"}, {ID: "pending", Label: "Pending"}}},
			{ID: "secret", Key: "secret", Name: "内部分类", Kind: "text"},
		},
		AggregateFields: []configmodel.ProjectAggregateField{
			{ID: "rank", Key: "rank", Name: "统一排序", FieldKind: "number", Mappings: []configmodel.ProjectAggregateFieldMapping{{TypeID: "delivery", FieldID: "effort"}}},
		},
		Forms: []configmodel.ProjectForm{{ID: "detail", Key: "detail", Name: "详情", Context: "detail", TypeID: "anchor",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "tab", Name: "交付", RelatedViews: []configmodel.ProjectDetailRelatedView{view, hidden}}}}}},
	})
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "关联视图默认查询", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
	must(t, err)
	create := func(typeID, title, data string) workitemmodel.Record {
		t.Helper()
		var values map[string]json.RawMessage
		must(t, json.Unmarshal([]byte(data), &values))
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title, Values: values}, "")
		must(t, err)
		return record
	}
	anchor := create("anchor", "交付总览", "{}")
	high := create("delivery", "排名最高", `{"effort":12,"stage":"ready","secret":"another-private-value"}`)
	low := create("delivery", "排名靠后", `{"effort":5,"stage":"ready"}`)
	pending := create("delivery", "待发布", `{"effort":2,"stage":"pending","secret":"`+secretToken+`"}`)
	query := func(actor testworld.Actor, id string, input workitemfixture.RecordRelatedViewQuery) workitemfixture.RecordRelatedViewPage {
		t.Helper()
		page, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, actor), project.ID, anchor.ID, id, input)
		must(t, err)
		return page
	}
	assertPage := func(page workitemfixture.RecordRelatedViewPage, defaults bool, want ...string) {
		t.Helper()
		var ids []string
		for _, item := range page.Items {
			ids = append(ids, item.RecordID)
			if item.GroupKey != nil || item.GroupLabel != "" || item.Values["secret"] != nil {
				t.Fatalf("inherited query exposed a hidden group or field: %+v", item)
			}
		}
		if !slices.Equal(ids, want) || page.DefaultsApplied != defaults {
			t.Fatalf("incorrect default operation result: %+v, expected IDs %v", page, want)
		}
	}
	trace.reads.Store(0)
	head, err := repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, member), project.ID, anchor.ID, mixedView, workitemmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	assertPage(head, true, high.ID)
	if head.NextCursor == "" || len(head.OperationColumns) != 0 || trace.reads.Load() != 0 {
		t.Fatalf("GET omitted continuation or discovered operation capabilities: %+v", head)
	}
	tail := query(member, mixedView, workitemfixture.RecordRelatedViewQuery{RecordPageQuery: workitemmodel.RecordPageQuery{Limit: 1, Cursor: head.NextCursor}})
	assertPage(tail, true, low.ID)
	if tail.NextCursor != "" || !slices.ContainsFunc(tail.OperationColumns, func(column workitemfixture.RecordRelatedViewColumn) bool { return column.ID == "rank" }) ||
		slices.ContainsFunc(tail.OperationColumns, func(column workitemfixture.RecordRelatedViewColumn) bool { return column.ID == "secret" }) {
		t.Fatalf("POST disclosed restricted operation capabilities or lost aggregate mapping: %+v", tail)
	}
	withCursor := workitemmodel.RecordPageQuery{Cursor: head.NextCursor}
	for _, request := range []workitemfixture.RecordRelatedViewQuery{
		{RecordPageQuery: withCursor, SortColumnID: "rank", SortDirection: "desc"},
		{RecordPageQuery: withCursor, SkipViewDefaults: true},
	} {
		_, err = repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, member), project.ID, anchor.ID, mixedView, request)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	}
	assertPage(query(member, mixedView, workitemfixture.RecordRelatedViewQuery{SkipViewDefaults: true}), false, pending.ID, low.ID, high.ID)
	assertPage(query(member, mixedView, workitemfixture.RecordRelatedViewQuery{SortColumnID: "rank"}), false, pending.ID, low.ID, high.ID)
	assertPage(query(member, hiddenView, workitemfixture.RecordRelatedViewQuery{}), true)
	adminEmpty := query(admin, hiddenView, workitemfixture.RecordRelatedViewQuery{})
	if !adminEmpty.DefaultsApplied || len(adminEmpty.Items) != 1 || adminEmpty.Items[0].RecordID != low.ID {
		t.Fatalf("an authorized empty field should satisfy its configured filter: %+v", adminEmpty)
	}

	installation := installViewFixtureApp(t, repo, admin, project, "关联视图默认查询应用", "viewer", []string{openplatformbiz.ApplicationScopeWorkItemsRead})
	app := issueViewFixtureApp(t, repo, installation, nil)
	assertPage(query(app, mixedView, workitemfixture.RecordRelatedViewQuery{}), true, high.ID, low.ID)
	assertPage(query(app, hiddenView, workitemfixture.RecordRelatedViewQuery{}), true)
	form, err := repo.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, member), project.ID, anchor.ID)
	must(t, err)
	payload, err := json.Marshal([]any{form, head, tail})
	must(t, err)
	if strings.Contains(string(payload), secretToken) || strings.Contains(string(payload), "defaultOperations") {
		t.Fatalf("runtime layout/page disclosed configured operands: %s", payload)
	}

	draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations.SortDirection = "asc"
	nextRelease := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, nextRelease)
	must(t, err)
	_, err = repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, member), project.ID, anchor.ID, mixedView, withCursor)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	assertPage(query(member, mixedView, workitemfixture.RecordRelatedViewQuery{}), true, low.ID, high.ID)
}
