package store_test

import (
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestPanoramaNodeTeamWorkloadBatchesActionAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &authorizationReadTracer{}
	db := openProjectModelTestDBWithTracer(t, ctx, trace)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	subject := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "团队节点动作权限批量查询")
	must(t, err)
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "团队节点阅读组", MemberIDs: []string{viewer.MemberID},
	})
	must(t, err)

	const roleType, groupType, adminType, disabledType = "team-role", "team-group", "team-admin", "team-disabled"
	definition := store.ProjectDefinition{
		Roles: []store.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "查看人"},
			{ID: "developer", Key: "developer", Name: "执行人"},
		},
		Workflows: []store.ProjectWorkflow{{
			ID: "delivery", Key: "delivery", Name: "单节点排期", InitialStatusID: "draft",
			Statuses: []store.WorkflowStatus{
				{ID: "draft", Name: "待处理", Category: "todo"},
				{ID: "doing", Name: "处理中", Category: "in_progress"},
				{ID: "done", Name: "完成", Category: "done"},
			},
			NodeFlow: &store.ProjectNodeFlow{
				StartNodeID: "build", InProgressStatusID: "doing", CompletedStatusID: "done",
				Nodes: []store.ProjectWorkflowNode{{
					ID: "build", Name: "实施", Completion: "any", RoleIDs: []string{"developer"},
					DefaultScheduleMode: store.NodeScheduleModeDynamic,
				}},
			},
		}},
	}
	typeRules := []struct {
		id   string
		rule *store.WorkItemActionRule
	}{
		{roleType, &store.WorkItemActionRule{RoleIDs: []string{"lead"}}},
		{groupType, &store.WorkItemActionRule{GroupIDs: []string{group.ID}}},
		{adminType, &store.WorkItemActionRule{}},
		{disabledType, nil},
	}
	for _, entry := range typeRules {
		kind := store.ProjectWorkItemType{
			ID: entry.id, Key: entry.id, Name: entry.id, RoleIDs: []string{"lead", "developer"},
			WorkflowIDs: []string{"delivery"}, DefaultWorkflowID: "delivery",
		}
		if entry.rule != nil {
			kind.ActionPolicy = &store.WorkItemActionPolicy{TeamWorkload: entry.rule}
		}
		definition.Types = append(definition.Types, kind)
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "多个来源类型共用项目动作授权", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	for _, entry := range []struct {
		actor store.Principal
		role  string
	}{{editor, "editor"}, {viewer, "viewer"}, {subject, "editor"}} {
		_, err := definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, entry.actor.MemberID, "member")
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, entry.actor.MemberID, entry.role)
		must(t, err)
	}

	const day = "2026-12-08"
	createScheduled := func(kind string, minutes int, lead store.Principal) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: kind, Title: kind, RoleAssignments: map[string][]string{
				"lead": {lead.MemberID}, "developer": {subject.MemberID},
			},
		}, "")
		must(t, err)
		_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, item.ID, store.UpdateRecordPlanInput{
			RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, item.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, item.ID), RecordPlanSettings: store.RecordPlanSettings{
				NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "build", Schedule: store.Schedule{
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
	var sources []store.PanoramaViewSource
	for _, entry := range typeRules {
		sources = append(sources, store.PanoramaViewSource{ProjectID: project.ID, TypeID: entry.id})
	}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "批量动作授权", Visibility: "shared", SpaceID: space.ID, Sources: sources,
	})
	must(t, err)
	input := store.PanoramaMetricQueryInput{
		Object: "node_team_workload", DateRange: &store.PanoramaMetricDateRange{StartDate: day, EndDate: day},
		Dimensions: []store.PanoramaMetricDimension{{Kind: "column", ColumnID: "memberId"}},
		Measures:   []store.PanoramaMetricMeasure{{ID: "raw", Operation: "sum", ColumnID: "estimatedMinutes"}},
	}
	for _, check := range []struct {
		name    string
		actor   store.Principal
		rows    int64
		minutes string
	}{
		{"record role on two of three records", editor, 2, "50"},
		{"viewer with active effective group", viewer, 1, "40"},
		{"administrator needs explicitly enabled types", admin, 5, "260"},
	} {
		t.Run(check.name, func(t *testing.T) {
			var result metricsfixture.PanoramaMetricResult
			statements, err := trace.capture(func() error {
				var err error
				result, err = queryPanoramaMetrics(repo, ctx, check.actor, view.ID, input)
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
				if strings.Contains(statement.sql, "SELECT kind.action_policy, COALESCE(r.created_by_member_id") {
					t.Fatalf("node workload still loaded a per-record action policy: %s", statement.sql)
				}
				if strings.Contains(statement.sql, "r.id=ANY($3::uuid[])") && strings.Contains(statement.sql, "kind.action_policy->'teamWorkload'") {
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
	_, err = queryPanoramaMetrics(repo, ctx, editor, view.ID, input)
	requireDomainError(t, err, http.StatusBadRequest, "panorama_metric_object_limit")
}
