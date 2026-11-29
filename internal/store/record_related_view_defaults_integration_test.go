package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordRelatedViewDefaultsOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &relatedViewCapabilityTracer{}
	repo := store.New(openProjectModelTestDBWithTracer(t, ctx, trace))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const mixedView, hiddenView, secretToken = "default-ready", "default-secret", "internal-default-operand"
	view := store.SpaceDetailRelatedView{ID: mixedView, Name: "交付",
		Sources: []store.SpaceDetailRelatedViewSource{{ID: "deliveries", Name: "交付", TypeID: "delivery"}},
		Columns: []store.SpaceRelatedViewColumn{
			{Kind: "title"}, {Kind: "aggregate", AggregateFieldID: "rank"},
			{Kind: "field", ID: "stage", Name: "发布状态", FieldKind: "select",
				Mappings: []store.SpaceRelatedViewColumnMapping{{SourceID: "deliveries", FieldID: "stage"}}},
			{Kind: "field", ID: "secret", Name: "内部分类", FieldKind: "text",
				Mappings: []store.SpaceRelatedViewColumnMapping{{SourceID: "deliveries", FieldID: "secret"}}},
		},
		DefaultOperations: &store.RecordRelatedViewOperations{SortColumnID: "rank", SortDirection: "desc", GroupColumnID: "secret",
			Filter: &store.RecordQueryFilter{Any: []store.RecordQueryFilter{
				{FieldID: "stage", Operator: "eq", Value: json.RawMessage(`"Ready"`)},
				{FieldID: "secret", Operator: "eq", Value: json.RawMessage(`"` + secretToken + `"`)},
			}}},
	}
	hidden := view
	hidden.ID, hidden.Name = hiddenView, "内部分类为空"
	hidden.DefaultOperations = &store.RecordRelatedViewOperations{Filter: &store.RecordQueryFilter{FieldID: "secret", Operator: "is_empty"}}
	space, err := repo.CreateSpace(ctx, admin, "带默认操作的关联视图")
	must(t, err)
	release := publishAccessPolicyRelease(t, repo, admin, space.ID, store.SpaceConfiguration{Revision: 1,
		Types: []store.SpaceType{
			{ID: "anchor", Key: "anchor", Name: "锚点", DetailFormID: "detail"},
			{ID: "delivery", Key: "delivery", Name: "交付", RoleIDs: []string{"reviewer"},
				FieldBindings: []store.SpaceFieldBinding{{FieldID: "effort"}, {FieldID: "stage"}, {FieldID: "secret", ReadRoleIDs: []string{"reviewer"}}}},
		},
		Roles: []store.SpaceRole{{ID: "reviewer", Key: "reviewer", Name: "内部审核员"}},
		Fields: []store.SpaceField{
			{ID: "effort", Key: "effort", Name: "投入", Kind: "number"},
			{ID: "stage", Key: "stage", Name: "发布状态", Kind: "select",
				Options: []store.Option{{ID: "ready", Label: "Ready"}, {ID: "pending", Label: "Pending"}}},
			{ID: "secret", Key: "secret", Name: "内部分类", Kind: "text"},
		},
		AggregateFields: []store.SpaceAggregateField{
			{ID: "rank", Key: "rank", Name: "统一排序", FieldKind: "number", Mappings: []store.SpaceAggregateFieldMapping{{TypeID: "delivery", FieldID: "effort"}}},
		},
		Forms: []store.SpaceForm{{ID: "detail", Key: "detail", Name: "详情", Context: "detail", TypeID: "anchor",
			DetailLayout: &store.SpaceDetailLayout{Tabs: []store.SpaceDetailTab{{ID: "tab", Name: "交付", RelatedViews: []store.SpaceDetailRelatedView{view, hidden}}}}}},
	})
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "关联视图默认查询", SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, member.MemberID, "viewer")
	must(t, err)
	create := func(typeID, title, data string) store.Record {
		t.Helper()
		var values map[string]json.RawMessage
		must(t, json.Unmarshal([]byte(data), &values))
		record, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, Title: title, Values: values}, "")
		must(t, err)
		return record
	}
	anchor := create("anchor", "交付总览", "{}")
	high := create("delivery", "排名最高", `{"effort":12,"stage":"ready","secret":"another-private-value"}`)
	low := create("delivery", "排名靠后", `{"effort":5,"stage":"ready"}`)
	pending := create("delivery", "待发布", `{"effort":2,"stage":"pending","secret":"`+secretToken+`"}`)
	query := func(actor store.Principal, id string, input store.RecordRelatedViewQuery) store.RecordRelatedViewPage {
		t.Helper()
		page, err := repo.QueryRecordRelatedView(ctx, actor, project.ID, anchor.ID, id, input)
		must(t, err)
		return page
	}
	assertPage := func(page store.RecordRelatedViewPage, defaults bool, want ...string) {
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
	head, err := repo.ReadRecordRelatedView(ctx, member, project.ID, anchor.ID, mixedView, store.RecordPageQuery{Limit: 1})
	must(t, err)
	assertPage(head, true, high.ID)
	if head.NextCursor == "" || len(head.OperationColumns) != 0 || trace.reads.Load() != 0 {
		t.Fatalf("GET omitted continuation or discovered operation capabilities: %+v", head)
	}
	tail := query(member, mixedView, store.RecordRelatedViewQuery{RecordPageQuery: store.RecordPageQuery{Limit: 1, Cursor: head.NextCursor}})
	assertPage(tail, true, low.ID)
	if tail.NextCursor != "" || !slices.ContainsFunc(tail.OperationColumns, func(column store.RecordRelatedViewColumn) bool { return column.ID == "rank" }) ||
		slices.ContainsFunc(tail.OperationColumns, func(column store.RecordRelatedViewColumn) bool { return column.ID == "secret" }) {
		t.Fatalf("POST disclosed restricted operation capabilities or lost aggregate mapping: %+v", tail)
	}
	withCursor := store.RecordPageQuery{Cursor: head.NextCursor}
	for _, request := range []store.RecordRelatedViewQuery{
		{RecordPageQuery: withCursor, SortColumnID: "rank", SortDirection: "desc"},
		{RecordPageQuery: withCursor, SkipViewDefaults: true},
	} {
		_, err = repo.QueryRecordRelatedView(ctx, member, project.ID, anchor.ID, mixedView, request)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	}
	assertPage(query(member, mixedView, store.RecordRelatedViewQuery{SkipViewDefaults: true}), false, pending.ID, low.ID, high.ID)
	assertPage(query(member, mixedView, store.RecordRelatedViewQuery{SortColumnID: "rank"}), false, pending.ID, low.ID, high.ID)
	assertPage(query(member, hiddenView, store.RecordRelatedViewQuery{}), true)
	adminEmpty := query(admin, hiddenView, store.RecordRelatedViewQuery{})
	if !adminEmpty.DefaultsApplied || len(adminEmpty.Items) != 1 || adminEmpty.Items[0].RecordID != low.ID {
		t.Fatalf("an authorized empty field should satisfy its configured filter: %+v", adminEmpty)
	}

	installation := installLinkTestApplication(t, repo, admin, project, "关联视图默认查询应用", "viewer", []string{store.ApplicationScopeWorkItemsRead})
	app := issueEventTestPrincipal(t, repo, installation, nil)
	assertPage(query(app, mixedView, store.RecordRelatedViewQuery{}), true, high.ID, low.ID)
	assertPage(query(app, hiddenView, store.RecordRelatedViewQuery{}), true)
	form, err := repo.RecordDetailForm(ctx, member, project.ID, anchor.ID)
	must(t, err)
	payload, err := json.Marshal([]any{form, head, tail})
	must(t, err)
	if strings.Contains(string(payload), secretToken) || strings.Contains(string(payload), "defaultOperations") {
		t.Fatalf("runtime layout/page disclosed configured operands: %s", payload)
	}

	draft, err := repo.SpaceDraft(ctx, admin, space.ID)
	must(t, err)
	draft.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations.SortDirection = "asc"
	nextRelease := publishAccessPolicyRelease(t, repo, admin, space.ID, draft)
	_, err = repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, head.ConfigRevision, nextRelease.Revision)
	must(t, err)
	_, err = repo.ReadRecordRelatedView(ctx, member, project.ID, anchor.ID, mixedView, withCursor)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	assertPage(query(member, mixedView, store.RecordRelatedViewQuery{}), true, low.ID, high.ID)
}
