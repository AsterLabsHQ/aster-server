package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordFormulaQueryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "公式查询空间")
	must(t, err)
	definition := viewFixtureRollupDefinition()
	addField := func(field configmodel.ProjectField) {
		definition.Fields = append(definition.Fields, field)
		definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: field.ID})
	}
	addFormula := func(id, kind string, expression configmodel.FormulaExpression) {
		addField(configmodel.ProjectField{ID: id, Key: id, Name: id, Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: kind, Expression: expression}})
	}
	addFormula("score", "number", configmodel.FormulaExpression{Op: "rollup", RollupID: "direct-amount"})
	addField(configmodel.ProjectField{ID: "public-score", Key: "public-score", Name: "公开视图排序基数", Kind: "number"})
	addFormula("saved-score", "number", configmodel.FormulaExpression{Op: "field", FieldID: "public-score"})
	for _, field := range []configmodel.ProjectField{
		{ID: "marker", Key: "marker", Name: "查询标记", Kind: "text"},
		{ID: "enabled", Key: "enabled", Name: "已启用", Kind: "boolean"},
		{ID: "target-date", Key: "target-date", Name: "目标日期", Kind: "date"},
		{ID: "sealed", Key: "sealed", Name: "受限事项", Kind: "boolean"},
	} {
		addField(field)
		if field.ID != "sealed" {
			addFormula("formula-"+field.ID, field.Kind, configmodel.FormulaExpression{Op: "field", FieldID: field.ID})
		}
	}
	definition.Types[0].VisibilityRules = []configmodel.WorkItemVisibilityRule{{
		ID: "sealed-participants", Name: "受限事项仅参与者可见", Match: "all", Participants: true,
		Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "sealed", Operator: "equals", Value: json.RawMessage("true")}},
	}}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, definition)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "公式筛选和排序验收", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "editor")
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	portfolio := func(title string, values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		return create(workitemmodel.CreateWorkItemInput{TypeID: "portfolio", Title: title, Values: values})
	}
	linkAmount := func(root workitemmodel.Record, amount string, readable bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "work", Title: "关联金额：" + root.Title,
			Values: map[string]json.RawMessage{"amount": json.RawMessage(amount)}}
		if readable {
			input.RoleAssignments = map[string][]string{"finance": {reader.MemberID}}
		}
		work := create(input)
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{
			RelationID: "portfolio-work", SourceID: root.ID, TargetID: work.ID,
		})
		must(t, err)
		return work
	}
	low := portfolio("精确金额较低", map[string]json.RawMessage{
		"marker": json.RawMessage(`"zeta"`), "enabled": json.RawMessage("true"), "target-date": json.RawMessage(`"2026-10-01"`),
		"public-score": json.RawMessage("9007199254740993.11"),
	})
	high := portfolio("精确金额较高", map[string]json.RawMessage{
		"marker": json.RawMessage(`"alpha"`), "enabled": json.RawMessage("false"), "target-date": json.RawMessage(`"2026-02-01"`),
		"public-score": json.RawMessage("9007199254740993.12"),
	})
	tie := portfolio("金额相同", map[string]json.RawMessage{"public-score": json.RawMessage("9007199254740993.12")})
	empty := portfolio("没有关联金额", nil)
	withheld := portfolio("关联金额不可读", map[string]json.RawMessage{"marker": json.RawMessage(`"chosen"`)})
	hidden := portfolio("受限根记录", map[string]json.RawMessage{"sealed": json.RawMessage("true")})
	archived := portfolio("已归档根记录", nil)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	lowAmount := linkAmount(low, "9007199254740993.11", true)
	linkAmount(high, "9007199254740993.12", true)
	tieAmount := linkAmount(tie, "9007199254740993.12", true)
	linkAmount(withheld, "7", false)
	linkAmount(hidden, "1", true)

	ids := func(page workitemquery.RecordQueryPage) []string {
		result := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			result = append(result, item.ID)
		}
		return result
	}
	checkPage := func(page workitemquery.RecordQueryPage, expected ...string) {
		t.Helper()
		if got := ids(page); !slices.Equal(got, expected) {
			t.Fatalf("record query IDs = %v, want %v", got, expected)
		}
	}
	query := func(actor testworld.Actor, input workitemquery.RecordQueryInput) workitemquery.RecordQueryPage {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
		must(t, err)
		return page
	}
	leaf := func(field, operator, value string) *viewsmodel.RecordQueryFilter {
		filter := &viewsmodel.RecordQueryFilter{FieldID: field, Operator: operator}
		if value != "" {
			filter.Value = json.RawMessage(value)
		}
		return filter
	}
	scoreOnly := []string{"score"}
	noFields := []string{}
	rootQuery := workitemquery.RecordQueryInput{TypeIDs: []string{"portfolio"}, FieldIDs: &scoreOnly}
	scoreAsc := &viewsmodel.RecordFormulaSort{FieldID: "score", Direction: "asc"}
	filter := func(actor testworld.Actor, criteria *viewsmodel.RecordQueryFilter) workitemquery.RecordQueryPage {
		t.Helper()
		input := rootQuery
		input.Filter, input.FormulaSort = criteria, scoreAsc
		return query(actor, input)
	}
	sameAmount := []string{high.ID, tie.ID}
	slices.Sort(sameAmount)
	missingAmount := []string{empty.ID, withheld.ID}
	slices.Sort(missingAmount)
	ascending := append(append([]string{low.ID}, sameAmount...), missingAmount...)
	descending := append(append(slices.Clone(sameAmount), low.ID), missingAmount...)
	checkPage(filter(reader, leaf("score", "lt", "9007199254740993.12")), low.ID)
	checkPage(filter(reader, leaf("score", "eq", "9007199254740993.1200")), sameAmount...)
	checkPage(filter(reader, leaf("score", "is_empty", "")), empty.ID)
	checkPage(filter(reader, leaf("score", "is_set", "")), ascending[:3]...)
	checkPage(filter(reader, leaf("score", "ne", "9007199254740993.11")), sameAmount...)
	ordinary := leaf("marker", "contains", `"chosen"`)
	scoreLow := leaf("score", "lt", "9007199254740993.12")
	checkPage(filter(reader, &viewsmodel.RecordQueryFilter{Any: []viewsmodel.RecordQueryFilter{*ordinary, *scoreLow}}), low.ID, withheld.ID)
	checkPage(filter(reader, &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{*ordinary, *scoreLow}}))

	sorted := rootQuery
	sorted.FormulaSort = scoreAsc
	page := query(reader, sorted)
	checkPage(page, ascending...)
	for index, item := range page.Items {
		var want string
		switch index {
		case 0:
			want = `"9007199254740993.11"`
		case 1, 2:
			want = `"9007199254740993.12"`
		}
		if len(item.Values) > 1 || string(item.Values["score"]) != want {
			t.Fatalf("query values did not preserve exact scores and field projection for %s: %v", item.ID, item.Values)
		}
	}
	sorted.FormulaSort = &viewsmodel.RecordFormulaSort{FieldID: "score", Direction: "desc"}
	checkPage(query(reader, sorted), descending...)
	sorted.FieldIDs = &noFields
	for _, item := range query(reader, sorted).Items {
		if len(item.Values) != 0 {
			t.Fatalf("internal formula sort evaluation populated unrequested field values for %s: %v", item.ID, item.Values)
		}
	}
	for _, field := range []string{"formula-marker", "formula-enabled", "formula-target-date"} {
		sorted.FormulaSort = &viewsmodel.RecordFormulaSort{FieldID: field, Direction: "asc"}
		page := query(reader, sorted)
		if len(page.Items) != len(ascending) || page.Items[0].ID != high.ID {
			t.Fatalf("sort %s did not use the formula result kind or place missing values last: %v", field, ids(page))
		}
	}
	checkPage(filter(reader, leaf("formula-marker", "contains", `"zet"`)), low.ID)
	checkPage(filter(reader, leaf("formula-enabled", "eq", "false")), high.ID)
	checkPage(filter(reader, leaf("formula-target-date", "lt", `"2026-03-01"`)), high.ID)

	sorted = rootQuery
	sorted.FormulaSort = scoreAsc
	sorted.Sort = "created_desc"
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, sorted)
	if err == nil {
		t.Fatal("explicit ordinary and formula sorts were both accepted")
	}
	export, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, workitemquery.RecordExportInput{
		Query:   &workitemquery.RecordQueryInput{TypeIDs: rootQuery.TypeIDs, FormulaSort: scoreAsc},
		Columns: []string{"__id", "score"},
	})
	must(t, err)
	rows, err := csv.NewReader(strings.NewReader(string(export.CSV))).ReadAll()
	must(t, err)
	wantRows := [][]string{{"工作项 ID", "score"}, {low.ID, "9007199254740993.11"},
		{sameAmount[0], "9007199254740993.12"}, {sameAmount[1], "9007199254740993.12"},
		{missingAmount[0], ""}, {missingAmount[1], ""}}
	if export.Count != len(ascending) || !reflect.DeepEqual(rows, wantRows) {
		t.Fatalf("formula CSV did not follow filtered query projection and order: %v, want %v", rows, wantRows)
	}

	paged := rootQuery
	paged.FormulaSort, paged.Limit = scoreAsc, 1
	first := query(reader, paged)
	checkPage(first, low.ID)
	if first.NextCursor == "" {
		t.Fatal("first formula result page has no continuation")
	}
	rawCursor, err := base64.RawURLEncoding.DecodeString(first.NextCursor)
	must(t, err)
	if bytes.Contains(rawCursor, []byte("9007199254740993")) {
		t.Fatalf("formula cursor contains operand values: %s", rawCursor)
	}
	paged.Cursor = first.NextCursor
	checkPage(query(reader, paged), sameAmount[0])
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, admin), project.ID, paged)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	changedQuery := paged
	changedQuery.Filter = leaf("score", "is_set", "")
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, changedQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	sibling, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "公式查询游标隔离", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), sibling.ID, reader.MemberID, "editor")
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), sibling.ID, paged)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	viewInput := viewsmodel.ViewInput{Name: "公式查询共享视图", TypeID: "portfolio", Mode: "list", Visibility: "shared",
		Filter: leaf("saved-score", "gte", "9007199254740993.11"), FormulaSort: &viewsmodel.RecordFormulaSort{FieldID: "saved-score", Direction: "asc"}}
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewInput)
	must(t, err)
	saved := workitemquery.RecordQueryInput{ViewID: view.ID, FieldIDs: &scoreOnly}
	checkPage(query(reader, saved), ascending[:3]...)
	narrowed := saved
	narrowed.Filter = leaf("score", "lt", "9007199254740993.12")
	checkPage(query(reader, narrowed), low.ID)
	narrowed.Filter = ordinary
	checkPage(query(reader, narrowed))
	narrowed = saved
	narrowed.TypeIDs = []string{"work"}
	checkPage(query(reader, narrowed))
	override := saved
	override.Sort = "created_desc"
	checkPage(query(reader, override), tie.ID, high.ID, low.ID)
	override.Sort, override.FormulaSort = "", &viewsmodel.RecordFormulaSort{FieldID: "score", Direction: "desc"}
	checkPage(query(reader, override), descending[:3]...)
	savedExport, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, workitemquery.RecordExportInput{
		Query: &workitemquery.RecordQueryInput{ViewID: view.ID}, Columns: []string{"__id", "score"},
	})
	must(t, err)
	savedRows, err := csv.NewReader(strings.NewReader(string(savedExport.CSV))).ReadAll()
	must(t, err)
	if !reflect.DeepEqual(savedRows, wantRows[:4]) {
		t.Fatalf("saved filter and sort were not applied to export: %v", savedRows)
	}
	viewPage := paged
	viewPage.ViewID = view.ID
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, viewPage)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	viewPage.Cursor = ""
	viewPage.Cursor = query(reader, viewPage).NextCursor
	if viewPage.Cursor == "" {
		t.Fatal("formula view query has no continuation")
	}
	viewInput.Name = "已更新的公式查询视图"
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: viewInput, Revision: view.SettingsRevision})
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, viewPage)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, lowAmount.ID, workitemtx.UpdateRecordTxInput{
		Revision: lowAmount.Revision, Values: map[string]json.RawMessage{"amount": json.RawMessage("9007199254740993.13")},
	})
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, paged)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	paged.Cursor = ""
	fresh := query(reader, paged)
	checkPage(fresh, sameAmount[0])
	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	staleConfig := paged
	staleConfig.Cursor = fresh.NextCursor
	if staleConfig.Cursor == "" {
		t.Fatal("formula query has no continuation to verify config revision")
	}
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, staleConfig)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")

	app := issueViewFixtureApp(t, repo, installViewFixtureApp(t, repo, admin, project, "公式查询应用", "viewer",
		[]string{openplatformbiz.ApplicationScopeWorkItemsRead}), nil)
	checkPage(filter(app, leaf("score", "is_set", "")))
	checkPage(filter(app, leaf("score", "is_empty", "")), empty.ID)

	filtered := rootQuery
	filtered.Limit, filtered.Filter = 1, leaf("score", "is_set", "")
	filtered.Cursor = query(reader, filtered).NextCursor
	if filtered.Cursor == "" {
		t.Fatal("formula-only filter has no continuation")
	}
	must(t, repo.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{
		RelationID: "portfolio-work", SourceID: tie.ID, TargetID: tieAmount.ID,
	}))
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, filtered)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")

	// Clone valid scoped candidates without adding relationship or history rows.
	_, err = db.ExecContext(ctx, `INSERT INTO records
		(tenant_id,project_id,id,type_id,title,status,attributes,config_revision,flow_key,created_by_member_id)
		SELECT source.tenant_id,source.project_id,('019232bc-0080-7000-8004-' || lpad(to_hex(n), 12, '0'))::uuid,source.type_id,source.title,
			source.status,source.attributes,source.config_revision,source.flow_key,source.created_by_member_id
		FROM records source CROSS JOIN generate_series(1,2000) n
		WHERE (source.tenant_id,source.project_id,source.id)=($1,$2,$3)`, admin.TenantID, project.ID, empty.ID)
	must(t, err)
	paged.Limit = 2
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, paged)
	requireDomainError(t, err, http.StatusBadRequest, "formula_query_limit")
	paged.Filter = &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{
		*leaf("marker", "eq", `"alpha"`), *leaf("score", "is_set", ""),
	}}
	checkPage(query(reader, paged), high.ID)
}
