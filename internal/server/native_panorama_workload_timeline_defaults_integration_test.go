package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaWorkloadTimelineDefaultsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	const scheduledMember, unplannedMember, unusedMember = "zhou", "chen", "fang"
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "默认排期查看组", MemberIDs: []string{viewer.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "时间轴默认视角验证")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = planningmodel.NodeScheduleModeDynamic
	policy := &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	config.Types[0].ActionPolicy = policy
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "timeline-task", Key: "timeline-task", Name: "排期任务", IsTask: true, ActionPolicy: policy})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "默认视角项目", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []string{viewer.MemberID, scheduledMember, unplannedMember, unusedMember} {
		if member != unusedMember {
			_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, member, "member")
			must(t, err)
		}
		role := "viewer"
		if member == scheduledMember || member == unplannedMember {
			role = "editor"
		}
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member, role)
		must(t, err)
	}
	teamInput := planningfixture.CreatePlanningTeamInput{Name: "规划团队", Visibility: "spaces",
		MemberIDs: []string{scheduledMember, unplannedMember, unusedMember}, SpaceIDs: []string{space.ID}}
	team, err := repo.Planning.CreatePlanningTeam(ctx, identityTestSubject(t, admin), admin.RequestID, teamInput)
	must(t, err)
	parent, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "默认视角交付事项", RoleAssignments: map[string][]string{"lead": {scheduledMember}},
	}, "")
	must(t, err)
	const day = "2026-12-08"
	plan := func(minutes int) *planningmodel.Schedule {
		return &planningmodel.Schedule{StartDate: day, DueDate: day, EstimateMinutes: &minutes}
	}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, parent.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: viewFixturePlanRootRevision(t, repo, admin, project.ID, parent.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, project.ID, parent.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: *plan(30)}}},
	})
	must(t, err)
	createTask := func(node, member, title string, schedule *planningmodel.Schedule) workitemmodel.Record {
		t.Helper()
		task, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "timeline-task", Title: title, OwnerID: parent.ID, OwnerNodeID: node, AssigneeIDs: []string{member}, Schedule: (*workitemmodel.Schedule)(schedule),
		}, "")
		must(t, err)
		return task
	}
	nodeTask := createTask("intake", scheduledMember, "节点计划组件", plan(15))
	ordinary := createTask("", scheduledMember, "常规排期", plan(35))
	blank := createTask("", scheduledMember, "有排期人员的空白任务", nil)
	partial := createTask("", scheduledMember, "有排期人员的部分排期", &planningmodel.Schedule{StartDate: day})
	otherBlank := createTask("", unplannedMember, "没有完整排期人员的空白任务", nil)
	otherPartial := createTask("", unplannedMember, "没有完整排期人员的部分排期", &planningmodel.Schedule{StartDate: day})
	defaults := viewsmodel.PanoramaWorkloadTimelineDefaults{Scope: "team", TeamIDs: []string{team.ID},
		MemberIDs: []string{unplannedMember, unusedMember, scheduledMember}, IncludeDirectSubtasks: true, IncludeUnscheduled: true,
		IncludeNodeTasks: true, OnlyScheduledMembers: true}
	settings := viewsmodel.PanoramaViewInput{Name: "默认排期视角", Visibility: "shared", SpaceID: space.ID,
		Sources:                  []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}},
		Access:                   &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: viewer.MemberID, Role: "viewer"}}},
		WorkloadTimelineDefaults: &defaults}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), settings)
	must(t, err)
	if !view.HasWorkloadTimelineDefaults || view.WorkloadTimelineDefaults == nil {
		t.Fatalf("creation did not return its active saved defaults: %+v", view)
	}
	defaults.MemberIDs = slices.Sorted(slices.Values(defaults.MemberIDs))
	assertVisibleDefaults := func(actor testworld.Actor, want viewsmodel.PanoramaWorkloadTimelineDefaults) viewsmodel.PanoramaView {
		t.Helper()
		detail, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, actor), view.ID)
		must(t, err)
		if !detail.HasWorkloadTimelineDefaults ||
			(detail.CanEdit && !reflect.DeepEqual(detail.WorkloadTimelineDefaults, &want)) {
			t.Fatalf("incorrect usable defaults for %s: %+v", actor.MemberID, detail)
		}
		return detail
	}
	assertVisibleDefaults(viewer, defaults)
	catalog, err := repo.Views.PanoramaViews(ctx, viewFixtureActor(t, viewer))
	must(t, err)
	if len(catalog) != 1 || catalog[0].ID != view.ID || !catalog[0].HasWorkloadTimelineDefaults ||
		catalog[0].WorkloadTimelineDefaults != nil {
		t.Fatalf("view catalog did not limit itself to default presence: %+v", catalog)
	}
	query := func(actor testworld.Actor, input panoramafixture.WorkloadTimelineInput) panoramafixture.PanoramaWorkloadTimeline {
		t.Helper()
		page, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, actor), view.ID, input)
		must(t, err)
		return page
	}
	saved := panoramafixture.WorkloadTimelineInput{UseViewDefaults: true, DateRange: panoramafixture.MetricDateRange{StartDate: day, EndDate: day}}
	manual := panoramafixture.WorkloadTimelineInput{Scope: "team", DateRange: saved.DateRange, TeamIDs: defaults.TeamIDs, MemberIDs: defaults.MemberIDs,
		IncludeDirectSubtasks: true, IncludeUnscheduled: true, IncludeNodeTasks: true, OnlyScheduledMembers: true}
	page := query(viewer, saved)
	if !reflect.DeepEqual(page.WorkloadTimelinePage, query(viewer, manual).WorkloadTimelinePage) || len(page.Items) != 4 || len(page.Members) != 1 {
		t.Fatalf("saved selectors did not match the equivalent explicit timeline: %+v", page)
	}
	if member := page.Members[0]; member.MemberID != scheduledMember || member.ScheduledCount != 2 || member.IncompleteCount != 1 ||
		member.UnscheduledCount != 1 || member.AllocatedMinutes == nil || *member.AllocatedMinutes != "65" {
		t.Fatalf("only-scheduled-members discarded retained work or added an unplanned member: %+v", page.Members)
	}
	seen := map[string]string{parent.ID: "scheduled", ordinary.ID: "scheduled", blank.ID: "unscheduled", partial.ID: "incomplete"}
	for _, item := range page.Items {
		if item.MemberID != scheduledMember || seen[item.RecordID] != item.ScheduleStatus ||
			(item.Kind == "node" && (len(item.NodeTasks) != 1 || item.NodeTasks[0].RecordID != nodeTask.ID)) {
			t.Fatalf("unwanted row or missing node details in saved view: %+v", item)
		}
		delete(seen, item.RecordID)
	}
	if len(seen) != 0 {
		t.Fatalf("missing retained work: %+v", seen)
	}
	without := manual
	without.OnlyScheduledMembers = false
	all := query(viewer, without)
	if len(all.Items) != 6 || len(all.Members) != 2 ||
		!slices.ContainsFunc(all.Items, func(item panoramafixture.WorkloadTimelineItem) bool { return item.RecordID == otherBlank.ID }) ||
		!slices.ContainsFunc(all.Items, func(item panoramafixture.WorkloadTimelineItem) bool { return item.RecordID == otherPartial.ID }) {
		t.Fatalf("ordinary explicit query did not retain members without scheduled work: %+v", all)
	}
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, testworld.Actor{TenantID: admin.TenantID, MemberID: unplannedMember}), view.ID, saved)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	first := saved
	first.Limit = 1
	firstPage := query(viewer, first)
	if firstPage.NextCursor == "" || len(firstPage.Items) != 1 || len(firstPage.Members) != 1 || firstPage.Members[0].ScheduledCount != 2 {
		t.Fatalf("saved pagination did not use the full filtered member scope: %+v", firstPage)
	}
	first.Cursor = firstPage.NextCursor
	if next := query(viewer, first); len(next.Items) != 1 || next.Items[0].RecordID == firstPage.Items[0].RecordID {
		t.Fatalf("saved continuation repeated or lost a work item: %+v", next)
	}
	wrongMode := manual
	wrongMode.Cursor = firstPage.NextCursor
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, wrongMode)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	defaults.OnlyScheduledMembers = false
	edit := viewsmodel.PanoramaViewEditInput{Revision: view.Revision, WorkloadTimelineDefaults: &defaults}
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, viewer), view.ID, edit)
	requireViewStatus(t, err, http.StatusForbidden)
	changed, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, edit)
	must(t, err)
	if changed.Revision == view.Revision || len(query(viewer, saved).Items) != len(all.Items) {
		t.Fatalf("saved selector update left the previous revision or scope: %+v", changed)
	}
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, edit)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, first)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	assertUnavailable := func(actor testworld.Actor) {
		t.Helper()
		detail, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, actor), view.ID)
		must(t, err)
		if detail.HasWorkloadTimelineDefaults || detail.WorkloadTimelineDefaults != nil {
			t.Fatalf("stale defaults were lost or exposed to %s: %+v", actor.MemberID, detail)
		}
		raw, err := json.Marshal(detail)
		must(t, err)
		if strings.Contains(string(raw), team.ID) || strings.Contains(string(raw), `"workloadTimelineDefaults":`) ||
			strings.Contains(string(raw), `"workloadTimelineDefaultsUnavailable":`) {
			t.Fatalf("unavailable selector details leaked: %s", raw)
		}
		_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, actor), view.ID, saved)
		requireDomainError(t, err, http.StatusConflict, "panorama_workload_defaults_unavailable")
	}
	withoutSelectors := without
	withoutSelectors.TeamIDs, withoutSelectors.MemberIDs = nil, nil
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, unusedMember))
	assertUnavailable(viewer)
	if page := query(viewer, withoutSelectors); len(page.Items) != 6 {
		t.Fatalf("unavailable defaults changed an explicit timeline: %+v", page)
	}
	current, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, admin), view.ID)
	must(t, err)
	invalid := viewsmodel.PanoramaViewEditInput{Revision: current.Revision, WorkloadTimelineDefaults: &defaults}
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_workload_defaults")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, unusedMember, "viewer")
	must(t, err)
	assertVisibleDefaults(viewer, defaults)
	updateTeam := func(visibility string, active bool) {
		t.Helper()
		updated, err := repo.Planning.UpdatePlanningTeam(ctx, identityTestSubject(t, admin), admin.RequestID, team.ID, planningfixture.UpdatePlanningTeamInput{
			Name: team.Name, Visibility: visibility, MemberIDs: team.MemberIDs, DepartmentIDs: team.DepartmentIDs,
			SpaceIDs: team.SpaceIDs, Revision: team.Revision, Active: active,
		})
		must(t, err)
		team = updated
	}
	manualBefore := query(viewer, withoutSelectors)
	pinned, err := repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, viewer), view.ID)
	must(t, err)
	updateTeam("members", true)
	assertUnavailable(viewer)
	_, err = repo.Views.PinPanoramaWorkloadView(ctx, viewFixtureActor(t, viewer), view.ID)
	requireDomainError(t, err, http.StatusConflict, "panorama_workload_defaults_unavailable")
	pins, err := repo.Views.PanoramaWorkloadViewPins(ctx, viewFixtureActor(t, viewer), space.ID)
	must(t, err)
	if len(pins) != 0 || !reflect.DeepEqual(manualBefore, query(viewer, withoutSelectors)) {
		t.Fatalf("concealed defaults changed pins or explicit timeline: %+v", pins)
	}
	assertVisibleDefaults(admin, defaults)
	updateTeam("members", false)
	assertUnavailable(admin)
	current, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, admin), view.ID)
	must(t, err)
	name := "仅修改视图名称"
	omitted := viewsmodel.PanoramaViewEditInput{Revision: current.Revision, Name: &name}
	retained, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, omitted)
	must(t, err)
	if retained.Revision == current.Revision || retained.WorkloadTimelineDefaults != nil ||
		retained.HasWorkloadTimelineDefaults {
		t.Fatalf("an omitted stale setting was dropped or disclosed: %+v", retained)
	}
	omitted.Revision = retained.Revision
	unchanged, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, omitted)
	must(t, err)
	if unchanged.Revision != retained.Revision || unchanged.WorkloadTimelineDefaults != nil ||
		unchanged.HasWorkloadTimelineDefaults {
		t.Fatalf("no-op update disclosed or rewrote unavailable defaults: %+v", unchanged)
	}
	updateTeam("spaces", true)
	assertVisibleDefaults(viewer, defaults)
	pins, err = repo.Views.PanoramaWorkloadViewPins(ctx, viewFixtureActor(t, viewer), space.ID)
	must(t, err)
	if len(pins) != 1 || !pins[0].PinnedAt.Equal(pinned.PinnedAt) {
		t.Fatalf("making a preset readable did not restore its retained pin: %+v", pins)
	}
	authorBeforeRetirement := assertVisibleDefaults(admin, defaults)
	t.Run("concurrent team retirement", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		retiring, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer retiring.Rollback()
		var blocker int
		must(t, retiring.QueryRowContext(ctx, `UPDATE tenant_planning_teams SET active=false, revision=revision+1
			WHERE (tenant_id,id)=($1,$2::text::uuid) RETURNING pg_backend_pid()`, admin.TenantID, team.ID).Scan(&blocker))
		pendingName := "等待规划团队状态的视图更新"
		submitted := viewsmodel.PanoramaViewEditInput{Revision: authorBeforeRetirement.Revision, Name: &pendingName, WorkloadTimelineDefaults: &defaults}
		result := make(chan error, 1)
		go func() {
			_, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, submitted)
			result <- err
		}()
		poll := time.NewTicker(20 * time.Millisecond)
		defer poll.Stop()
		for {
			var waiting bool
			must(t, db.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting))
			if waiting {
				break
			}
			select {
			case err := <-result:
				t.Fatalf("view save completed during an uncommitted team retirement: %v", err)
			case <-ctx.Done():
				t.Fatalf("view save did not wait for team retirement: %v", ctx.Err())
			case <-poll.C:
			}
		}
		must(t, retiring.Commit())
		select {
		case err := <-result:
			requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_workload_defaults")
		case <-ctx.Done():
			t.Fatalf("view save did not revalidate after team retirement: %v", ctx.Err())
		}
		current, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, admin), view.ID)
		must(t, err)
		if current.Revision != retained.Revision || current.Name != retained.Name || current.HasWorkloadTimelineDefaults {
			t.Fatalf("rejected concurrent view save changed the settings: %+v", current)
		}
	})
	clear := viewsmodel.PanoramaViewEditInput{Revision: retained.Revision, WorkloadTimelineDefaults: &viewsmodel.PanoramaWorkloadTimelineDefaults{}}
	cleared, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, clear)
	must(t, err)
	if cleared.Revision != retained.Revision || cleared.HasWorkloadTimelineDefaults || cleared.WorkloadTimelineDefaults != nil {
		t.Fatalf("explicit empty defaults did not clear current settings: %+v", cleared)
	}
	var persistedDefaults bool
	must(t, db.QueryRowContext(ctx, `SELECT settings ? 'workloadTimelineDefaults' FROM panorama_views WHERE (tenant_id,id)=($1,$2)`,
		admin.TenantID, view.ID).Scan(&persistedDefaults))
	if persistedDefaults {
		t.Fatal("complete administrator did not clear the stored preset")
	}
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, saved)
	requireDomainError(t, err, http.StatusConflict, "panorama_workload_defaults_unavailable")
	if page := query(viewer, withoutSelectors); len(page.Items) != 6 {
		t.Fatalf("clearing defaults changed a manual timeline: %+v", page)
	}
	assertMinimalPanoramaViewEvents(t, db, admin.TenantID, space.ID, view.ID, 4)
}
