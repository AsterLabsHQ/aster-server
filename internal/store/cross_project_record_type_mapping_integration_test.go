package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemqueryfixture"
)

func TestCrossProjectRecordTypeMappingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	createProject := func(name string, types []store.ProjectWorkItemType, fields ...store.ProjectField) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{Revision: 1, Types: types, Fields: fields})
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
		must(t, err)
		return project
	}
	native := createProject("沿用类型键", []store.ProjectWorkItemType{{ID: "native-ticket", Key: "ticket", Name: "工作项"}})
	mapped := createProject("使用交付类型键", []store.ProjectWorkItemType{
		{ID: "delivery-type", Key: "delivery", Name: "交付", FieldBindings: []store.ProjectFieldBinding{{FieldID: "delivery-state"}}},
		{ID: "local-ticket", Key: "ticket", Name: "本地工单"},
		{ID: "local-note", Key: "note", Name: "本地备注"},
		{ID: "local-unavailable", Key: "unavailable", Name: "未启用旧类型"},
		{ID: "private-type", Key: "private", Name: "按参与人可见", Visibility: "participants"},
	}, store.ProjectField{ID: "delivery-state", Key: "delivery-stage", Name: "交付阶段", Kind: "text"})
	create := func(project store.Project, typeID, title string, values map[string]json.RawMessage) store.Record {
		t.Helper()
		row, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, Title: title, Values: values}, "")
		must(t, err)
		return row
	}
	nativeRow := create(native, "native-ticket", "共享类型匹配", nil)
	delivery := create(mapped, "delivery-type", "项目映射匹配", map[string]json.RawMessage{"delivery-state": json.RawMessage(`"Ready"`)})
	note := create(mapped, "local-note", "未映射类型按同名匹配", nil)
	create(mapped, "local-ticket", "同名类型被映射覆盖", nil)
	create(mapped, "local-unavailable", "映射目标不存在时不回退", nil)
	private := create(mapped, "private-type", "私密工作项", nil)
	query := func(actor store.Principal, input workitemqueryfixture.CrossProjectRecordQueryInput) workitemqueryfixture.CrossProjectRecordQueryPage {
		t.Helper()
		page, err := queryRecordsAcrossProjects(repo, ctx, actor, input)
		must(t, err)
		return page
	}
	assertIDs := func(items []workitemqueryfixture.CrossProjectRecordQueryItem, want ...string) {
		t.Helper()
		ids := make([]string, 0, len(items))
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Fatalf("unexpected mapped type query IDs: got %v, want %v", ids, want)
		}
	}
	input := workitemqueryfixture.CrossProjectRecordQueryInput{Limit: 1, Projects: []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: native.ID},
		{ProjectID: mapped.ID, TypeMappings: []workitemqueryfixture.CrossProjectRecordTypeMapping{
			{TypeKey: "unavailable", ProjectTypeKey: "unknown-target"},
			{TypeKey: "ticket", ProjectTypeKey: "delivery"},
			{TypeKey: "manual", ProjectTypeKey: "delivery"},
		}},
	}, Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{TypeKeys: []string{"unavailable", "manual", "ticket", "note"}}}
	head := query(member, input)
	if len(head.Items) != 1 || head.NextCursor == "" || input.Projects[1].TypeMappings[0].TypeKey != "unavailable" {
		t.Fatalf("missing first page or caller mappings were mutated: %+v", head)
	}
	resume := input
	resume.Limit, resume.Cursor = 10, head.NextCursor
	resume.Projects = slices.Clone(input.Projects)
	resume.Projects[1].TypeMappings = slices.Clone(input.Projects[1].TypeMappings)
	slices.Reverse(resume.Projects[1].TypeMappings)
	tail := query(member, resume)
	if tail.NextCursor != "" {
		t.Fatal("unexpected remaining page")
	}
	rows := append(head.Items, tail.Items...)
	assertIDs(rows, nativeRow.ID, delivery.ID, note.ID)
	for _, row := range rows {
		if row.ID == delivery.ID && (row.TypeID != delivery.TypeID || row.ProjectID != mapped.ID) {
			t.Fatalf("query rewrote the result's local identity: %+v", row)
		}
	}
	changed := resume
	changed.Projects = slices.Clone(resume.Projects)
	changed.Projects[1].TypeMappings = slices.Clone(resume.Projects[1].TypeMappings)
	changed.Projects[1].TypeMappings[0].ProjectTypeKey = "ticket"
	_, err := queryRecordsAcrossProjects(repo, ctx, member, changed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	onMapped := workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{input.Projects[1]}, Shared: input.Shared}
	onMapped.Projects[0].Query.TypeIDs = []string{"local-ticket"}
	assertIDs(query(member, onMapped).Items)
	onMapped.Projects[0].Query.TypeIDs = []string{"delivery-type"}
	assertIDs(query(member, onMapped).Items, delivery.ID)
	filtered := *input.Shared
	filtered.Filter = &workitemqueryfixture.PortableFilter{FieldKey: "stage", FieldKind: "text", Operator: "eq", Value: json.RawMessage(`"Ready"`)}
	onMapped.Shared = &filtered
	onMapped.Projects[0].FieldMappings = []workitemqueryfixture.CrossProjectRecordFieldMapping{
		{FieldKey: "stage", ProjectFieldKey: "delivery-stage", TypeKey: "delivery"},
	}
	assertIDs(query(member, onMapped).Items, delivery.ID)
	onMapped.Projects[0].FieldMappings[0].TypeKey = "ticket"
	assertIDs(query(member, onMapped).Items)

	privateInput := workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: mapped.ID, TypeMappings: []workitemqueryfixture.CrossProjectRecordTypeMapping{{TypeKey: "ticket", ProjectTypeKey: "private"}}},
	}, Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{TypeKeys: []string{"ticket"}}}
	assertIDs(query(member, privateInput).Items)
	assertIDs(query(admin, privateInput).Items, private.ID)
	installation := installLinkTestApplication(t, repo, admin, mapped, "按类型映射读取", "viewer", []string{store.ApplicationScopeWorkItemsRead})
	app := issueEventTestPrincipal(t, repo, installation, nil)
	assertIDs(query(app, privateInput).Items)
	appInput := workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{input.Projects[1]}, Shared: input.Shared}
	assertIDs(query(app, appInput).Items, delivery.ID, note.ID)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, mapped.ID))
	_, err = queryRecordsAcrossProjects(repo, ctx, app, appInput)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	for _, bad := range [][]workitemqueryfixture.CrossProjectRecordTypeMapping{
		{{TypeKey: "unselected", ProjectTypeKey: "delivery"}},
		{{TypeKey: " ticket", ProjectTypeKey: "delivery"}},
		{{TypeKey: "ticket", ProjectTypeKey: "delivery "}},
		{{TypeKey: "ticket", ProjectTypeKey: ""}},
		{{TypeKey: "ticket", ProjectTypeKey: "delivery"}, {TypeKey: "ticket", ProjectTypeKey: "note"}},
		make([]workitemqueryfixture.CrossProjectRecordTypeMapping, workitemqueryfixture.MaxCrossProjectRecordTypeMappings+1),
	} {
		invalid := appInput
		invalid.Projects = slices.Clone(appInput.Projects)
		invalid.Projects[0].TypeMappings = bad
		_, err := queryRecordsAcrossProjects(repo, ctx, member, invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")
	}
	noTypeSelector := appInput
	noTypeSelector.Shared = &workitemqueryfixture.CrossProjectRecordSharedCriteria{Search: "交付"}
	_, err = queryRecordsAcrossProjects(repo, ctx, member, noTypeSelector)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")

	draft, err := definitionFixtureDraft(ctx, repo, admin, mapped.SpaceID)
	must(t, err)
	draft.Types = append(draft.Types, store.ProjectWorkItemType{ID: "later-type", Key: "unknown-target", Name: "补充发布类型"})
	published := publishDefinitionFixture(t, repo, admin, mapped.SpaceID, draft)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), mapped.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, mapped.ID, config.Revision, published.Revision)
	must(t, err)
	_, err = queryRecordsAcrossProjects(repo, ctx, member, resume)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	later := create(mapped, "later-type", "新发布的映射类型", nil)
	assertIDs(query(member, appInput).Items, note.ID, delivery.ID, later.ID)
}
