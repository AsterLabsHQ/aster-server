package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestCrossProjectRecordFieldMappingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	choose := func(id, key, name string) configmodel.ProjectField {
		return configmodel.ProjectField{ID: id, Key: key, Name: name, Kind: "select", Options: []configmodel.Option{{ID: id + "-ready", Label: "发布就绪"}, {ID: id + "-later", Label: "未就绪"}}}
	}
	kind := func(id, key string, fields ...string) configmodel.ProjectWorkItemType {
		result := configmodel.ProjectWorkItemType{ID: id, Key: key, Name: id}
		for _, field := range fields {
			result.FieldBindings = append(result.FieldBindings, configmodel.ProjectFieldBinding{FieldID: field})
		}
		return result
	}
	makeProject := func(name string, definition configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		definition.Revision = 1
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, definition)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
		must(t, err)
		return project
	}
	first := makeProject("沿用共享字段键", configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{kind("ticket-a", "ticket-key", "same-a")}, Fields: []configmodel.ProjectField{choose("same-a", "stage", "发布状态")},
	})
	const reviewer = "restricted-reviewer"
	guarded := kind("guarded-b", "private-key", "same-b", "work-b", "protected-b")
	guarded.RoleIDs = []string{reviewer}
	guarded.FieldBindings[2].ReadRoleIDs = []string{reviewer}
	second := makeProject("按项目和类型映射", configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			kind("task-b", "task-key", "same-b", "work-b"),
			kind("release-b", "release-key", "same-b", "work-b", "release-state-b"),
			kind("absent-b", "missing-key", "same-b", "work-b"),
			kind("numeric-b", "incompatible-key", "same-b", "work-b", "number-b"),
			kind("unbound-b", "unbound-key", "same-b"),
			guarded,
		},
		Fields: []configmodel.ProjectField{
			choose("same-b", "stage", "共享键字段"), choose("work-b", "work-stage", "任务阶段"),
			choose("release-state-b", "release-stage", "发布阶段"), choose("protected-b", "restricted-stage", "受限阶段"),
			{ID: "number-b", Key: "numeric-stage", Name: "数字阶段", Kind: "number"},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: reviewer, Key: reviewer, Name: "审核员"}},
	})
	create := func(project definitionmodel.Project, kind, title string, selections map[string]string) workitemmodel.Record {
		t.Helper()
		values := make(map[string]json.RawMessage, len(selections))
		for field, choice := range selections {
			value, err := json.Marshal(field + "-" + choice)
			must(t, err)
			values[field] = value
		}
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, Values: values}, "")
		must(t, err)
		return record
	}
	fallbackA := create(first, "ticket-a", "mapping shared fallback", map[string]string{"same-a": "ready"})
	defaultB := create(second, "task-b", "mapping project default", map[string]string{"same-b": "later", "work-b": "ready"})
	fallbackB := create(second, "task-b", "mapping type fallback", map[string]string{"same-b": "ready", "work-b": "later"})
	overrideB := create(second, "release-b", "mapping type override", map[string]string{"same-b": "later", "work-b": "later", "release-state-b": "ready"})
	create(second, "release-b", "mapping authoritative override", map[string]string{"same-b": "ready", "work-b": "ready", "release-state-b": "later"})
	create(second, "absent-b", "mapping missing field with ready fallbacks", map[string]string{"same-b": "ready", "work-b": "ready"})
	create(second, "numeric-b", "mapping wrong kind with ready fallbacks", map[string]string{"same-b": "ready", "work-b": "ready"})
	create(second, "unbound-b", "mapping unbound project default", map[string]string{"same-b": "ready"})
	protected := create(second, "guarded-b", "mapping unreadable value with ready fallbacks", map[string]string{"same-b": "ready", "work-b": "ready", "protected-b": "ready"})
	protectedEmpty := create(second, "guarded-b", "mapping unreadable empty with ready fallbacks", map[string]string{"same-b": "ready", "work-b": "ready"})

	stageEq := workitemqueryfixture.PortableFilter{FieldKey: "stage", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"发布就绪"`)}
	stageNe := workitemqueryfixture.PortableFilter{FieldKey: "stage", FieldKind: "select", Operator: "ne", Value: json.RawMessage(`"未就绪"`)}
	base := workitemqueryfixture.CrossProjectRecordQueryInput{Limit: 1, Projects: []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: first.ID},
		{ProjectID: second.ID, FieldMappings: []workitemqueryfixture.CrossProjectRecordFieldMapping{
			{FieldKey: "stage", TypeKey: "private-key", ProjectFieldKey: "restricted-stage"},
			{FieldKey: "stage", TypeKey: "release-key", ProjectFieldKey: "release-stage"},
			{FieldKey: "stage", ProjectFieldKey: "work-stage"},
			{FieldKey: "stage", TypeKey: "missing-key", ProjectFieldKey: "unpublished-stage"},
			{FieldKey: "stage", TypeKey: "incompatible-key", ProjectFieldKey: "numeric-stage"},
		}},
	}, Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{Search: "mapping", Filter: &workitemqueryfixture.PortableFilter{Any: []workitemqueryfixture.PortableFilter{stageEq, stageNe}}}}
	query := func(actor testworld.Actor, input workitemqueryfixture.CrossProjectRecordQueryInput) workitemqueryfixture.CrossProjectRecordQueryPage {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, actor), input)
		must(t, err)
		return page
	}
	assertIDs := func(page workitemqueryfixture.CrossProjectRecordQueryPage, want ...string) {
		t.Helper()
		ids := make([]string, 0, len(page.Items))
		for _, row := range page.Items {
			ids = append(ids, row.ID)
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) || page.NextCursor != "" {
			t.Fatalf("unexpected mapped query IDs or continuation: got %v, want %v, cursor %q", ids, want, page.NextCursor)
		}
	}
	firstPage := query(member, base)
	if len(firstPage.Items) != 1 || firstPage.Items[0].ID != overrideB.ID || firstPage.NextCursor == "" ||
		base.Projects[1].FieldMappings[0].TypeKey != "private-key" {
		t.Fatalf("type override did not win or normalization mutated the input: %+v", firstPage)
	}
	continuation := base
	continuation.Cursor, continuation.Limit = firstPage.NextCursor, 10
	continuation.Projects = slices.Clone(base.Projects)
	continuation.Projects[1].FieldMappings = slices.Clone(base.Projects[1].FieldMappings)
	slices.Reverse(continuation.Projects[1].FieldMappings)
	assertIDs(query(member, continuation), fallbackA.ID, defaultB.ID)
	changed := continuation
	changed.Projects = slices.Clone(continuation.Projects)
	changed.Projects[1].FieldMappings = slices.Clone(continuation.Projects[1].FieldMappings)
	changed.Projects[1].FieldMappings[0].ProjectFieldKey = "stage"
	_, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), changed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	for _, bad := range [][]workitemqueryfixture.CrossProjectRecordFieldMapping{
		{{FieldKey: "unused", ProjectFieldKey: "stage"}},
		{{FieldKey: "stage", ProjectFieldKey: "stage"}, {FieldKey: "stage", ProjectFieldKey: "second-stage"}},
		{{FieldKey: "stage", ProjectFieldKey: "stage", TypeKey: "bad type"}},
		{{FieldKey: "stage", ProjectFieldKey: "bad key", TypeKey: "release-key"}},
		make([]workitemqueryfixture.CrossProjectRecordFieldMapping, workitemqueryfixture.MaxCrossProjectRecordFieldMappings+1),
	} {
		invalid := base
		invalid.Projects = slices.Clone(base.Projects)
		invalid.Projects[1].FieldMappings = bad
		_, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")
	}

	whole := base
	whole.Limit = 10
	assertIDs(query(admin, whole), fallbackA.ID, defaultB.ID, overrideB.ID, protected.ID)
	nonMatching := workitemqueryfixture.CrossProjectRecordQueryInput{Projects: base.Projects, Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{
		TypeKeys: []string{"missing-key", "incompatible-key", "private-key", "unbound-key"}, Filter: &stageNe,
	}}
	assertIDs(query(member, nonMatching))
	nonMatching.Shared.Filter = &workitemqueryfixture.PortableFilter{FieldKey: "stage", FieldKind: "select", Operator: "is_empty"}
	assertIDs(query(member, nonMatching))
	assertIDs(query(admin, nonMatching), protectedEmpty.ID)

	noDefault := workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: second.ID, FieldMappings: []workitemqueryfixture.CrossProjectRecordFieldMapping{{FieldKey: "stage", TypeKey: "release-key", ProjectFieldKey: "release-stage"}}},
	}, Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{TypeKeys: []string{"task-key"}, Filter: &stageEq}}
	assertIDs(query(member, noDefault), fallbackB.ID)
	noFilter := noDefault
	noFilter.Shared = &workitemqueryfixture.CrossProjectRecordSharedCriteria{Search: "mapping"}
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), noFilter)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")

	installation := installViewFixtureApp(t, repo, admin, first, "带字段映射的读取应用", "viewer", []string{openplatformbiz.ApplicationScopeWorkItemsRead})
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, second.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	app := issueViewFixtureApp(t, repo, installation, nil)
	assertIDs(query(app, whole), fallbackA.ID, defaultB.ID, overrideB.ID)
	appResume := base
	appResume.Cursor = query(app, base).NextCursor
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, second.ID))
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, app), appResume)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
}
