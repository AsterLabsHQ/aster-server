package server_test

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

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordRelatedViewOperationsOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &relatedViewCapabilityTracer{}
	repo := projectfixture.New(pgfixture.OpenWithTracer(t, ctx, trace))
	crossSpace := repo.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, relationID, slot = "mapped-view", "local-followup", "peer-followup"
	mapped := func(id, kind string, mappings ...configmodel.ProjectRelatedViewColumnMapping) configmodel.ProjectRelatedViewColumn {
		return configmodel.ProjectRelatedViewColumn{Kind: "field", ID: id, Name: id, FieldKind: kind, Mappings: mappings}
	}
	local := func(source, field string) configmodel.ProjectRelatedViewColumnMapping {
		return configmodel.ProjectRelatedViewColumnMapping{SourceID: source, FieldID: field}
	}
	peer := func(key string) configmodel.ProjectRelatedViewColumnMapping {
		return configmodel.ProjectRelatedViewColumnMapping{SourceID: "cross", FieldKey: key}
	}
	view := configmodel.ProjectDetailRelatedView{ID: viewID, Name: "映射列", Sources: []configmodel.ProjectDetailRelatedViewSource{
		{ID: "first", Name: "首选", RelationID: relationID, Direction: "outbound"},
		{ID: "fallback", Name: "次选", RelationID: relationID, Direction: "outbound"},
		{ID: "cross", Name: "交付", CrossSpaceFieldID: slot},
	}, Columns: []configmodel.ProjectRelatedViewColumn{
		{Kind: "title"}, {Kind: "project"},
		mapped("rank", "number", local("first", "effort-local"), peer("effort-key")),
		mapped("priority", "select", local("first", "early"), local("fallback", "later"), peer("priority-key")),
		mapped("annotation", "text", local("first", "hidden-local"), peer("note-key")),
		mapped("remote-type", "text", peer("remote-type-key")),
		mapped("stages", "multi_select", peer("stages-key")),
		mapped("window", "date_range", peer("window-key")),
	}}
	roles := []configmodel.ProjectRoleDefinition{
		{ID: "pick-reader", Key: "pick-reader", Name: "优先级查看人"},
		{ID: "reviewer", Key: "reviewer", Name: "备注查看人"},
	}
	choices := func(id, key, suffix string) configmodel.ProjectField {
		return configmodel.ProjectField{ID: id, Key: key, Name: id, Kind: "select", Options: []configmodel.Option{
			{ID: "urgent-" + suffix, Label: "加急"}, {ID: "normal-" + suffix, Label: "普通"},
		}}
	}
	sourceConfig := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "details", CrossSpaceFields: []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: slot, Name: "对端", Contexts: []string{"detail"}}}},
			{ID: "delivery", Key: "delivery", Name: "本地交付", RoleIDs: []string{"pick-reader", "reviewer"}, FieldBindings: []configmodel.ProjectFieldBinding{
				{FieldID: "effort-local"}, {FieldID: "early", ReadRoleIDs: []string{"pick-reader"}}, {FieldID: "later"}, {FieldID: "hidden-local", ReadRoleIDs: []string{"reviewer"}},
			}},
		},
		Roles: roles,
		Fields: []configmodel.ProjectField{
			{ID: "effort-local", Key: "local-effort", Name: "投入", Kind: "number"},
			choices("early", "early", "early"), choices("later", "later", "later"),
			{ID: "hidden-local", Key: "hidden-local", Name: "备注", Kind: "text"},
		},
		Relations: []configmodel.Relation{{ID: relationID, Name: "本地交付", ReverseName: "来源", SourceTypeID: "request", TargetTypeID: "delivery"}},
		Forms: []configmodel.ProjectForm{{ID: "details", Key: "details", Name: "需求详情", Context: "detail", TypeID: "request",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "main", Name: "交付", RelatedViews: []configmodel.ProjectDetailRelatedView{view}}}}}},
	}
	peerConfig := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "对端交付", RoleIDs: []string{"reviewer"}, FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "effort-peer"}, {FieldID: "priority-peer"}, {FieldID: "note-peer", ReadRoleIDs: []string{"reviewer"}}, {FieldID: "remote-type-peer"},
			{FieldID: "stages-peer"}, {FieldID: "window-peer"},
		}}},
		Roles: roles,
		Fields: []configmodel.ProjectField{
			{ID: "effort-peer", Key: "effort-key", Name: "预计投入", Kind: "number"},
			choices("priority-peer", "priority-key", "peer"),
			{ID: "note-peer", Key: "note-key", Name: "隐藏说明", Kind: "text"},
			{ID: "remote-type-peer", Key: "remote-type-key", Name: "对端分类", Kind: "text"},
			{ID: "stages-peer", Key: "stages-key", Name: "阶段", Kind: "multi_select",
				Options: []configmodel.Option{{ID: "review", Label: "复核"}, {ID: "complete", Label: "完成"}}},
			{ID: "window-peer", Key: "window-key", Name: "计划日期", Kind: "date_range"},
		},
	}
	makeProject := func(name string, config configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
		must(t, err)
		return project
	}
	source, target := makeProject("需求", sourceConfig), makeProject("交付", peerConfig)
	create := func(project definitionmodel.Project, kind, title string, data string, memberships ...string) workitemmodel.Record {
		t.Helper()
		var values map[string]json.RawMessage
		must(t, json.Unmarshal([]byte(data), &values))
		assignments := make(map[string][]string, len(memberships))
		for _, role := range memberships {
			assignments[role] = []string{member.MemberID}
		}
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: title, Values: values, RoleAssignments: assignments,
		}, "")
		must(t, err)
		return item
	}
	anchor := create(source, "request", "锚点", "{}")
	// The default page is newest first. Keep the cross-space-only columns
	// beyond the first page of the limit=1 capability probe (infra #22).
	fast := create(target, "delivery", "对端选项以名称匹配", `{"effort-peer":10,"priority-peer":"urgent-peer","remote-type-peer":"甲",
		"stages-peer":["review","complete"],"window-peer":{"startDate":"2025-01-11","endDate":"2025-01-12"}}`)
	normal := create(target, "delivery", "对端普通", `{"effort-peer":5,"priority-peer":"normal-peer","note-peer":"可见","remote-type-peer":"乙",
		"stages-peer":["complete"],"window-peer":{"startDate":"2025-01-02","endDate":"2025-01-10"}}`, "reviewer")
	empty := create(source, "delivery", "首个可读单元格为空", `{"effort-local":11,"later":"urgent-later","hidden-local":"内部"}`, "pick-reader")
	early := create(source, "delivery", "优先级来自首选字段", `{"effort-local":2,"early":"urgent-early","later":"urgent-later"}`, "pick-reader", "reviewer")
	fallback := create(source, "delivery", "首选不可读后使用下一来源", `{"effort-local":7,"early":"normal-early","later":"urgent-later"}`)
	for _, item := range []workitemmodel.Record{empty, early, fallback} {
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), source.ID, workitemmodel.CreateLinkInput{RelationID: relationID, SourceID: anchor.ID, TargetID: item.ID})
		must(t, err)
	}
	invitation, err := crossSpace.CreateCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "来源", Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "request"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "delivery"},
	})
	must(t, err)
	cross, err := crossSpace.AcceptCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), target.SpaceID, invitation.ID, invitation.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, notificationCrossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "request", FieldID: slot, RelationID: cross.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
	})
	must(t, err)
	for _, item := range []workitemmodel.Record{fast, normal} {
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, notificationCrossSpaceActor(admin), source.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: cross.ID, TargetProjectID: target.ID, TargetRecordID: item.ID,
		})
		must(t, err)
	}
	query := func(actor testworld.Actor, input workitemfixture.RecordRelatedViewQuery) workitemfixture.RecordRelatedViewPage {
		t.Helper()
		page, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, actor), source.ID, anchor.ID, viewID, input)
		must(t, err)
		return page
	}
	bounded, err := repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, member), source.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(bounded.Items) != 1 || bounded.NextCursor == "" {
		t.Fatalf("expected a bounded first page with continuation: %+v", bounded)
	}
	continued, err := repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, member), source.ID, anchor.ID, viewID,
		workitemmodel.RecordPageQuery{Limit: 1, Cursor: bounded.NextCursor})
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
	_, err = repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, member), source.ID, anchor.ID, viewID,
		workitemfixture.RecordRelatedViewQuery{RecordPageQuery: workitemmodel.RecordPageQuery{Limit: 1, Cursor: "invalid"}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	if trace.reads.Load() != 0 {
		t.Fatal("invalid explicit query cursor reached operation discovery")
	}
	probe := func(actor testworld.Actor) workitemfixture.RecordRelatedViewPage {
		t.Helper()
		reads, materialized := trace.reads.Load(), trace.materialized.Load()
		page := query(actor, workitemfixture.RecordRelatedViewQuery{RecordPageQuery: workitemmodel.RecordPageQuery{Limit: 1}})
		if trace.reads.Load()-reads != 1 || trace.materialized.Load()-materialized != 1 {
			t.Fatal("capability discovery must issue one query with materialized candidates")
		}
		remote := func(column workitemfixture.RecordRelatedViewColumn) bool { return column.ID == "remote-type" }
		if len(page.Items) != 1 || page.Items[0].ProjectID != source.ID || page.NextCursor == "" ||
			slices.ContainsFunc(page.Columns, remote) || !slices.ContainsFunc(page.OperationColumns, remote) {
			t.Fatalf("local page must advertise off-page cross-space operations without projecting their cells: %+v", page)
		}
		return page
	}
	all := probe(member)
	raw, err := json.Marshal(all)
	must(t, err)
	if len(all.OperationColumns) != 8 || !strings.Contains(string(raw), `"operationColumns":`) {
		t.Fatalf("explicit default query must discover capabilities from the whole authorized set: %s", raw)
	}
	input := workitemfixture.RecordRelatedViewQuery{RecordPageQuery: workitemmodel.RecordPageQuery{Limit: 1}, SortColumnID: "rank"}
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
	group := workitemfixture.RecordRelatedViewQuery{RecordPageQuery: workitemmodel.RecordPageQuery{Limit: 1}, GroupColumnID: "priority", SortColumnID: "rank", SortDirection: "desc",
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"加急"`)},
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
	_, err = repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, member), source.ID, anchor.ID, viewID, wrongScope)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	if trace.reads.Load() != beforeWrongScope {
		t.Fatal("a cursor from a different operation reached operation discovery")
	}
	unmatched := query(member, workitemfixture.RecordRelatedViewQuery{Filter: &viewsmodel.RecordQueryFilter{FieldID: "annotation", Operator: "is_empty"}})
	if len(unmatched.Items) != 1 || unmatched.Items[0].RecordID != early.ID {
		t.Fatalf("an unreadable field matched is_empty: %+v", unmatched)
	}
	uncategorized := query(member, workitemfixture.RecordRelatedViewQuery{GroupColumnID: "priority"})
	if last := uncategorized.Items[len(uncategorized.Items)-1]; last.RecordID != empty.ID || last.GroupKey != nil || last.GroupLabel != "" {
		t.Fatalf("an authorized empty first mapping incorrectly fell back or formed a group: %+v", last)
	}
	stages := query(member, workitemfixture.RecordRelatedViewQuery{GroupColumnID: "stages",
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "stages", Operator: "contains", Value: json.RawMessage(`"复核"`)}})
	if len(stages.Items) != 1 || stages.Items[0].RecordID != fast.ID || stages.Items[0].GroupKey == nil || stages.Items[0].GroupLabel != "复核、完成" {
		t.Fatalf("multi-select operations did not use the normalized label sequence: %+v", stages)
	}
	windows := query(member, workitemfixture.RecordRelatedViewQuery{GroupColumnID: "window"})
	if len(windows.Items) != 5 || windows.Items[0].RecordID != normal.ID || windows.Items[1].RecordID != fast.ID ||
		windows.Items[0].GroupKey == nil || *windows.Items[0].GroupKey != "2025-01-02/2025-01-10" {
		t.Fatalf("date range operation order or group key is wrong: %+v", windows)
	}

	const scope = openplatformbiz.ApplicationScopeWorkItemsRead
	credential := installViewFixtureApp(t, repo, admin, source, "逻辑列读取应用", "viewer", []string{scope})
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, target.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	app := issueViewFixtureApp(t, repo, credential, []string{scope})
	probe(app)
	application := query(app, workitemfixture.RecordRelatedViewQuery{SortColumnID: "rank"})
	if slices.ContainsFunc(application.OperationColumns, func(column workitemfixture.RecordRelatedViewColumn) bool { return column.ID == "annotation" }) ||
		len(application.Items) != len(order) {
		t.Fatalf("application could access protected column capabilities or lost fixtures: %+v", application)
	}
	_, err = repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, app), source.ID, anchor.ID, viewID,
		workitemfixture.RecordRelatedViewQuery{Filter: &viewsmodel.RecordQueryFilter{FieldID: "annotation", Operator: "is_empty"}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_related_view_column")
	appQuery := workitemfixture.RecordRelatedViewQuery{RecordPageQuery: workitemmodel.RecordPageQuery{Limit: 1}, GroupColumnID: "remote-type"}
	appPage := query(app, appQuery)
	if appPage.NextCursor == "" || appPage.Items[0].GroupKey == nil || !reflect.DeepEqual(appPage.Items[0].SourceIDs, []string{"cross"}) {
		t.Fatalf("application did not use authorized cross-space mapped group: %+v", appPage)
	}
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, target.ID))
	appQuery.Cursor = appPage.NextCursor
	beforeRevoked := trace.reads.Load()
	_, err = repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, app), source.ID, anchor.ID, viewID, appQuery)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	if trace.reads.Load() != beforeRevoked {
		t.Fatal("stale query cursor reached discovery after its peer project grant was revoked")
	}
	withoutLinks := create(source, "request", "暂无关联", "{}")
	emptyView, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, member), source.ID, withoutLinks.ID, viewID, workitemfixture.RecordRelatedViewQuery{})
	must(t, err)
	if len(emptyView.Items) != 0 || len(emptyView.OperationColumns) != 2 || emptyView.OperationColumns[0].ID != "title" {
		t.Fatalf("explicit query without linked items should still advertise built-in columns: %+v", emptyView)
	}
}

type relatedViewCapabilityTracer struct {
	reads        atomic.Int32
	materialized atomic.Int32
}

func (trace *relatedViewCapabilityTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "SELECT wanted.column_id FROM (SELECT DISTINCT column_id FROM column_mappings)") {
		trace.reads.Add(1)
		if strings.Contains(query.SQL, "candidate_links AS MATERIALIZED (") {
			trace.materialized.Add(1)
		}
	}
	return ctx
}

func (*relatedViewCapabilityTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}
