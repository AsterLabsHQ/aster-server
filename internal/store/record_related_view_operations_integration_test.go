package store_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordRelatedViewOperationsOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &relatedViewCapabilityTracer{}
	repo := store.AttachCrossSpaceForTest(newDefinitionTestStore(openProjectModelTestDBWithTracer(t, ctx, trace)))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, relationID, slot = "mapped-view", "local-followup", "peer-followup"
	mapped := func(id, kind string, mappings ...store.ProjectRelatedViewColumnMapping) store.ProjectRelatedViewColumn {
		return store.ProjectRelatedViewColumn{Kind: "field", ID: id, Name: id, FieldKind: kind, Mappings: mappings}
	}
	local := func(source, field string) store.ProjectRelatedViewColumnMapping {
		return store.ProjectRelatedViewColumnMapping{SourceID: source, FieldID: field}
	}
	peer := func(key string) store.ProjectRelatedViewColumnMapping {
		return store.ProjectRelatedViewColumnMapping{SourceID: "cross", FieldKey: key}
	}
	view := store.ProjectDetailRelatedView{ID: viewID, Name: "映射列", Sources: []store.ProjectDetailRelatedViewSource{
		{ID: "first", Name: "首选", RelationID: relationID, Direction: "outbound"},
		{ID: "fallback", Name: "次选", RelationID: relationID, Direction: "outbound"},
		{ID: "cross", Name: "交付", CrossSpaceFieldID: slot},
	}, Columns: []store.ProjectRelatedViewColumn{
		{Kind: "title"}, {Kind: "project"},
		mapped("rank", "number", local("first", "effort-local"), peer("effort-key")),
		mapped("priority", "select", local("first", "early"), local("fallback", "later"), peer("priority-key")),
		mapped("annotation", "text", local("first", "hidden-local"), peer("note-key")),
		mapped("remote-type", "text", peer("remote-type-key")),
		mapped("stages", "multi_select", peer("stages-key")),
		mapped("window", "date_range", peer("window-key")),
	}}
	roles := []store.ProjectRoleDefinition{
		{ID: "pick-reader", Key: "pick-reader", Name: "优先级查看人"},
		{ID: "reviewer", Key: "reviewer", Name: "备注查看人"},
	}
	choices := func(id, key, suffix string) store.ProjectField {
		return store.ProjectField{ID: id, Key: key, Name: id, Kind: "select", Options: []store.Option{
			{ID: "urgent-" + suffix, Label: "加急"}, {ID: "normal-" + suffix, Label: "普通"},
		}}
	}
	sourceConfig := store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "details", CrossSpaceFields: []store.ProjectCrossSpaceFieldDefinition{{ID: slot, Name: "对端", Contexts: []string{"detail"}}}},
			{ID: "delivery", Key: "delivery", Name: "本地交付", RoleIDs: []string{"pick-reader", "reviewer"}, FieldBindings: []store.ProjectFieldBinding{
				{FieldID: "effort-local"}, {FieldID: "early", ReadRoleIDs: []string{"pick-reader"}}, {FieldID: "later"}, {FieldID: "hidden-local", ReadRoleIDs: []string{"reviewer"}},
			}},
		},
		Roles: roles,
		Fields: []store.ProjectField{
			{ID: "effort-local", Key: "local-effort", Name: "投入", Kind: "number"},
			choices("early", "early", "early"), choices("later", "later", "later"),
			{ID: "hidden-local", Key: "hidden-local", Name: "备注", Kind: "text"},
		},
		Relations: []store.Relation{{ID: relationID, Name: "本地交付", ReverseName: "来源", SourceTypeID: "request", TargetTypeID: "delivery"}},
		Forms: []store.ProjectForm{{ID: "details", Key: "details", Name: "需求详情", Context: "detail", TypeID: "request",
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "main", Name: "交付", RelatedViews: []store.ProjectDetailRelatedView{view}}}}}},
	}
	peerConfig := store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "对端交付", RoleIDs: []string{"reviewer"}, FieldBindings: []store.ProjectFieldBinding{
			{FieldID: "effort-peer"}, {FieldID: "priority-peer"}, {FieldID: "note-peer", ReadRoleIDs: []string{"reviewer"}}, {FieldID: "remote-type-peer"},
			{FieldID: "stages-peer"}, {FieldID: "window-peer"},
		}}},
		Roles: roles,
		Fields: []store.ProjectField{
			{ID: "effort-peer", Key: "effort-key", Name: "预计投入", Kind: "number"},
			choices("priority-peer", "priority-key", "peer"),
			{ID: "note-peer", Key: "note-key", Name: "隐藏说明", Kind: "text"},
			{ID: "remote-type-peer", Key: "remote-type-key", Name: "对端分类", Kind: "text"},
			{ID: "stages-peer", Key: "stages-key", Name: "阶段", Kind: "multi_select",
				Options: []store.Option{{ID: "review", Label: "复核"}, {ID: "complete", Label: "完成"}}},
			{ID: "window-peer", Key: "window-key", Name: "计划日期", Kind: "date_range"},
		},
	}
	makeProject := func(name string, config store.ProjectDefinition) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		release := publishDefinitionFixture(t, repo, admin, space.ID, config)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
		must(t, err)
		return project
	}
	source, target := makeProject("需求", sourceConfig), makeProject("交付", peerConfig)
	create := func(project store.Project, kind, title string, data string, memberships ...string) store.Record {
		t.Helper()
		var values map[string]json.RawMessage
		must(t, json.Unmarshal([]byte(data), &values))
		assignments := make(map[string][]string, len(memberships))
		for _, role := range memberships {
			assignments[role] = []string{member.MemberID}
		}
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: kind, Title: title, Values: values, RoleAssignments: assignments,
		}, "")
		must(t, err)
		return item
	}
	anchor := create(source, "request", "锚点", "{}")
	empty := create(source, "delivery", "首个可读单元格为空", `{"effort-local":11,"later":"urgent-later","hidden-local":"内部"}`, "pick-reader")
	early := create(source, "delivery", "优先级来自首选字段", `{"effort-local":2,"early":"urgent-early","later":"urgent-later"}`, "pick-reader", "reviewer")
	fallback := create(source, "delivery", "首选不可读后使用下一来源", `{"effort-local":7,"early":"normal-early","later":"urgent-later"}`)
	for _, item := range []store.Record{empty, early, fallback} {
		_, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), source.ID, store.CreateLinkInput{RelationID: relationID, SourceID: anchor.ID, TargetID: item.ID})
		must(t, err)
	}
	fast := create(target, "delivery", "对端选项以名称匹配", `{"effort-peer":10,"priority-peer":"urgent-peer","remote-type-peer":"甲",
		"stages-peer":["review","complete"],"window-peer":{"startDate":"2025-01-11","endDate":"2025-01-12"}}`)
	normal := create(target, "delivery", "对端普通", `{"effort-peer":5,"priority-peer":"normal-peer","note-peer":"可见","remote-type-peer":"乙",
		"stages-peer":["complete"],"window-peer":{"startDate":"2025-01-02","endDate":"2025-01-10"}}`, "reviewer")
	invitation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "来源", Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "request"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "delivery"},
	})
	must(t, err)
	cross, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), target.SpaceID, invitation.ID, invitation.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "request", FieldID: slot, RelationID: cross.ID}},
	})
	must(t, err)
	for _, item := range []store.Record{fast, normal} {
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(admin), source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: cross.ID, TargetProjectID: target.ID, TargetRecordID: item.ID,
		})
		must(t, err)
	}
	query := func(actor store.Principal, input workitemfixture.RecordRelatedViewQuery) workitemfixture.RecordRelatedViewPage {
		t.Helper()
		page, err := workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(actor), source.ID, anchor.ID, viewID, input)
		must(t, err)
		return page
	}
	bounded, err := workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(member), source.ID, anchor.ID, viewID, store.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(bounded.Items) != 1 || bounded.NextCursor == "" {
		t.Fatalf("expected a bounded first page with continuation: %+v", bounded)
	}
	continued, err := workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(member), source.ID, anchor.ID, viewID,
		store.RecordPageQuery{Limit: 1, Cursor: bounded.NextCursor})
	must(t, err)
	for _, page := range []workitemfixture.RecordRelatedViewPage{bounded, continued} {
		raw, err := json.Marshal(page)
		must(t, err)
		if page.OperationColumns != nil || strings.Contains(string(raw), `"operationColumns":`) {
			t.Fatalf("ordinary page should omit operation capabilities: %s", raw)
		}
	}
	if trace.reads.Load() != 0 {
		t.Fatal("ordinary first page or continuation queried operation capabilities")
	}
	_, err = workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(member), source.ID, anchor.ID, viewID,
		workitemfixture.RecordRelatedViewQuery{RecordPageQuery: store.RecordPageQuery{Limit: 1, Cursor: "invalid"}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	if trace.reads.Load() != 0 {
		t.Fatal("invalid explicit query cursor reached operation discovery")
	}
	all := query(member, workitemfixture.RecordRelatedViewQuery{RecordPageQuery: store.RecordPageQuery{Limit: 1}})
	raw, err := json.Marshal(all)
	must(t, err)
	if len(all.OperationColumns) != 8 || !strings.Contains(string(raw), `"operationColumns":`) || trace.reads.Load() != 1 {
		t.Fatalf("explicit default query must discover capabilities from the whole authorized set: %s", raw)
	}
	input := workitemfixture.RecordRelatedViewQuery{RecordPageQuery: store.RecordPageQuery{Limit: 1}, SortColumnID: "rank"}
	var order []string
	for range 5 {
		page := query(member, input)
		if len(page.Items) != 1 {
			t.Fatalf("unexpected sorted page: %+v", page)
		}
		order = append(order, page.Items[0].RecordID)
		if page.NextCursor == "" {
			break
		}
		input.Cursor = page.NextCursor
	}
	if !slices.Equal(order, []string{early.ID, normal.ID, fallback.ID, fast.ID, empty.ID}) {
		t.Fatalf("sort must use PostgreSQL numeric order before paging: %v", order)
	}
	group := workitemfixture.RecordRelatedViewQuery{RecordPageQuery: store.RecordPageQuery{Limit: 1}, GroupColumnID: "priority", SortColumnID: "rank", SortDirection: "desc",
		Filter: &store.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"加急"`)},
	}
	first := query(member, group)
	if len(first.OperationColumns) != 8 || len(first.Items) != 1 || first.Items[0].RecordID != fast.ID ||
		first.Items[0].GroupKey == nil || *first.Items[0].GroupKey != "加急" || first.Items[0].GroupLabel != "加急" || first.NextCursor == "" {
		t.Fatalf("mapped option labels or filtered page capabilities are wrong: %+v", first)
	}
	cursor, err := base64.RawURLEncoding.DecodeString(first.NextCursor)
	must(t, err)
	if strings.Contains(string(cursor), "加急") {
		t.Fatalf("cursor exposed its logical column value: %s", cursor)
	}
	group.Cursor = first.NextCursor
	second := query(member, group)
	group.Cursor = second.NextCursor
	third := query(member, group)
	if second.Items[0].RecordID != fallback.ID || third.Items[0].RecordID != early.ID || third.NextCursor != "" ||
		!slices.Equal(second.Items[0].SourceIDs, []string{"first", "fallback"}) {
		t.Fatalf("first-readable source resolution or grouped keyset is wrong: %+v %+v", second, third)
	}
	wrongScope := group
	wrongScope.SortDirection = "asc"
	beforeWrongScope := trace.reads.Load()
	_, err = workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(member), source.ID, anchor.ID, viewID, wrongScope)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	if trace.reads.Load() != beforeWrongScope {
		t.Fatal("a cursor from a different operation reached operation discovery")
	}
	unmatched := query(member, workitemfixture.RecordRelatedViewQuery{Filter: &store.RecordQueryFilter{FieldID: "annotation", Operator: "is_empty"}})
	if len(unmatched.Items) != 1 || unmatched.Items[0].RecordID != early.ID {
		t.Fatalf("an unreadable field matched is_empty: %+v", unmatched)
	}
	uncategorized := query(member, workitemfixture.RecordRelatedViewQuery{GroupColumnID: "priority"})
	if last := uncategorized.Items[len(uncategorized.Items)-1]; last.RecordID != empty.ID || last.GroupKey != nil || last.GroupLabel != "" {
		t.Fatalf("an authorized empty first mapping incorrectly fell back or formed a group: %+v", last)
	}
	stages := query(member, workitemfixture.RecordRelatedViewQuery{GroupColumnID: "stages",
		Filter: &store.RecordQueryFilter{FieldID: "stages", Operator: "contains", Value: json.RawMessage(`"复核"`)}})
	if len(stages.Items) != 1 || stages.Items[0].RecordID != fast.ID || stages.Items[0].GroupKey == nil || stages.Items[0].GroupLabel != "复核、完成" {
		t.Fatalf("multi-select operations did not use the normalized label sequence: %+v", stages)
	}
	windows := query(member, workitemfixture.RecordRelatedViewQuery{GroupColumnID: "window"})
	if len(windows.Items) != 5 || windows.Items[0].RecordID != normal.ID || windows.Items[1].RecordID != fast.ID ||
		windows.Items[0].GroupKey == nil || *windows.Items[0].GroupKey != "2025-01-02/2025-01-10" {
		t.Fatalf("date range operation order or group key is wrong: %+v", windows)
	}

	const scope = store.ApplicationScopeWorkItemsRead
	credential := installLinkTestApplication(t, repo, admin, source, "逻辑列读取应用", "viewer", []string{scope})
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, target.ID, "viewer")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, credential, []string{scope})
	application := query(app, workitemfixture.RecordRelatedViewQuery{SortColumnID: "rank"})
	if slices.ContainsFunc(application.OperationColumns, func(column workitemfixture.RecordRelatedViewColumn) bool { return column.ID == "annotation" }) ||
		len(application.Items) != len(order) {
		t.Fatalf("application could access protected column capabilities or lost fixtures: %+v", application)
	}
	_, err = workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(app), source.ID, anchor.ID, viewID,
		workitemfixture.RecordRelatedViewQuery{Filter: &store.RecordQueryFilter{FieldID: "annotation", Operator: "is_empty"}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_related_view_column")
	appQuery := workitemfixture.RecordRelatedViewQuery{RecordPageQuery: store.RecordPageQuery{Limit: 1}, GroupColumnID: "remote-type"}
	appPage := query(app, appQuery)
	if appPage.NextCursor == "" || appPage.Items[0].GroupKey == nil || !reflect.DeepEqual(appPage.Items[0].SourceIDs, []string{"cross"}) {
		t.Fatalf("application did not use authorized cross-space mapped group: %+v", appPage)
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, target.ID))
	appQuery.Cursor = appPage.NextCursor
	beforeRevoked := trace.reads.Load()
	_, err = workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(app), source.ID, anchor.ID, viewID, appQuery)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	if trace.reads.Load() != beforeRevoked {
		t.Fatal("stale query cursor reached discovery after its peer project grant was revoked")
	}
	withoutLinks := create(source, "request", "暂无关联", "{}")
	emptyView, err := workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(member), source.ID, withoutLinks.ID, viewID, workitemfixture.RecordRelatedViewQuery{})
	must(t, err)
	if len(emptyView.Items) != 0 || len(emptyView.OperationColumns) != 2 || emptyView.OperationColumns[0].ID != "title" {
		t.Fatalf("explicit query without linked items should still advertise built-in columns: %+v", emptyView)
	}
}

type relatedViewCapabilityTracer struct {
	reads atomic.Int32
}

func (trace *relatedViewCapabilityTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "SELECT wanted.column_id FROM (SELECT DISTINCT column_id FROM column_mappings)") {
		trace.reads.Add(1)
	}
	return ctx
}

func (*relatedViewCapabilityTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}
