package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordWindowsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "窗口与分组")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[1].Visibility = "participants"
	options := []configmodel.Option{{ID: "web", Label: "网页"}, {ID: "api", Label: "接口"}}
	for _, field := range []configmodel.ProjectField{
		{ID: "owner", Key: "owner", Name: "负责人", Kind: "member"},
		{ID: "squad", Key: "squad", Name: "小组", Kind: "multi_member"},
		{ID: "areas", Key: "areas", Name: "模块", Kind: "multi_select", Options: options},
		{ID: "ready", Key: "ready", Name: "就绪", Kind: "boolean"},
		{ID: "score", Key: "score", Name: "估分", Kind: "number"},
		{ID: "labels", Key: "labels", Name: "标签", Kind: "tags"},
		{ID: "level", Key: "level", Name: "受限等级", Kind: "select", Options: options},
		{ID: "doubled", Key: "doubled", Name: "公式估分", Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "field", FieldID: "score"}}},
	} {
		draft.Fields = append(draft.Fields, field)
		binding := configmodel.ProjectFieldBinding{FieldID: field.ID}
		if field.ID == "level" {
			binding.ReadRoleIDs = []string{"qa"}
		}
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, binding)
	}
	audit := draft.Workflows[0]
	audit.ID, audit.Key, audit.Statuses = "audit-flow", "audit-flow", slices.Clone(audit.Statuses)
	audit.Statuses[0].Name = "内部核查"
	draft.Workflows = append(draft.Workflows, audit)
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{ID: "audit", Key: "audit", Name: "核查", Visibility: "participants",
		WorkflowIDs: []string{audit.ID}, DefaultWorkflowID: audit.ID})
	release := publishViewFixtureTemplate(t, world, admin, space.ID, draft)
	project, err := createViewFixtureProjectFromTemplate(ctx, world, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "窗口与分组", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	names, ids := make(map[string]string), make(map[string]string)
	create := func(kind, name string, values map[string]any) {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: name, Values: make(map[string]json.RawMessage)}
		for id, value := range values {
			raw, err := json.Marshal(value)
			must(t, err)
			input.Values[id] = raw
		}
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		names[record.ID], ids[name] = name, record.ID
	}
	create("bug", "a", map[string]any{"priority": "urgent", "owner": editor.MemberID, "squad": []string{editor.MemberID, admin.MemberID},
		"areas": []string{"api", "web"}, "ready": true, "score": 1, "level": "web", "labels": []string{"登录", "API"}})
	create("bug", "b", map[string]any{"priority": "normal", "owner": admin.MemberID, "areas": []string{"api"}, "ready": false, "score": 2, "labels": []string{"API"}})
	create("bug", "c", map[string]any{"priority": "normal", "score": 3, "labels": []string{"api 网关"}})
	create("bug", "d", map[string]any{"priority": "normal", "ready": true, "score": 4})
	create("bug", "e", map[string]any{"priority": "urgent"})
	create("requirement", "f", nil)
	_, err = db.ExecContext(ctx, `UPDATE records SET status='closed' WHERE (tenant_id,project_id)=($1,$2) AND id = ANY($3::uuid[])`,
		admin.TenantID, project.ID, []string{ids["a"], ids["b"]})
	must(t, err)
	_, err = db.ExecContext(ctx, `DELETE FROM record_assignees WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id)
		VALUES ($1,$2,$3,$5),($1,$2,$3,$6),($1,$2,$4,$5)`, admin.TenantID, project.ID, ids["a"], ids["b"], admin.MemberID, editor.MemberID)
	must(t, err)

	bugs := []string{"bug"}
	query := func(actor testworld.Actor, input workitemquery.RecordQueryInput) (string, workitemquery.RecordQueryPage) {
		t.Helper()
		page, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
		must(t, err)
		var order strings.Builder
		for _, item := range page.Items {
			order.WriteString(names[item.ID])
		}
		return order.String(), page
	}
	// Rows of one import share their creation time, and titles can be equal or
	// differ only after the characters that a field sort compares.
	long := strings.Repeat("长", 130)
	_, err = db.ExecContext(ctx, `UPDATE records SET title=CASE id WHEN $3 THEN '同名' WHEN $4 THEN '同名' WHEN $5 THEN $6::text||'乙' WHEN $7 THEN $6::text||'甲' ELSE title END,
		created_at='2026-01-01' WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID, ids["a"], ids["b"], ids["c"], long, ids["d"])
	must(t, err)
	positive := &viewsmodel.RecordQueryFilter{FieldID: "doubled", Operator: "gte", Value: json.RawMessage("2")}
	open := viewsmodel.RecordQueryFilter{Property: "status", Operator: "none_of", Value: json.RawMessage(`["closed"]`)}
	shut := viewsmodel.RecordQueryFilter{Property: "status", Operator: "eq", Value: json.RawMessage(`"closed"`)}
	high := viewsmodel.RecordQueryFilter{FieldID: "doubled", Operator: "gte", Value: json.RawMessage("3")}
	for name, test := range map[string]struct {
		actor testworld.Actor
		input workitemquery.RecordQueryInput
		want  string
	}{
		"status":             {editor, workitemquery.RecordQueryInput{Filter: &open}, "edc"},
		"status and formula": {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{open, high}}}, "dc"},
		"status or formula":  {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: &viewsmodel.RecordQueryFilter{Any: []viewsmodel.RecordQueryFilter{shut, high}}}, "dcba"},
		"default":            {admin, workitemquery.RecordQueryInput{}, "fedcba"},
		"hidden items":       {editor, workitemquery.RecordQueryInput{}, "edcba"},
		"oldest first":       {editor, workitemquery.RecordQueryInput{Sort: workitemquery.RecordQueryCreatedAsc}, "abcde"},
		"titles":             {editor, workitemquery.RecordQueryInput{Sort: workitemquery.RecordQueryTitleAsc}, "eabcd"},
		"titles down":        {editor, workitemquery.RecordQueryInput{Sort: workitemquery.RecordQueryTitleDesc}, "dcbae"},
		"title field":        {editor, workitemquery.RecordQueryInput{FieldSorts: []workitemquery.RecordFieldSort{{Property: "title", Direction: "asc"}}}, "ebadc"},
		"few titles":         {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: positive, Sort: workitemquery.RecordQueryTitleAsc}, "bcd"},
		"field sort":         {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, FieldSorts: []workitemquery.RecordFieldSort{{FieldID: "score", Direction: "desc"}}}, "dcbae"},
		"formula filter":     {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: positive}, "dcb"},
		"formula sort":       {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: positive, FormulaSort: &workitemquery.RecordFormulaSort{FieldID: "doubled", Direction: "asc"}}, "bcd"},
		"unassigned":         {editor, workitemquery.RecordQueryInput{Unassigned: true}, "edc"},
		"no match":           {editor, workitemquery.RecordQueryInput{Search: "zzz"}, ""},
	} {
		if got, _ := query(test.actor, test.input); got != test.want {
			t.Errorf("%s: the cursor page is %q, want %q", name, got, test.want)
		}
		for offset := 0; offset <= len(test.want)+1; offset++ {
			input := test.input
			input.Offset, input.Limit, input.IncludeTotal = &offset, 2, true
			want := test.want[min(offset, len(test.want)):min(offset+2, len(test.want))]
			got, page := query(test.actor, input)
			if got != want || page.NextCursor != "" || page.Total == nil || *page.Total != int64(len(test.want)) || page.Position != nil {
				t.Errorf("%s: rows from %d are %q of %+v, want %q", name, offset, got, page, want)
			}
		}
		for title, id := range ids {
			input := test.input
			input.PositionOf, input.Limit = id, 1
			_, page := query(test.actor, input)
			at := strings.Index(test.want, title)
			if (at < 0) != (page.Position == nil) || (at >= 0 && *page.Position != int64(at)) {
				t.Errorf("%s: the position of %s is %v, want %d", name, title, page.Position, at)
			}
		}
	}

	for name, test := range map[string]struct {
		actor testworld.Actor
		input workitemquery.RecordSelectionInput
		want  string
		total int64
	}{
		"everything":     {editor, workitemquery.RecordSelectionInput{}, "edcba", 5},
		"a range":        {editor, workitemquery.RecordSelectionInput{Offset: 1, Limit: 2}, "dc", 5},
		"behind the end": {admin, workitemquery.RecordSelectionInput{Offset: 9}, "", 6},
		"formula":        {editor, workitemquery.RecordSelectionInput{Query: &workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: positive}, Limit: 2}, "dc", 3},
		"nothing":        {editor, workitemquery.RecordSelectionInput{Query: &workitemquery.RecordQueryInput{Search: "zzz"}}, "", 0},
	} {
		selection, err := world.WorkItemQuery.SelectRecords(ctx, viewFixtureWorkItemCaller(t, test.actor), project.ID, test.input)
		must(t, err)
		var order strings.Builder
		for _, item := range selection.Items {
			order.WriteString(names[item.ID])
			if want := currentWorkItemRevision(t, world, test.actor, project.ID, item.ID); string(item.WorkItemRevision) != string(want) {
				t.Errorf("%s: the revision of %s is %s, want %s", name, names[item.ID], item.WorkItemRevision, want)
			}
		}
		if order.String() != test.want || selection.Total != test.total {
			t.Errorf("%s: selected %q of %d, want %q of %d", name, order.String(), selection.Total, test.want, test.total)
		}
	}
	_, err = world.WorkItemQuery.SelectRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, workitemquery.RecordSelectionInput{Limit: 5001})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_query")

	group := func(actor testworld.Actor, input workitemquery.RecordGroupInput) (string, error) {
		result, err := world.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
		if err != nil {
			return "", err
		}
		summary := fmt.Sprintf("%d/%d", result.Total, result.Unreadable)
		for _, group := range result.Groups {
			if (input.GroupBy.Property == "status") != (group.StatusName != "" && group.StatusCategory != "") {
				t.Errorf("the group %+v of %+v has the wrong status", group, input.GroupBy)
			}
			key := "-"
			if group.Key != nil {
				key = *group.Key
			}
			summary += fmt.Sprintf(" %s=%d", key, group.Count)
		}
		if result.HasMore {
			summary += " …"
		}
		return summary, nil
	}
	field := func(id string) workitemquery.RecordGroupInput {
		return workitemquery.RecordGroupInput{Query: &workitemquery.RecordQueryInput{TypeIDs: bugs}, GroupBy: workitemquery.RecordGroupBy{FieldID: id}}
	}
	property := func(name string, query *workitemquery.RecordQueryInput) workitemquery.RecordGroupInput {
		return workitemquery.RecordGroupInput{Query: query, GroupBy: workitemquery.RecordGroupBy{Property: name}}
	}
	tags := func(search string, limit int) workitemquery.RecordGroupInput {
		input := field("labels")
		input.Search, input.Limit = search, limit
		return input
	}
	for name, test := range map[string]struct {
		actor testworld.Actor
		input workitemquery.RecordGroupInput
		want  string
	}{
		"tags":            {editor, field("labels"), "5/0 API=2 api 网关=1 登录=1 -=2"},
		"tags with text":  {editor, tags(" Api ", 0), "5/0 API=2 api 网关=1"},
		"first tags":      {editor, tags("", 2), "5/0 API=2 api 网关=1 …"},
		"all tags":        {editor, tags("api", 2), "5/0 API=2 api 网关=1"},
		"unknown tag":     {editor, tags("zzz", 5), "5/0"},
		"first statuses":  {editor, workitemquery.RecordGroupInput{GroupBy: workitemquery.RecordGroupBy{Property: "status"}, Limit: 1}, "5/0 open=3 …"},
		"first of hidden": {editor, workitemquery.RecordGroupInput{Query: &workitemquery.RecordQueryInput{TypeIDs: bugs}, GroupBy: workitemquery.RecordGroupBy{FieldID: "level"}, Limit: 1}, "5/5"},
		"status":          {editor, property("status", nil), "5/0 open=3 closed=2"},
		"type":            {admin, property("type", nil), "6/0 bug=5 requirement=1"},
		"visible types":   {editor, property("type", nil), "5/0 bug=5"},
		"select":          {editor, field("priority"), "5/0 urgent=2 normal=3"},
		"multi select":    {editor, field("areas"), "5/0 web=1 api=2 -=3"},
		"boolean":         {editor, field("ready"), "5/0 false=1 true=2 -=2"},
		"restricted":      {editor, field("level"), "5/5"},
		"readable":        {admin, field("level"), "5/0 web=1 -=4"},
		"filtered":        {editor, property("status", &workitemquery.RecordQueryInput{StatusIDs: []string{"closed"}}), "2/0 closed=2"},
		"formula filter":  {editor, property("status", &workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: positive}), "3/0 open=2 closed=1"},
		"unusable sort":   {editor, property("status", &workitemquery.RecordQueryInput{FormulaSort: &workitemquery.RecordFormulaSort{FieldID: "doubled", Direction: "asc"}}), "5/0 open=3 closed=2"},
		"nothing matches": {editor, property("status", &workitemquery.RecordQueryInput{Search: "zzz"}), "0/0"},
	} {
		if got, err := group(test.actor, test.input); err != nil || got != test.want {
			t.Errorf("%s: groups are %q (%v), want %q", name, got, err, test.want)
		}
	}
	// Members are ordered by name, and the group without a member comes last.
	var adminFirst bool
	must(t, db.QueryRowContext(ctx, `SELECT lower(COALESCE(a.name,ua.nickname,ua.name)) COLLATE "C" < lower(COALESCE(e.name,ue.nickname,ue.name)) COLLATE "C"
		FROM tenant_members a LEFT JOIN users ua ON ua.id=a.user_id CROSS JOIN tenant_members e LEFT JOIN users ue ON ue.id=e.user_id
		WHERE (a.tenant_id,a.id)=($1,$2) AND (e.tenant_id,e.id)=($1,$3)`, admin.TenantID, admin.MemberID, editor.MemberID).Scan(&adminFirst))
	for name, test := range map[string]struct {
		input         workitemquery.RecordGroupInput
		admin, editor int
		empty         int
	}{
		"assignee": {property("assignee", &workitemquery.RecordQueryInput{TypeIDs: bugs}), 2, 1, 3},
		"owner":    {field("owner"), 1, 1, 3},
		"squad":    {field("squad"), 1, 1, 4},
	} {
		members := []string{fmt.Sprintf("%s=%d", admin.MemberID, test.admin), fmt.Sprintf("%s=%d", editor.MemberID, test.editor)}
		if !adminFirst {
			members[0], members[1] = members[1], members[0]
		}
		want := fmt.Sprintf("5/0 %s %s -=%d", members[0], members[1], test.empty)
		if got, err := group(editor, test.input); err != nil || got != want {
			t.Errorf("%s: member groups are %q (%v), want %q", name, got, err, want)
		}
	}
	for name, test := range map[string]struct {
		input workitemquery.RecordGroupInput
		code  string
	}{
		"no type":    {workitemquery.RecordGroupInput{GroupBy: workitemquery.RecordGroupBy{FieldID: "priority"}}, "record_group_requires_type"},
		"text":       {field("evidence"), "invalid_record_group"},
		"formula":    {field("doubled"), "invalid_record_group"},
		"unknown":    {field("missing"), "invalid_record_group"},
		"property":   {property("title", nil), "invalid_record_group"},
		"paged":      {property("status", &workitemquery.RecordQueryInput{PositionOf: ids["a"]}), "invalid_record_query"},
		"search":     {workitemquery.RecordGroupInput{GroupBy: workitemquery.RecordGroupBy{Property: "status"}, Search: "open"}, "invalid_record_group"},
		"limit":      {tags("", 1001), "invalid_record_group"},
		"two groups": {workitemquery.RecordGroupInput{GroupBy: workitemquery.RecordGroupBy{FieldID: "priority", Property: "status"}}, "invalid_record_group"},
	} {
		t.Log(name)
		_, err := group(editor, test.input)
		requireDomainError(t, err, http.StatusBadRequest, test.code)
	}
	stranger := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	_, err = group(stranger, property("status", nil))
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	// A status of a hidden type has the same identifier. Its name stays hidden,
	// and a query of other types does not use it.
	create("audit", "z", nil)
	for name, test := range map[string]struct {
		actor testworld.Actor
		query *workitemquery.RecordQueryInput
		want  string
	}{
		"hidden type": {editor, nil, "待处理"}, "all types": {admin, nil, "内部核查"}, "other type": {admin, &workitemquery.RecordQueryInput{TypeIDs: bugs}, "待处理"},
	} {
		result, err := world.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, test.actor), project.ID, property("status", test.query))
		must(t, err)
		if len(result.Groups) == 0 || result.Groups[0].StatusName != test.want {
			t.Errorf("%s: the status groups are %+v, want the name %q", name, result.Groups, test.want)
		}
	}

	offset := 0
	for name, input := range map[string]workitemquery.RecordQueryInput{
		"cursor and offset": {Cursor: "x", Offset: &offset}, "cursor and position": {Cursor: "x", PositionOf: ids["a"]},
		"malformed item": {PositionOf: "a"}, "two assignee conditions": {AssigneeID: editor.MemberID, Unassigned: true},
	} {
		t.Log(name)
		_, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, input)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_record_query")
	}

	handler := memberTestHandler(t, world, editor, api.Config{WorkItemQuery: world.WorkItemQuery})
	for path, bodies := range map[string][2]string{
		"group":  {`{"query":{"typeIds":["bug"]},"groupBy":{"property":"status"}}`, `"total":5,"unreadable":0,"groups":[{"key":"open","count":3,"statusName":"待处理","statusCategory":"todo"},{"key":"closed","count":2,"statusName":"已关闭","statusCategory":"done"}]`},
		"group ": {`{"query":{"typeIds":["bug"]},"groupBy":{"fieldId":"labels"},"search":"网关","limit":10}`, `"groups":[{"key":"api 网关","count":1}]}`},
		"query":  {`{"offset":4,"positionOf":"` + ids["b"] + `","includeTotal":true}`, `"total":5,"position":3`},
	} {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project.ID+"/records:"+strings.TrimSpace(path), strings.NewReader(bodies[0]))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), bodies[1]) {
			t.Errorf("%s returned HTTP %d %s", path, response.Code, response.Body)
		}
	}
}
