package store_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/workitemqueryfixture"
)

func TestCrossProjectRecordTypeQueriesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	makeProject := func(name, role string, configuration store.ProjectDefinition) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		configuration.Revision = 1
		release := publishDefinitionFixture(t, repo, admin, space.ID, configuration)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, role)
		must(t, err)
		return project
	}
	const (
		bugType     = "bug-source"
		taskType    = "task-source"
		noteType    = "note-source"
		privateType = "private-source"
	)
	first := makeProject("同项目独立类型查询", "editor", store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{
			{ID: bugType, Key: "defect", Name: "缺陷", FieldBindings: []store.ProjectFieldBinding{
				{FieldID: "ticket-stage"}, {FieldID: "points"}, {FieldID: "score"},
			}},
			{ID: taskType, Key: "task", Name: "任务", FieldBindings: []store.ProjectFieldBinding{
				{FieldID: "ticket-stage"}, {FieldID: "queue"},
			}},
			{ID: noteType, Key: "note", Name: "备注", FieldBindings: []store.ProjectFieldBinding{{FieldID: "ticket-stage"}}},
			{ID: privateType, Key: "private", Name: "参与者工作项", Visibility: "participants", FieldBindings: []store.ProjectFieldBinding{{FieldID: "ticket-stage"}}},
		},
		Fields: []store.ProjectField{
			{ID: "ticket-stage", Key: "ticket-stage", Name: "发布阶段", Kind: "select", Options: []store.Option{
				{ID: "local-ready", Label: "验收通过"}, {ID: "local-pending", Label: "待验收"},
			}},
			{ID: "points", Key: "points", Name: "点数", Kind: "number"},
			{ID: "score", Key: "score", Name: "公式点数", Kind: "formula", Formula: &store.FormulaDefinition{
				ResultKind: "number", Expression: store.FormulaExpression{Op: "field", FieldID: "points"},
			}},
			{ID: "queue", Key: "queue", Name: "实施队列", Kind: "text"},
		},
	})
	second := makeProject("普通项目查询", "viewer", store.ProjectDefinition{
		Types:  []store.ProjectWorkItemType{{ID: "external-note", Key: "note", Name: "对外说明", FieldBindings: []store.ProjectFieldBinding{{FieldID: "other-stage"}}}},
		Fields: []store.ProjectField{{ID: "other-stage", Key: "stage", Name: "交付状态", Kind: "select", Options: []store.Option{{ID: "external-ready", Label: "Ready"}}}},
	})
	create := func(project store.Project, typeID, title string, cells map[string]json.RawMessage) store.Record {
		t.Helper()
		row, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, Title: title, Values: cells}, "")
		must(t, err)
		return row
	}
	bugValues := func(points, stage string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"points": json.RawMessage(points), "ticket-stage": json.RawMessage(`"` + stage + `"`)}
	}
	oldBug := create(first, bugType, "Ship early defect", bugValues("9", "local-ready"))
	create(first, bugType, "Ship low score defect", bugValues("3", "local-ready"))
	taskFields := map[string]json.RawMessage{"queue": json.RawMessage(`"Urgent"`), "ticket-stage": json.RawMessage(`"local-ready"`)}
	task := create(first, taskType, "Ship backend task", taskFields)
	create(first, taskType, "Ship frontend task", taskFields)
	create(first, taskType, "Ship backend low priority", map[string]json.RawMessage{"queue": json.RawMessage(`"Normal"`), "ticket-stage": json.RawMessage(`"local-ready"`)})
	create(first, bugType, "Ship pending defect", bugValues("13", "local-pending"))
	create(first, noteType, "Ship unselected type", map[string]json.RawMessage{"ticket-stage": json.RawMessage(`"local-ready"`)})
	private := create(first, privateType, "Ship private work item", map[string]json.RawMessage{"ticket-stage": json.RawMessage(`"local-ready"`)})
	external := create(second, "external-note", "Ship checklist", map[string]json.RawMessage{"other-stage": json.RawMessage(`"external-ready"`)})
	create(second, "external-note", "Ship ordinary note", map[string]json.RawMessage{"other-stage": json.RawMessage(`"external-ready"`)})
	newBug := create(first, bugType, "Ship latest defect", bugValues("11", "local-ready"))

	input := workitemqueryfixture.CrossProjectRecordQueryInput{Limit: 1, Projects: []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: first.ID, TypeQueries: []workitemqueryfixture.CrossProjectRecordTypeQuery{
			{TypeID: taskType, Query: workitemqueryfixture.RecordQueryInput{Search: " backend ", FieldIDs: &[]string{"queue"},
				Filter: &workitemqueryfixture.RecordQueryFilter{FieldID: "queue", Operator: "eq", Value: json.RawMessage(`"Urgent"`)}}},
			{TypeID: bugType, Query: workitemqueryfixture.RecordQueryInput{FieldIDs: &[]string{"score"},
				Filter:             &workitemqueryfixture.RecordQueryFilter{FieldID: "score", Operator: "gte", Value: json.RawMessage(`5`)},
				BusinessLineFilter: &workitemqueryfixture.BusinessLineFilter{RoutingKeys: []string{"release"}, IncludeUnassigned: true}}},
			{TypeID: privateType},
		}, TypeMappings: []workitemqueryfixture.CrossProjectRecordTypeMapping{
			{TypeKey: "incident", ProjectTypeKey: "defect"},
			{TypeKey: "implementation", ProjectTypeKey: "task"},
		}, FieldMappings: []workitemqueryfixture.CrossProjectRecordFieldMapping{
			{FieldKey: "stage", ProjectFieldKey: "ticket-stage", OptionMappings: []workitemqueryfixture.CrossProjectRecordOptionMapping{{Label: "Ready", ProjectLabel: "验收通过"}}},
		}},
		{ProjectID: second.ID, Query: workitemqueryfixture.RecordQueryInput{Search: "checklist", FieldIDs: &[]string{}}},
	}, Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{Search: "Ship", TypeKeys: []string{"implementation", "incident", "note", "private"},
		Filter: &workitemqueryfixture.PortableFilter{FieldKey: "stage", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"Ready"`)}}}
	rawProject, err := json.Marshal(input.Projects[0])
	must(t, err)
	var projectShape map[string]json.RawMessage
	must(t, json.Unmarshal(rawProject, &projectShape))
	if _, hasProjectQuery := projectShape["query"]; hasProjectQuery {
		t.Fatalf("typed project DTO serialized an explicit empty project query: %s", rawProject)
	}
	query := func(actor store.Principal, input workitemqueryfixture.CrossProjectRecordQueryInput) workitemqueryfixture.CrossProjectRecordQueryPage {
		t.Helper()
		page, err := queryRecordsAcrossProjects(repo, ctx, actor, input)
		must(t, err)
		return page
	}
	head := query(member, input)
	if len(head.Items) != 1 || head.Items[0].ID != newBug.ID || head.NextCursor == "" || len(head.ProjectRevisions) != 2 ||
		input.Projects[0].TypeQueries[0].TypeID != taskType || input.Projects[0].TypeQueries[0].Query.Search != " backend " {
		t.Fatalf("incorrect first page or source normalization changed submitted input: %+v", head)
	}
	resume := input
	resume.Projects = slices.Clone(input.Projects)
	resume.Projects[0].TypeQueries = slices.Clone(input.Projects[0].TypeQueries)
	slices.Reverse(resume.Projects[0].TypeQueries)
	slices.Reverse(resume.Projects)
	resume.Limit, resume.Cursor = 2, head.NextCursor
	middle := query(member, resume)
	resume.Cursor = middle.NextCursor
	end := query(member, resume)
	if len(middle.Items) != 2 || middle.NextCursor == "" || len(end.Items) != 1 || end.NextCursor != "" ||
		!slices.Equal(head.ProjectRevisions, middle.ProjectRevisions) || !slices.Equal(head.ProjectRevisions, end.ProjectRevisions) {
		t.Fatalf("source order changed merged paging or project revisions: %+v / %+v", middle, end)
	}
	items := append(append(head.Items, middle.Items...), end.Items...)
	wantIDs := []string{newBug.ID, external.ID, task.ID, oldBug.ID}
	wantValues := []map[string]string{{"score": `"11"`}, {}, {"queue": `"Urgent"`}, {"score": `"9"`}}
	for i, item := range items {
		if item.ID != wantIDs[i] || len(item.Values) != len(wantValues[i]) || item.CanEdit != (item.ProjectID == first.ID) {
			t.Fatalf("wrong item or projection at merged index %d: %+v", i, item)
		}
		for key, value := range wantValues[i] {
			if string(item.Values[key]) != value {
				t.Fatalf("wrong source field %s at merged index %d: %+v", key, i, item)
			}
		}
	}
	changed := input
	changed.Cursor = head.NextCursor
	changed.Projects = slices.Clone(input.Projects)
	changed.Projects[0].TypeQueries = slices.Clone(input.Projects[0].TypeQueries)
	changed.Projects[0].TypeQueries[0].Query.Search = "frontend"
	_, err = queryRecordsAcrossProjects(repo, ctx, member, changed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	all := input
	all.Limit = 10
	if adminPage := query(admin, all); len(adminPage.Items) != 5 ||
		!slices.ContainsFunc(adminPage.Items, func(item workitemqueryfixture.CrossProjectRecordQueryItem) bool { return item.ID == private.ID }) {
		t.Fatalf("administrator did not retain per-record visibility: %+v", adminPage)
	}
	installation := installLinkTestApplication(t, repo, admin, first, "独立类型查询应用", "viewer", []string{store.ApplicationScopeWorkItemsRead})
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, second.ID, "viewer")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, installation, nil)
	appHead := query(app, input)
	if len(appHead.Items) != 1 || appHead.Items[0].ID != newBug.ID || appHead.NextCursor == "" || appHead.Items[0].CanEdit {
		t.Fatalf("application paging bypassed project roles or source filters: %+v", appHead)
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, second.ID))
	appResume := input
	appResume.Cursor = appHead.NextCursor
	_, err = queryRecordsAcrossProjects(repo, ctx, app, appResume)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	badField := input
	badField.Projects = slices.Clone(input.Projects)
	badField.Projects[0].TypeQueries = slices.Clone(input.Projects[0].TypeQueries)
	badField.Projects[0].TypeQueries[0].Query.Filter = &workitemqueryfixture.RecordQueryFilter{FieldID: "unknown-field", Operator: "is_empty"}
	_, err = queryRecordsAcrossProjects(repo, ctx, app, badField)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	capacity := all
	capacity.Projects = slices.Clone(all.Projects)
	capacity.Projects[0].TypeQueries = slices.Clone(all.Projects[0].TypeQueries)
	for len(capacity.Projects[0].TypeQueries) < workitemqueryfixture.MaxCrossProjectRecordSources-1 {
		capacity.Projects[0].TypeQueries = append(capacity.Projects[0].TypeQueries, workitemqueryfixture.CrossProjectRecordTypeQuery{
			TypeID: fmt.Sprintf("absent-%d", len(capacity.Projects[0].TypeQueries)),
		})
	}
	if page := query(member, capacity); len(page.Items) != len(wantIDs) {
		t.Fatalf("typed and ordinary sources at source limit returned unexpected rows: %+v", page)
	}
	capacity.Projects[0].TypeQueries = append(capacity.Projects[0].TypeQueries, workitemqueryfixture.CrossProjectRecordTypeQuery{TypeID: "one-over-cap"})
	_, err = queryRecordsAcrossProjects(repo, ctx, member, capacity)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")

	badQueries := []workitemqueryfixture.CrossProjectRecordTypeQuery{
		{TypeID: "invalid id"}, {TypeID: bugType, Query: workitemqueryfixture.RecordQueryInput{TypeIDs: []string{taskType}}},
		{TypeID: bugType, Query: workitemqueryfixture.RecordQueryInput{TypeIDs: []string{}}}, {TypeID: bugType, Query: workitemqueryfixture.RecordQueryInput{Limit: 1}},
		{TypeID: bugType, Query: workitemqueryfixture.RecordQueryInput{Cursor: "cursor"}}, {TypeID: bugType, Query: workitemqueryfixture.RecordQueryInput{Sort: "created_desc"}},
		{TypeID: bugType, Query: workitemqueryfixture.RecordQueryInput{FormulaSort: &workitemqueryfixture.RecordFormulaSort{FieldID: "score", Direction: "asc"}}},
		{TypeID: bugType, Query: workitemqueryfixture.RecordQueryInput{ViewID: "view"}},
	}
	invalid := input
	invalid.Projects = slices.Clone(input.Projects)
	for _, bad := range badQueries {
		invalid.Projects[0].TypeQueries = []workitemqueryfixture.CrossProjectRecordTypeQuery{bad}
		_, err = queryRecordsAcrossProjects(repo, ctx, member, invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")
	}
	invalid.Projects[0].TypeQueries = []workitemqueryfixture.CrossProjectRecordTypeQuery{{TypeID: bugType}, {TypeID: bugType}}
	_, err = queryRecordsAcrossProjects(repo, ctx, member, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")
	invalid.Projects[0].TypeQueries = input.Projects[0].TypeQueries
	invalid.Projects[0].Query = workitemqueryfixture.RecordQueryInput{Search: "competing query"}
	_, err = queryRecordsAcrossProjects(repo, ctx, member, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")

	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), first.SpaceID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "release-line", Name: "新发布业务线", RoutingKey: "release", Active: true}},
	})
	must(t, err)
	stale := input
	stale.Cursor = head.NextCursor
	_, err = queryRecordsAcrossProjects(repo, ctx, member, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
}
