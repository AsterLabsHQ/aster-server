package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/panoramafixture"
)

func TestPanoramaWorkloadSourceOptionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	scheduleReader := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	outsider := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "排期来源选择")
	must(t, err)
	for _, actor := range []store.Principal{reader, outsider} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	blank, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "空白项目", SpaceID: space.ID})
	must(t, err)
	blankConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), blank.ID)
	must(t, err)
	blankOptions, err := panoramaWorkloadSourceOptions(repo, ctx, admin, blank.ID)
	must(t, err)
	if blankOptions.ProjectID != blank.ID || blankOptions.ProjectName != blank.Name || blankOptions.ConfigRevision != blankConfig.Revision || len(blankOptions.Types) != 0 {
		t.Fatalf("a blank project returned unexpected source options or revision: %+v", blankOptions)
	}
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "授权查看保密排期字段", MemberIDs: []string{scheduleReader.MemberID},
	})
	must(t, err)
	config := nodeFlowConfiguration()
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	config.Types[0].ActionPolicy = &store.WorkItemActionPolicy{TeamWorkload: &store.WorkItemActionRule{ProjectEditors: true}}
	const windowID, estimateID = "source-planning-window", "source-planning-minutes"
	config.Fields = append(config.Fields,
		store.ProjectField{ID: windowID, Key: windowID, Name: "来源排期区间", Kind: "date_range"},
		store.ProjectField{ID: estimateID, Key: estimateID, Name: "来源排期分钟", Kind: "number"})
	status := store.ProjectWorkItemType{ID: "status-plan", Key: "status-plan", Name: "整体排期",
		FieldBindings: []store.ProjectFieldBinding{{FieldID: windowID}, {FieldID: estimateID}}, RoleIDs: []string{"lead"},
		OverallSchedule: &store.WorkItemOverallSchedule{DateRangeFieldID: windowID, EstimateFieldID: estimateID, RoleIDs: []string{"lead"}}}
	protected := status
	protected.ID, protected.Key, protected.Name = "protected-plan", "protected-plan", "保密工时的计划"
	protected.FieldBindings = slices.Clone(status.FieldBindings)
	protected.FieldBindings[1].ReadGroupIDs = []string{group.ID}
	config.Types = append(config.Types, status, protected,
		store.ProjectWorkItemType{ID: "ordinary-task", Key: "ordinary-task", Name: "普通任务", IsTask: true},
		store.ProjectWorkItemType{ID: "root-only", Key: "root-only", Name: "只用于展开普通任务"},
		store.ProjectWorkItemType{ID: "restricted-task", Key: "restricted-task", Name: "限权限组任务", IsTask: true, ReadGroupIDs: []string{group.ID}},
		store.ProjectWorkItemType{ID: "participant-task", Key: "participant-task", Name: "限参与者任务", IsTask: true, Visibility: "participants"},
		store.ProjectWorkItemType{ID: "retired-task", Key: "retired-task", Name: "停用任务", IsTask: true, Disabled: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "正式排期项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{reader, scheduleReader} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	read := func(actor store.Principal) panoramafixture.WorkloadSourceOptions {
		t.Helper()
		result, err := panoramaWorkloadSourceOptions(repo, ctx, actor, project.ID)
		must(t, err)
		if result.ProjectID != project.ID || result.ProjectName != project.Name || result.ConfigRevision < 1 {
			t.Fatalf("source options lacked stable project identity: %+v", result)
		}
		return result
	}
	get := func(result panoramafixture.WorkloadSourceOptions, id string) (panoramafixture.WorkloadSourceOption, bool) {
		for _, item := range result.Types {
			if item.TypeID == id {
				return item, true
			}
		}
		return panoramafixture.WorkloadSourceOption{}, false
	}
	assertKind := func(result panoramafixture.WorkloadSourceOptions, id string, expected ...string) panoramafixture.WorkloadSourceOption {
		t.Helper()
		item, found := get(result, id)
		if !found || !slices.Equal(item.ScheduleKinds, expected) {
			t.Fatalf("wrong capabilities for type %s: %+v", id, item)
		}
		return item
	}
	ordinary := read(reader)
	delivery := assertKind(ordinary, "delivery", "node")
	if !delivery.TeamWorkloadConfigured || !slices.ContainsFunc(delivery.Nodes, func(node panoramafixture.WorkloadSourceNode) bool {
		return node.ID == "intake" && node.Name == "受理"
	}) || slices.ContainsFunc(delivery.Nodes, func(node panoramafixture.WorkloadSourceNode) bool { return node.ID == "build" }) {
		t.Fatalf("ordinary source options omitted a public node or disclosed a restricted one: %+v", delivery)
	}
	assertKind(ordinary, status.ID, "overall")
	assertKind(ordinary, protected.ID)
	assertKind(ordinary, "ordinary-task", "task")
	assertKind(ordinary, "root-only")
	for _, id := range []string{"restricted-task", "participant-task", "retired-task"} {
		if _, found := get(ordinary, id); found {
			t.Fatalf("ordinary source options included inaccessible or disabled type %s", id)
		}
	}
	encoded, err := json.Marshal(ordinary)
	must(t, err)
	for _, hidden := range []string{group.ID, estimateID, "workflowIds", "readGroupIds"} {
		if strings.Contains(string(encoded), hidden) {
			t.Fatalf("source option metadata disclosed its underlying permission or field settings: %s", encoded)
		}
	}
	authorized := read(scheduleReader)
	assertKind(authorized, "restricted-task", "task")
	assertKind(authorized, protected.ID, "overall")
	adminOptions := read(admin)
	assertKind(adminOptions, "participant-task", "task")
	if !slices.ContainsFunc(assertKind(adminOptions, "delivery", "node").Nodes, func(node panoramafixture.WorkloadSourceNode) bool {
		return node.ID == "build" && node.Name == "实施"
	}) {
		t.Fatal("an administrator did not receive the project's protected node option")
	}
	if _, found := get(adminOptions, "retired-task"); found {
		t.Fatal("administrator should not be offered a disabled type")
	}
	_, err = panoramaWorkloadSourceOptions(repo, ctx, outsider, project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = panoramaWorkloadSourceOptions(repo, ctx, store.Principal{TenantID: admin.TenantID, AppID: "source-options-app"}, project.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	_, err = viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(reader), store.PanoramaViewInput{Name: "按可选类型配置", SpaceID: space.ID, Visibility: "private",
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: delivery.TypeID}},
		WorkloadTimelineDefaults: &store.PanoramaWorkloadTimelineDefaults{
			NodeFilters: []store.PanoramaWorkloadTimelineNodeFilter{{ProjectID: project.ID, TypeID: delivery.TypeID, NodeIDs: []string{"intake"}}},
		},
	})
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Workflows[0].NodeFlow.Nodes[0].Name = "新版受理"
	newRelease := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, ordinary.ConfigRevision, newRelease.Revision)
	must(t, err)
	updated := read(reader)
	if updated.ConfigRevision <= ordinary.ConfigRevision || !slices.ContainsFunc(assertKind(updated, "delivery", "node").Nodes,
		func(node panoramafixture.WorkloadSourceNode) bool {
			return node.ID == "intake" && node.Name == "新版受理"
		}) {
		t.Fatalf("picker did not reflect adopted workflow release: %+v", updated)
	}
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	after := read(scheduleReader)
	assertKind(after, protected.ID)
	if _, found := get(after, "restricted-task"); found {
		t.Fatal("removed type authorization remained in source options")
	}
}
