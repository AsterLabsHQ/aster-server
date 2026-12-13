package server_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaNodeTeamWorkloadBatchesActionAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &pgfixture.QueryTrace{}
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	subject := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "团队节点动作权限批量查询")
	must(t, err)
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "团队节点阅读组", MemberIDs: []string{viewer.MemberID},
	})
	must(t, err)

	const roleType, groupType, adminType, disabledType = "team-role", "team-group", "team-admin", "team-disabled"
	definition := configmodel.ProjectDefinition{
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "查看人"},
			{ID: "developer", Key: "developer", Name: "执行人"},
		},
		Workflows: []configmodel.ProjectWorkflow{{
			ID: "delivery", Key: "delivery", Name: "单节点排期", InitialStatusID: "draft",
			Statuses: []configmodel.WorkflowStatus{
				{ID: "draft", Name: "待处理", Category: "todo"},
				{ID: "doing", Name: "处理中", Category: "in_progress"},
				{ID: "done", Name: "完成", Category: "done"},
			},
			NodeFlow: &configmodel.ProjectNodeFlow{
				StartNodeID: "build", InProgressStatusID: "doing", CompletedStatusID: "done",
				Nodes: []configmodel.ProjectWorkflowNode{{
					ID: "build", Name: "实施", Completion: "any", RoleIDs: []string{"developer"},
					DefaultScheduleMode: planningmodel.NodeScheduleModeDynamic,
				}},
			},
		}},
	}
	typeRules := []struct {
		id   string
		rule *configmodel.WorkItemActionRule
	}{
		{roleType, &configmodel.WorkItemActionRule{RoleIDs: []string{"lead"}}},
		{groupType, &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}},
		{adminType, &configmodel.WorkItemActionRule{}},
		{disabledType, nil},
	}
	for _, entry := range typeRules {
		kind := configmodel.ProjectWorkItemType{
			ID: entry.id, Key: entry.id, Name: entry.id, RoleIDs: []string{"lead", "developer"},
			WorkflowIDs: []string{"delivery"}, DefaultWorkflowID: "delivery",
		}
		if entry.rule != nil {
			kind.ActionPolicy = &configmodel.WorkItemActionPolicy{TeamWorkload: entry.rule}
		}
		definition.Types = append(definition.Types, kind)
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, definition)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "多个来源类型共用项目动作授权", SpaceID: space.ID,
	}, release)
	must(t, err)
	for _, entry := range []struct {
		actor testworld.Actor
		role  string
	}{{editor, "editor"}, {viewer, "viewer"}, {subject, "editor"}} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, entry.actor.MemberID, "member")
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, entry.actor.MemberID, entry.role)
		must(t, err)
	}

	const day = "2026-12-08"
	createScheduled := func(kind string, minutes int, lead testworld.Actor) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: kind, RoleAssignments: map[string][]string{
				"lead": {lead.MemberID}, "developer": {subject.MemberID},
			},
		}, "")
		must(t, err)
		_, err = repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, item.ID, planningbiz.UpdateRecordPlanInput{
			RecordRevision: viewFixturePlanRootRevision(t, repo, admin, project.ID, item.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, project.ID, item.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{
				NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{NodeID: "build", Schedule: planningmodel.Schedule{
					StartDate: day, DueDate: day, EstimateMinutes: &minutes,
				}}},
			},
		})
		must(t, err)
		return item
	}
	createScheduled(roleType, 20, editor)
	createScheduled(roleType, 30, editor)
	denied := createScheduled(roleType, 100, admin)
	createScheduled(groupType, 40, admin)
	createScheduled(adminType, 70, admin)
	createScheduled(disabledType, 300, admin)
	var sources []viewsmodel.PanoramaViewSource
	for _, entry := range typeRules {
		sources = append(sources, viewsmodel.PanoramaViewSource{ProjectID: project.ID, TypeID: entry.id})
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "批量动作授权", Visibility: "shared", SpaceID: space.ID, Sources: sources,
	})
	must(t, err)
	input := viewsmodel.PanoramaMetricQueryInput{
		Object: "node_team_workload", DateRange: &viewsmodel.PanoramaMetricDateRange{StartDate: day, EndDate: day},
		Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "memberId"}},
		Measures:   []viewsmodel.PanoramaMetricMeasure{{ID: "raw", Operation: "sum", ColumnID: "estimatedMinutes"}},
	}
	for _, check := range []struct {
		name    string
		actor   testworld.Actor
		rows    int64
		minutes string
	}{
		{"record role on two of three records", editor, 2, "50"},
		{"viewer with active effective group", viewer, 1, "40"},
		{"administrator needs explicitly enabled types", admin, 5, "260"},
	} {
		t.Run(check.name, func(t *testing.T) {
			var result metricsfixture.PanoramaMetricResult
			statements, err := trace.Capture(func() error {
				var err error
				result, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, check.actor), view.ID, input)
				return err
			})
			must(t, err)
			if len(result.Buckets) != 1 {
				t.Fatalf("unexpected workload scope: %+v", result.Buckets)
			}
			bucket := result.Buckets[0]
			if len(bucket.Keys) != 1 || bucket.Keys[0] == nil || *bucket.Keys[0] != subject.MemberID ||
				bucket.RowCount != check.rows || bucket.Values["raw"] == nil || *bucket.Values["raw"] != check.minutes {
				t.Fatalf("expected %d authorized rows / %s minutes for %s, got %+v", check.rows, check.minutes, subject.MemberID, bucket)
			}
			batches := 0
			for _, statement := range statements {
				if strings.Contains(statement.SQL, "SELECT kind.action_policy, COALESCE(r.created_by_member_id") {
					t.Fatalf("node workload still loaded a per-record action policy: %s", statement.SQL)
				}
				if strings.Contains(statement.SQL, "r.id=ANY($3::uuid[])") && strings.Contains(statement.SQL, "kind.action_policy->'teamWorkload'") {
					batches++
				}
			}
			if batches != 1 {
				t.Fatalf("action policy used %d statements for several types in one project", batches)
			}
		})
	}

	// The same project starts with five candidate parents. Hundreds of
	// readable rows denied by the team action still count toward its limit.
	_, err = db.ExecContext(ctx, `INSERT INTO records
		(tenant_id,project_id,id,type_id,title,status,attributes,config_revision,flow_key,created_by_member_id)
		SELECT r.tenant_id,r.project_id,('019232bc-0080-7000-8001-' || lpad(to_hex(ordinal),12,'0'))::uuid,
			r.type_id,'无团队动作授权的候选',r.status,r.attributes,r.config_revision,r.flow_key,r.created_by_member_id
		FROM records r CROSS JOIN generate_series(1,496) AS fixture(ordinal)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, admin.TenantID, project.ID, denied.ID)
	must(t, err)
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, editor), view.ID, input)
	requireDomainError(t, err, http.StatusBadRequest, "panorama_metric_object_limit")
}
