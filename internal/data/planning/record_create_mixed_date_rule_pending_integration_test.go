package planning_test

import (
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCreateWorkItemWithOutgoingDateDefaultsWaitsForAdministratorOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	creator := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "跨项目交接排期")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "peer-task", Key: "peer-task", Name: "协作任务", IsTask: true,
	})
	workflow := &definition.Workflows[0]
	workflow.NodeFlow.CrossProjectDateRulePresets = []configmodel.ProjectCrossProjectDateRulePreset{
		{ID: "input", PeerKey: "upstream", NodeID: "build", Direction: "peer_to_local", SourceDate: "finish", TargetDate: "start"},
		{ID: "handoff", PeerKey: "downstream", NodeID: "build", Direction: "local_to_peer", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 1},
	}
	release := publishPlanTemplate(t, repo, admin, space.ID, definition)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, creator.MemberID, "editor")
		must(t, err)
		return project
	}
	upstreamProject, localProject, downstreamProject := createProject("上游"), createProject("实施"), createProject("下游")
	createPeer := func(project definitionmodel.Project, title, day string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "peer-task", Title: title, Schedule: &workitemmodel.Schedule{StartDate: day, DueDate: day},
		}, "")
		must(t, err)
		return record
	}
	upstream := createPeer(upstreamProject, "提供输入", "2026-12-07")
	downstream := createPeer(downstreamProject, "接收交付", "2026-12-03")
	readRecord := func(project definitionmodel.Project, id string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.Record(ctx, workItemActor(creator), project.ID, id)
		must(t, err)
		return record
	}
	checkDates := func(schedule *workitemmodel.Schedule, day string) {
		t.Helper()
		if schedule == nil || schedule.StartDate != day || schedule.DueDate != day {
			t.Fatalf("schedule = %+v, want one day on %s", schedule, day)
		}
	}
	checkDates(readRecord(upstreamProject, upstream.ID).Schedule, "2026-12-07")
	// Prove the creator has actual write access to the existing target schedule.
	targetBefore := readRecord(downstreamProject, downstream.ID)
	targetBefore, err = repo.WorkItems.UpdateWorkItem(ctx, workItemActor(creator), downstreamProject.ID, downstream.ID, workitemmodel.UpdateWorkItemInput{
		Revision: targetBefore.WorkItemRevision,
		Schedule: &workitemmodel.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-04"},
	})
	must(t, err)
	checkDates(targetBefore.Schedule, "2026-12-04")
	upstreamEndpoint := planningmodel.CrossProjectPlanEndpoint{ProjectID: upstreamProject.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID}
	downstreamEndpoint := planningmodel.CrossProjectPlanEndpoint{ProjectID: downstreamProject.ID, RootRecordID: downstream.ID, ActivityID: "record:" + downstream.ID}
	_, err = repo.Planning.ReplaceProjectCrossProjectDateRuleBindings(ctx, planningActor(admin), localProject.ID, planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput{
		ExpectedRevision: 0,
		Bindings: []planningmodel.ProjectCrossProjectDateRuleBinding{
			{WorkflowID: workflow.ID, Key: "upstream", CrossProjectPlanEndpoint: upstreamEndpoint},
			{WorkflowID: workflow.ID, Key: "downstream", CrossProjectPlanEndpoint: downstreamEndpoint},
		},
	})
	must(t, err)

	input := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "待交接工作项"}
	const createKey = "mixed-date-defaults"
	created, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(creator), localProject.ID, input, createKey)
	must(t, err)
	if !created.WorkItemRevision.Valid() || created.Schedule != nil {
		t.Fatalf("unexpected create result before applying mixed defaults: %+v", created)
	}
	replayed, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(creator), localProject.ID, input, createKey)
	must(t, err)
	if replayed.ID != created.ID || replayed.WorkItemRevision != created.WorkItemRevision || replayed.Schedule != nil {
		t.Fatalf("create replay changed the original unscheduled result: %+v", replayed)
	}
	readLocalPlan := func(actor testworld.Actor) planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), localProject.ID, created.ID)
		must(t, err)
		return plan
	}
	readRules := func(projectID, recordID string) []planningmodel.CrossProjectPlanDateRule {
		t.Helper()
		page, err := repo.Planning.ListCrossProjectPlanDateRules(ctx, planningActor(admin), projectID, recordID, planningmodel.CrossProjectPlanDateRuleQuery{})
		must(t, err)
		return page.Items
	}
	creatorPlan := readLocalPlan(creator)
	adminPlan := readLocalPlan(admin)
	if creatorPlan.PendingCrossProjectDateRules != nil || len(creatorPlan.Settings.NodeSchedules) != 0 || len(adminPlan.Settings.NodeSchedules) != 0 {
		t.Fatal("creation exposed the pending entry to the creator or initialized a local node schedule")
	}
	if len(readRules(localProject.ID, created.ID)) != 0 || len(readRules(downstreamProject.ID, downstream.ID)) != 0 {
		t.Fatal("creation materialized some of the mixed rules before administrator confirmation")
	}
	targetAfterCreate := readRecord(downstreamProject, downstream.ID)
	checkDates(targetAfterCreate.Schedule, "2026-12-04")
	if targetAfterCreate.WorkItemRevision != targetBefore.WorkItemRevision {
		t.Fatal("creation changed the existing target work item revision")
	}
	pending := adminPlan.PendingCrossProjectDateRules
	if pending == nil || pending.NeedsReview || !pending.Revision.Valid() {
		t.Fatalf("administrator did not receive a current mixed-rule pending entry: %+v", pending)
	}

	must(t, repo.Planning.ApplyRecordPlanPendingDateRules(ctx, planningActor(admin), localProject.ID, created.ID, pending.Revision))
	applied := readLocalPlan(admin)
	if applied.PendingCrossProjectDateRules != nil || len(applied.Settings.NodeSchedules) != 1 || applied.Settings.NodeSchedules[0].NodeID != "build" {
		t.Fatalf("administrator did not apply the exact local node and clear the pending entry: %+v", applied.Settings)
	}
	checkDates((*workitemmodel.Schedule)(&applied.Settings.NodeSchedules[0].Schedule), "2026-12-08")
	checkDates(readRecord(downstreamProject, downstream.ID).Schedule, "2026-12-10")
	checkDates(readRecord(upstreamProject, upstream.ID).Schedule, "2026-12-07")
	localEndpoint := planningmodel.CrossProjectPlanEndpoint{ProjectID: localProject.ID, RootRecordID: created.ID, ActivityID: "node:" + created.ID + ":build"}
	localRules := readRules(localProject.ID, created.ID)
	upstreamRules := readRules(upstreamProject.ID, upstream.ID)
	downstreamRules := readRules(downstreamProject.ID, downstream.ID)
	if len(localRules) != 2 || len(upstreamRules) != 1 || len(downstreamRules) != 1 {
		t.Fatalf("the three plans do not project both materialized rules: %+v, %+v, %+v", localRules, upstreamRules, downstreamRules)
	}
	incoming, outgoing := upstreamRules[0], downstreamRules[0]
	if incoming.Source != upstreamEndpoint || incoming.Target != localEndpoint || incoming.OffsetWorkdays != 0 ||
		outgoing.Source != localEndpoint || outgoing.Target != downstreamEndpoint || outgoing.OffsetWorkdays != 1 ||
		incoming.SourceDate != "finish" || incoming.TargetDate != "start" || outgoing.SourceDate != "finish" || outgoing.TargetDate != "start" ||
		!slices.Contains(localRules, incoming) || !slices.Contains(localRules, outgoing) {
		t.Fatalf("plans disagree on applied incoming and outgoing rules: %+v, %+v, %+v", localRules, incoming, outgoing)
	}
}
