package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemqueryfixture"
)

func TestCrossProjectRecordOptionMappingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	field := func(id, key, kind string, options ...store.Option) store.ProjectField {
		return store.ProjectField{ID: id, Key: key, Kind: kind, Name: key, Options: options}
	}
	kind := func(id, stageID, checksID string) store.ProjectWorkItemType {
		return store.ProjectWorkItemType{ID: id, Key: id + "-key", Name: id, FieldBindings: []store.ProjectFieldBinding{{FieldID: stageID}, {FieldID: checksID}}}
	}
	project := func(name string, configuration store.ProjectDefinition) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		configuration.Revision = 1
		release := publishDefinitionFixture(t, repo, admin, space.ID, configuration)
		result, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), result.ID, member.MemberID, "viewer")
		must(t, err)
		return result
	}
	native := project("共享选项名称", store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{kind("item-a", "stage-a", "checks-a")},
		Fields: []store.ProjectField{
			field("stage-a", "stage", "select", store.Option{ID: "native-ready", Label: "Ready"}),
			field("checks-a", "checks", "multi_select", store.Option{ID: "native-build", Label: "Build"}, store.Option{ID: "native-hold", Label: "Hold"}),
		},
	})
	const reviewers = "reviewers"
	restricted := kind("restricted-b", "stage-b", "checks-b")
	restricted.RoleIDs = []string{reviewers}
	restricted.FieldBindings[1].ReadRoleIDs = []string{reviewers}
	mapped := project("本地选项名称", store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{kind("task-b", "stage-b", "checks-b"), kind("release-b", "stage-b", "checks-b"), kind("literal-b", "stage-b", "checks-b"), restricted},
		Fields: []store.ProjectField{
			field("stage-b", "work-stage", "select", store.Option{ID: "local-ready", Label: "可发布"},
				store.Option{ID: "local-wait", Label: "搁置"}, store.Option{ID: "literal-ready", Label: "Ready"}),
			field("checks-b", "work-checks", "multi_select", store.Option{ID: "local-build", Label: "开发"},
				store.Option{ID: "literal-build", Label: "Build"}, store.Option{ID: "literal-hold", Label: "Hold"}),
		},
		Roles: []store.ProjectRoleDefinition{{ID: reviewers, Key: reviewers, Name: "审核员"}},
	})
	create := func(project store.Project, kind, name, stageField, stageOption, checksField string, checks ...string) store.Record {
		t.Helper()
		stage, err := json.Marshal(stageOption)
		must(t, err)
		values := map[string]json.RawMessage{stageField: stage}
		if len(checks) != 0 {
			values[checksField], err = json.Marshal(checks)
			must(t, err)
		}
		result, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: kind, Title: name, Values: values}, "")
		must(t, err)
		return result
	}
	nativeRow := create(native, "item-a", "native", "stage-a", "native-ready", "checks-a", "native-build", "native-hold")
	mappedRow := create(mapped, "task-b", "mapped", "stage-b", "local-ready", "checks-b", "local-build", "literal-hold")
	collision := create(mapped, "task-b", "collision", "stage-b", "literal-ready", "checks-b", "literal-build", "literal-hold")
	reversed := create(mapped, "task-b", "reversed", "stage-b", "local-wait", "checks-b", "literal-hold", "local-build")
	release := create(mapped, "release-b", "override", "stage-b", "local-wait", "checks-b")
	create(mapped, "release-b", "default does not win", "stage-b", "local-ready", "checks-b")
	literal := create(mapped, "literal-b", "literal override", "stage-b", "literal-ready", "checks-b")
	create(mapped, "literal-b", "no inherited options", "stage-b", "local-ready", "checks-b")
	private := create(mapped, "restricted-b", "private checks", "stage-b", "local-wait", "checks-b", "local-build", "literal-hold")
	stageMapping := workitemqueryfixture.CrossProjectRecordFieldMapping{FieldKey: "stage", ProjectFieldKey: "work-stage", OptionMappings: []workitemqueryfixture.CrossProjectRecordOptionMapping{
		{Label: "Waiting", ProjectLabel: "搁置"}, {Label: "Ready", ProjectLabel: "可发布"},
	}}
	overrideMapping := workitemqueryfixture.CrossProjectRecordFieldMapping{FieldKey: "stage", ProjectFieldKey: "work-stage", TypeKey: "release-b-key",
		OptionMappings: []workitemqueryfixture.CrossProjectRecordOptionMapping{{Label: "Ready", ProjectLabel: "搁置"}}}
	literalMapping := workitemqueryfixture.CrossProjectRecordFieldMapping{FieldKey: "stage", ProjectFieldKey: "work-stage", TypeKey: "literal-b-key"}
	checksMapping := workitemqueryfixture.CrossProjectRecordFieldMapping{FieldKey: "checks", ProjectFieldKey: "work-checks", OptionMappings: []workitemqueryfixture.CrossProjectRecordOptionMapping{
		{Label: "Build", ProjectLabel: "开发"},
	}}
	filter := func(key, kind, operator, value string) *workitemqueryfixture.PortableFilter {
		node := &workitemqueryfixture.PortableFilter{FieldKey: key, FieldKind: kind, Operator: operator}
		if value != "" {
			node.Value = json.RawMessage(value)
		}
		return node
	}
	queryInput := func(condition *workitemqueryfixture.PortableFilter, mappings ...workitemqueryfixture.CrossProjectRecordFieldMapping) workitemqueryfixture.CrossProjectRecordQueryInput {
		return workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{{ProjectID: native.ID}, {ProjectID: mapped.ID, FieldMappings: mappings}},
			Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{Filter: condition}}
	}
	query := func(actor store.Principal, input workitemqueryfixture.CrossProjectRecordQueryInput) workitemqueryfixture.CrossProjectRecordQueryPage {
		t.Helper()
		page, err := queryRecordsAcrossProjects(repo, ctx, actor, input)
		must(t, err)
		return page
	}
	assertIDs := func(t *testing.T, items []workitemqueryfixture.CrossProjectRecordQueryItem, want ...string) {
		t.Helper()
		ids := make([]string, 0, len(items))
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Fatalf("unexpected option mapping matches: got %v, want %v", ids, want)
		}
	}

	ready := filter("stage", "select", "eq", `"Ready"`)
	input := queryInput(ready, stageMapping, overrideMapping, literalMapping)
	assertIDs(t, query(member, input).Items, nativeRow.ID, mappedRow.ID, release.ID, literal.ID)
	input.Limit = 1
	head := query(member, input)
	if len(head.Items) != 1 || head.NextCursor == "" || stageMapping.OptionMappings[0].Label != "Waiting" {
		t.Fatalf("expected one page and unmodified caller mappings: %+v", head)
	}
	reordered := stageMapping
	reordered.OptionMappings = slices.Clone(stageMapping.OptionMappings)
	slices.Reverse(reordered.OptionMappings)
	resume := queryInput(ready, literalMapping, overrideMapping, reordered)
	resume.Cursor = head.NextCursor
	tail := query(member, resume)
	if tail.NextCursor != "" {
		t.Fatal("unexpected third page")
	}
	assertIDs(t, append(head.Items, tail.Items...), nativeRow.ID, mappedRow.ID, release.ID, literal.ID)
	reordered.OptionMappings[0].ProjectLabel = "Ready"
	_, err := queryRecordsAcrossProjects(repo, ctx, member, resume)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	choiceChecks := []struct {
		name      string
		condition *workitemqueryfixture.PortableFilter
		mapping   workitemqueryfixture.CrossProjectRecordFieldMapping
		want      []string
	}{
		{"ordered multi-select equals", filter("checks", "multi_select", "eq", `["Build","Hold"]`), checksMapping, []string{nativeRow.ID, mappedRow.ID}},
		{"ordered multi-select not equals", filter("checks", "multi_select", "ne", `["Build","Hold"]`), checksMapping, []string{collision.ID, reversed.ID}},
		{"multi-select contains", filter("checks", "multi_select", "contains", `"Build"`), checksMapping, []string{nativeRow.ID, mappedRow.ID, reversed.ID}},
		{"multi-select unchanged label", filter("checks", "multi_select", "contains", `"Hold"`), checksMapping, []string{nativeRow.ID, mappedRow.ID, collision.ID, reversed.ID}},
	}
	for _, check := range choiceChecks {
		t.Run(check.name, func(t *testing.T) {
			page, err := queryRecordsAcrossProjects(repo, t.Context(), member, queryInput(check.condition, check.mapping))
			must(t, err)
			assertIDs(t, page.Items, check.want...)
		})
	}
	assertIDs(t, query(admin, queryInput(filter("checks", "multi_select", "contains", `"Build"`), checksMapping)).Items,
		nativeRow.ID, mappedRow.ID, reversed.ID, private.ID)

	missingStage := stageMapping
	missingStage.OptionMappings = []workitemqueryfixture.CrossProjectRecordOptionMapping{{Label: "Ready", ProjectLabel: "未配置"}}
	assertIDs(t, query(member, queryInput(filter("stage", "select", "ne", `"Ready"`), missingStage)).Items)
	missingChecks := checksMapping
	missingChecks.OptionMappings = []workitemqueryfixture.CrossProjectRecordOptionMapping{{Label: "Build", ProjectLabel: "未配置"}}
	assertIDs(t, query(member, queryInput(filter("checks", "multi_select", "ne", `["Build","Hold"]`), missingChecks)).Items)
	assertIDs(t, query(member, queryInput(filter("checks", "multi_select", "contains", `"Build"`), missingChecks)).Items, nativeRow.ID)

	for _, invalidOptions := range [][]workitemqueryfixture.CrossProjectRecordOptionMapping{
		{{Label: "Ready", ProjectLabel: "发布"}, {Label: "Ready", ProjectLabel: "搁置"}},
		{{Label: "Ready", ProjectLabel: "发布"}, {Label: "Waiting", ProjectLabel: "发布"}},
		{{Label: " Ready", ProjectLabel: "发布"}}, {{Label: "Ready", ProjectLabel: "发布 "}},
		{{Label: "", ProjectLabel: "发布"}}, {{Label: strings.Repeat("字", 121), ProjectLabel: "发布"}},
		make([]workitemqueryfixture.CrossProjectRecordOptionMapping, workitemqueryfixture.MaxCrossProjectRecordOptionMappings+1),
	} {
		bad := stageMapping
		bad.OptionMappings = invalidOptions
		_, err := queryRecordsAcrossProjects(repo, ctx, member, queryInput(ready, bad))
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")
	}
	for _, condition := range []*workitemqueryfixture.PortableFilter{
		filter("stage", "select", "is_empty", ""), filter("stage", "text", "eq", `"Ready"`),
	} {
		_, err := queryRecordsAcrossProjects(repo, ctx, member, queryInput(condition, stageMapping))
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")
	}
}
