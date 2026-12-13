package server_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestCrossProjectRecordSortOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{Name: "可以读取排序分数"})
	must(t, err)
	makeProject := func(name string, fields []configmodel.ProjectField, types ...configmodel.ProjectWorkItemType) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{Revision: 1, Types: types, Fields: fields})
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
		must(t, err)
		return project
	}
	scalars := []configmodel.ProjectField{
		{ID: "sort-text", Key: "sort-text", Name: "名称", Kind: "text"},
		{ID: "sort-day", Key: "sort-day", Name: "日期", Kind: "date"},
		{ID: "sort-bool", Key: "sort-bool", Name: "开关", Kind: "boolean"},
		{ID: "sort-url", Key: "sort-url", Name: "链接", Kind: "url"},
		{ID: "sort-pct", Key: "sort-pct", Name: "比例", Kind: "percentage"},
	}
	kind := func(id, key string, fields ...string) configmodel.ProjectWorkItemType {
		result := configmodel.ProjectWorkItemType{ID: id, Key: key, Name: id}
		for _, field := range fields {
			result.FieldBindings = append(result.FieldBindings, configmodel.ProjectFieldBinding{FieldID: field})
		}
		for _, field := range scalars {
			result.FieldBindings = append(result.FieldBindings, configmodel.ProjectFieldBinding{FieldID: field.ID})
		}
		return result
	}
	protectedKind := kind("protected-local", "protected", "team-effort")
	protectedKind.FieldBindings[0].ReadGroupIDs = []string{group.ID}
	first := makeProject("排序映射与公式", append(slices.Clone(scalars),
		configmodel.ProjectField{ID: "effort-a", Key: "effort-local", Name: "投入", Kind: "number"},
		configmodel.ProjectField{ID: "team-effort", Key: "team-effort", Name: "组内投入", Kind: "number"},
		configmodel.ProjectField{ID: "points", Key: "points", Name: "筛选输入", Kind: "number"},
		configmodel.ProjectField{ID: "computed", Key: "computed", Name: "筛选公式", Kind: "formula", Formula: &configmodel.FormulaDefinition{
			ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "field", FieldID: "points"},
		}},
	), kind("issue-local", "issue", "effort-a", "points", "computed"), protectedKind)
	second := makeProject("排序字段同名与不兼容", append(slices.Clone(scalars),
		configmodel.ProjectField{ID: "effort-b", Key: "effort", Name: "预算", Kind: "number"},
		configmodel.ProjectField{ID: "text-effort", Key: "text-effort", Name: "文字预算", Kind: "text"},
	), kind("task-local", "task", "effort-b"), kind("text-local", "other", "text-effort"))
	create := func(project definitionmodel.Project, id, title string, values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		row, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: id, Title: title, Values: values}, "")
		must(t, err)
		return row
	}
	measurement := create(first, "issue-local", "排序标量探针 A", map[string]json.RawMessage{
		"effort-a": json.RawMessage(`9007199254740992.02`), "points": json.RawMessage(`7`),
		"sort-text": json.RawMessage(`"z"`), "sort-day": json.RawMessage(`"2040-12-01"`), "sort-bool": json.RawMessage(`false`),
		"sort-url": json.RawMessage(`"https://example.invalid/z"`), "sort-pct": json.RawMessage(`33.10000000000000001`),
	})
	tied := create(second, "task-local", "相同精确数值", map[string]json.RawMessage{"effort-b": json.RawMessage(`9007199254740992.020`)})
	slightlyLess := create(second, "task-local", "略低的精确数值", map[string]json.RawMessage{"effort-b": json.RawMessage(`9007199254740992.01`)})
	negative := create(second, "task-local", "排序标量探针 B", map[string]json.RawMessage{
		"effort-b": json.RawMessage(`-2`), "sort-text": json.RawMessage(`"ä"`), "sort-day": json.RawMessage(`"2040-02-01"`),
		"sort-bool": json.RawMessage(`true`), "sort-url": json.RawMessage(`"https://example.invalid/A"`), "sort-pct": json.RawMessage(`33.10000000000000002`),
	})
	create(first, "issue-local", "由公式排除", map[string]json.RawMessage{"effort-a": json.RawMessage(`99999999999999999`), "points": json.RawMessage(`3`)})
	protected := create(first, "protected-local", "无组权限时按空值排序", map[string]json.RawMessage{"team-effort": json.RawMessage(`99999999999999998`)})
	empty := create(second, "task-local", "未设置预算", nil)
	incompatible := create(second, "text-local", "格式不符视为空值", map[string]json.RawMessage{"text-effort": json.RawMessage(`"number-looking text"`)})

	firstQuery := workitemqueryfixture.CrossRecordProjectQuery{ProjectID: first.ID, TypeQueries: []workitemqueryfixture.CrossProjectRecordTypeQuery{
		{TypeID: "issue-local", Query: workitemqueryfixture.RecordQueryInput{FieldIDs: &[]string{"computed"}, Filter: &workitemqueryfixture.RecordQueryFilter{
			FieldID: "computed", Operator: "gte", Value: json.RawMessage(`5`),
		}}},
		{TypeID: "protected-local", Query: workitemqueryfixture.RecordQueryInput{FieldIDs: &[]string{}}},
	}}
	secondQuery := workitemqueryfixture.CrossRecordProjectQuery{ProjectID: second.ID, Query: workitemqueryfixture.RecordQueryInput{FieldIDs: &[]string{}}}
	sortInput := workitemqueryfixture.CrossProjectRecordQueryInput{Limit: 2, Sort: &workitemqueryfixture.CrossProjectRecordSort{FieldKey: "effort", FieldKind: "number", Direction: "asc"},
		Projects: []workitemqueryfixture.CrossRecordProjectQuery{firstQuery, secondQuery}}
	sortInput.Projects[0].FieldMappings = []workitemqueryfixture.CrossProjectRecordFieldMapping{
		{FieldKey: "effort", ProjectFieldKey: "effort-local"},
		{FieldKey: "effort", TypeKey: "protected", ProjectFieldKey: "team-effort"},
	}
	sortInput.Projects[1].FieldMappings = []workitemqueryfixture.CrossProjectRecordFieldMapping{{FieldKey: "effort", TypeKey: "other", ProjectFieldKey: "text-effort"}}
	query := func(actor testworld.Actor, input workitemqueryfixture.CrossProjectRecordQueryInput) workitemqueryfixture.CrossProjectRecordQueryPage {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, actor), input)
		must(t, err)
		return page
	}
	ids := func(rows []workitemqueryfixture.CrossProjectRecordQueryItem) []string {
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, row.ID)
			size := 0
			if row.ID == measurement.ID {
				size = 1
				if string(row.Values["computed"]) != `"7"` {
					t.Fatalf("formula projection missing: %+v", row)
				}
			}
			if len(row.Values) != size {
				t.Fatalf("sort-only field leaked into response: %+v", row)
			}
		}
		return out
	}
	var asc []workitemqueryfixture.CrossProjectRecordQueryItem
	next := sortInput
	for pageNumber := 0; pageNumber < 4; pageNumber++ {
		page := query(member, next)
		asc = append(asc, page.Items...)
		next.Cursor = page.NextCursor
		if (next.Cursor == "") != (pageNumber == 3) {
			t.Fatalf("unexpected continuation on sorted page %d: %+v", pageNumber, page)
		}
	}
	if got := ids(asc); !slices.Equal(got, []string{negative.ID, slightlyLess.ID, tied.ID, measurement.ID, incompatible.ID, empty.ID, protected.ID}) {
		t.Fatalf("wrong sorted rows, null placement or exact ties: %v", got)
	}

	desc := sortInput
	desc.Sort = &workitemqueryfixture.CrossProjectRecordSort{FieldKey: "effort", FieldKind: "number", Direction: "desc"}
	desc.Limit = 1
	head := query(member, desc)
	if len(head.Items) != 1 || head.Items[0].ID != tied.ID || head.NextCursor == "" {
		t.Fatalf("descending did not preserve tie order: %+v", head)
	}
	rawCursor, err := base64.RawURLEncoding.DecodeString(head.NextCursor)
	must(t, err)
	if strings.Contains(string(rawCursor), "900719925") || strings.Contains(string(rawCursor), "effort") {
		t.Fatalf("cursor disclosed the sort field or its value: %s", rawCursor)
	}
	changed := desc
	changed.Sort = sortInput.Sort
	changed.Cursor = head.NextCursor
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), changed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	desc.Cursor, desc.Limit = head.NextCursor, 10
	if got := ids(query(member, desc).Items); !slices.Equal(got, []string{measurement.ID, slightlyLess.ID, negative.ID, incompatible.ID, empty.ID, protected.ID}) {
		t.Fatalf("descending continuation lost rows or moved nulls: %v", got)
	}
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, second.ID, tied.ID, workitemtx.UpdateRecordTxInput{Revision: tied.Revision,
		Values: map[string]json.RawMessage{"effort-b": json.RawMessage(`12`)},
	})
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), desc)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")

	memberGroup, err := repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{member.MemberID},
	})
	must(t, err)
	desc.Cursor, desc.Limit = "", 1
	authorized := query(member, desc)
	if len(authorized.Items) != 1 || authorized.Items[0].ID != protected.ID || authorized.NextCursor == "" {
		t.Fatalf("group ACL failed to expose the selected sort value: %+v", authorized)
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: memberGroup.Name, Revision: memberGroup.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	desc.Cursor = authorized.NextCursor
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), desc)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")

	for _, scalar := range []struct {
		key, kind     string
		first, second string
	}{
		{"sort-text", "text", measurement.ID, negative.ID}, {"sort-day", "date", negative.ID, measurement.ID},
		{"sort-bool", "boolean", measurement.ID, negative.ID}, {"sort-url", "url", negative.ID, measurement.ID},
		{"sort-pct", "percentage", measurement.ID, negative.ID},
	} {
		request := workitemqueryfixture.CrossProjectRecordQueryInput{Limit: 1, Projects: []workitemqueryfixture.CrossRecordProjectQuery{firstQuery, secondQuery},
			Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{Search: "排序标量探针"},
			Sort:   &workitemqueryfixture.CrossProjectRecordSort{FieldKey: scalar.key, FieldKind: scalar.kind, Direction: "asc"}}
		firstPage := query(member, request)
		request.Cursor = firstPage.NextCursor
		lastPage := query(member, request)
		if firstPage.NextCursor == "" || lastPage.NextCursor != "" ||
			!slices.Equal(ids(append(firstPage.Items, lastPage.Items...)), []string{scalar.first, scalar.second}) {
			t.Fatalf("scalar %s sorted or continued incorrectly: %+v / %+v", scalar.key, firstPage, lastPage)
		}
	}
}
