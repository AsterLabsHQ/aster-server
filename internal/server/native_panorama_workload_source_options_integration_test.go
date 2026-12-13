package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaWorkloadSourceOptionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	scheduleReader := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "排期来源选择")
	must(t, err)
	for _, actor := range []testworld.Actor{reader, outsider} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	blank, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "空白项目", SpaceID: space.ID})
	must(t, err)
	blankConfig, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), blank.ID)
	must(t, err)
	blankOptions, err := repo.Panorama.PanoramaWorkloadSourceOptions(ctx, viewFixtureSubject(t, admin), blank.ID)
	must(t, err)
	if blankOptions.ProjectID != blank.ID || blankOptions.ProjectName != blank.Name || blankOptions.ConfigRevision != blankConfig.Revision || len(blankOptions.Types) != 0 {
		t.Fatalf("a blank project returned unexpected source options or revision: %+v", blankOptions)
	}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "授权查看保密排期字段", MemberIDs: []string{scheduleReader.MemberID},
	})
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	config.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{ProjectEditors: true}}
	const windowID, estimateID = "source-planning-window", "source-planning-minutes"
	config.Fields = append(config.Fields,
		configmodel.ProjectField{ID: windowID, Key: windowID, Name: "来源排期区间", Kind: "date_range"},
		configmodel.ProjectField{ID: estimateID, Key: estimateID, Name: "来源排期分钟", Kind: "number"})
	status := configmodel.ProjectWorkItemType{ID: "status-plan", Key: "status-plan", Name: "整体排期",
		FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: windowID}, {FieldID: estimateID}}, RoleIDs: []string{"lead"},
		OverallSchedule: &configmodel.WorkItemOverallSchedule{DateRangeFieldID: windowID, EstimateFieldID: estimateID, RoleIDs: []string{"lead"}}}
	protected := status
	protected.ID, protected.Key, protected.Name = "protected-plan", "protected-plan", "保密工时的计划"
	protected.FieldBindings = slices.Clone(status.FieldBindings)
	protected.FieldBindings[1].ReadGroupIDs = []string{group.ID}
	config.Types = append(config.Types, status, protected,
		configmodel.ProjectWorkItemType{ID: "ordinary-task", Key: "ordinary-task", Name: "普通任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "root-only", Key: "root-only", Name: "只用于展开普通任务"},
		configmodel.ProjectWorkItemType{ID: "restricted-task", Key: "restricted-task", Name: "限权限组任务", IsTask: true, ReadGroupIDs: []string{group.ID}},
		configmodel.ProjectWorkItemType{ID: "participant-task", Key: "participant-task", Name: "限参与者任务", IsTask: true, Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "retired-task", Key: "retired-task", Name: "停用任务", IsTask: true, Disabled: true})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "正式排期项目", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range []testworld.Actor{reader, scheduleReader} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	read := func(actor testworld.Actor) panoramafixture.WorkloadSourceOptions {
		t.Helper()
		result, err := repo.Panorama.PanoramaWorkloadSourceOptions(ctx, viewFixtureSubject(t, actor), project.ID)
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
	_, err = repo.Panorama.PanoramaWorkloadSourceOptions(ctx, viewFixtureSubject(t, outsider), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Panorama.PanoramaWorkloadSourceOptions(ctx, viewFixtureSubject(t, testworld.Actor{TenantID: admin.TenantID, AppID: "source-options-app"}), project.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	_, err = repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, reader), viewsmodel.PanoramaViewInput{Name: "按可选类型配置", SpaceID: space.ID, Visibility: "private",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: delivery.TypeID}},
		WorkloadTimelineDefaults: &viewsmodel.PanoramaWorkloadTimelineDefaults{
			NodeFilters: []viewsmodel.PanoramaWorkloadTimelineNodeFilter{{ProjectID: project.ID, TypeID: delivery.TypeID, NodeIDs: []string{"intake"}}},
		},
	})
	must(t, err)
	draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft.Workflows[0].NodeFlow.Nodes[0].Name = "新版受理"
	newRelease := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, newRelease)
	must(t, err)
	updated := read(reader)
	if updated.ConfigRevision <= ordinary.ConfigRevision || !slices.ContainsFunc(assertKind(updated, "delivery", "node").Nodes,
		func(node panoramafixture.WorkloadSourceNode) bool {
			return node.ID == "intake" && node.Name == "新版受理"
		}) {
		t.Fatalf("picker did not reflect adopted workflow release: %+v", updated)
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	after := read(scheduleReader)
	assertKind(after, protected.ID)
	if _, found := get(after, "restricted-task"); found {
		t.Fatal("removed type authorization remained in source options")
	}
}
