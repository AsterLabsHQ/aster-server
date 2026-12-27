package planning_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossProjectPlanDateRulePresetsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	operator := admin
	operator.RequestID = "apply-portable-date-rule-presets"
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "模板日期规则预设")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		Name: "可复用节点排期", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(admin), template.ID)
	must(t, err)
	privateGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "私有计划上级", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types[0].IsTask = true
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: "peer-task", Key: "peer-task", Name: "协作任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-owner", Key: "private-owner", Name: "私有上级", ReadGroupIDs: []string{privateGroup.ID}},
	)
	presets := []configmodel.ProjectCrossProjectDateRulePreset{
		{ID: "a-build", PeerKey: "upstream", NodeID: "build", Direction: "peer_to_local", SourceDate: "finish", TargetDate: "start"},
		{ID: "b-ship", PeerKey: "upstream", NodeID: "ship", Direction: "peer_to_local", SourceDate: "finish", TargetDate: "finish", OffsetWorkdays: 1},
		{ID: "c-handoff", PeerKey: "downstream", NodeID: "ship", Direction: "local_to_peer", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 1},
	}
	definition.Workflows[0].NodeFlow.CrossProjectDateRulePresets = presets
	publish := func() configmodel.ProjectTemplateRelease {
		t.Helper()
		draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: draft.DraftRevision, Name: draft.Name, Definition: &definition,
		})
		must(t, err)
		release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		return release
	}
	first := publish()
	createProject := func(title string, release configmodel.ProjectTemplateRelease) definitionmodel.Project {
		t.Helper()
		input := configmodel.CreateProjectInput{Name: title, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision}
		preview, err := repo.Definition.PreviewProjectCreation(ctx, definitionActorForTest(admin), input)
		must(t, err)
		if !preview.CanCreate || preview.PreviewHash == "" {
			t.Fatalf("portable presets should allow creating an empty project: %+v", preview)
		}
		input.PreviewHash = preview.PreviewHash
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), input)
		must(t, err)
		projectRecords, err := repo.ProjectRecords(ctx, workItemActor(admin), project.ID)
		must(t, err)
		if len(projectRecords) != 0 {
			t.Fatalf("publishing a scheduling preset unexpectedly created business records: %+v", projectRecords)
		}
		return project
	}
	createRecord := func(project definitionmodel.Project, kind, title string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return record
	}
	main := createProject("主交付计划", first)
	projectA, projectB := createProject("上游任务", first), createProject("下游任务", first)
	root := createRecord(main, "delivery", "交付")
	upstream := createRecord(projectA, "peer-task", "上游输入")
	downstream := createRecord(projectB, "peer-task", "下游接收")
	readPlan := func(project definitionmodel.Project, item workitemmodel.Record) planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, item.ID)
		must(t, err)
		return plan
	}
	if current := readPlan(main, root); !reflect.DeepEqual(current.CrossProjectDateRulePresets, presets) {
		t.Fatalf("plan did not project portable rules from pinned workflow: %+v", current.CrossProjectDateRulePresets)
	}
	definition.Workflows[0].NodeFlow.CrossProjectDateRulePresets[0].OffsetWorkdays = 2
	second := publish()
	newProject := createProject("采用更新模板", second)
	newRoot := createRecord(newProject, "delivery", "新版交付")
	if readPlan(newProject, newRoot).CrossProjectDateRulePresets[0].OffsetWorkdays != 2 ||
		readPlan(main, root).CrossProjectDateRulePresets[0].OffsetWorkdays != 0 {
		t.Fatal("publishing a newer workflow preset changed an existing pinned work item")
	}
	peer := func(project definitionmodel.Project, item workitemmodel.Record) planning.CrossProjectPlanEndpoint {
		return planning.CrossProjectPlanEndpoint{ProjectID: project.ID, RootRecordID: item.ID, ActivityID: "record:" + item.ID}
	}
	ship := planning.CrossProjectPlanEndpoint{ProjectID: main.ID, RootRecordID: root.ID, ActivityID: "node:" + root.ID + ":ship"}
	a, b := peer(projectA, upstream), peer(projectB, downstream)
	localRef := planning.CrossProjectPlanReference{ProjectID: main.ID, RecordID: root.ID}
	peerRef := planning.CrossProjectPlanReference{ProjectID: projectB.ID, RecordID: downstream.ID}
	input := planningbiz.ApplyRecordPlanCrossProjectDateRulePresetsInput{
		Revision: planRootRevisionFixture(t, repo, admin, main.ID, root.ID),
		Plans:    []planning.CrossProjectPlanReference{localRef, {ProjectID: projectA.ID, RecordID: upstream.ID}, peerRef},
		Bindings: []planning.RecordPlanCrossProjectDateRulePresetBinding{
			{CrossProjectPlanEndpoint: a, Key: "upstream", Revision: planActivityRevisionFixture(t, repo, admin, a.ProjectID, a.RootRecordID, a.ActivityID)},
			{CrossProjectPlanEndpoint: b, Key: "downstream", Revision: planActivityRevisionFixture(t, repo, admin, b.ProjectID, b.RootRecordID, b.ActivityID)},
		},
	}
	apply := func(actor testworld.Actor, request planningbiz.ApplyRecordPlanCrossProjectDateRulePresetsInput) (planningbiz.RecordPlanCrossProjectDateRulePresetsResult, error) {
		return repo.Planning.ApplyRecordPlanCrossProjectDateRulePresets(ctx, planningActor(actor), main.ID, root.ID, request)
	}
	list := func() []planning.CrossProjectPlanDateRule {
		t.Helper()
		result, err := repo.Planning.ListCrossProjectPlanDateRules(ctx, planningActor(admin), main.ID, root.ID, planningbiz.CrossProjectPlanDateRuleQuery{})
		must(t, err)
		return result.Items
	}
	if len(list()) != 0 {
		t.Fatal("portable presets wrote date rules before activities were bound")
	}
	missing := input
	missing.Bindings = missing.Bindings[:1]
	_, err = apply(operator, missing)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_date_rule_preset_bindings")

	credential := installLinkTestApplication(t, repo, admin, main, "预设应用身份", "editor",
		[]string{"work_items:read", "work_items:write"})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	_, err = apply(app, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")

	manualOffset := 4
	manual := planningbiz.UpdateCrossProjectPlanDateRuleInput{TargetID: b.ActivityID, Source: ship, Revision: planActivityRevisionFixture(t, repo, admin, b.ProjectID, b.RootRecordID, b.ActivityID),
		SourceDate: "finish", TargetDate: "start", OffsetWorkdays: &manualOffset, Plans: []planning.CrossProjectPlanReference{localRef, peerRef},
	}
	changed, err := repo.Planning.UpdateCrossProjectPlanDateRule(ctx, planningActor(admin), b.ProjectID, b.RootRecordID, manual)
	must(t, err)
	_, err = apply(operator, input)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	input.Bindings[1].Revision = changed.ActivityRevision
	_, err = apply(operator, input)
	requireDomainError(t, err, http.StatusConflict, "cross_project_date_rule_preset_conflict")
	if existing := list(); len(existing) != 1 || existing[0].OffsetWorkdays != manualOffset || readPlan(main, root).RecordRevision != root.Revision {
		t.Fatalf("preset conflict overwrote the manual rule or partially wrote other rules: %+v", existing)
	}
	manual.Revision, manual.Remove, manual.OffsetWorkdays, manual.Plans = changed.ActivityRevision, true, nil, nil
	removed, err := repo.Planning.UpdateCrossProjectPlanDateRule(ctx, planningActor(admin), b.ProjectID, b.RootRecordID, manual)
	must(t, err)
	input.Bindings[1].Revision = removed.ActivityRevision

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_date_preset_events
		CHECK (event_type <> 'work_item.cross_project_plan_date_rule_updated') NOT VALID`)
	must(t, err)
	if _, err := apply(operator, input); err == nil {
		t.Fatal("expected outbox failure to abort the preset changes")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_date_preset_events`)
	must(t, err)
	if len(list()) != 0 || readPlan(main, root).RecordRevision != root.Revision || readPlan(projectB, downstream).RecordRevision != removed.Revision {
		t.Fatal("failure committed rule state or revisions")
	}
	applied, err := apply(operator, input)
	must(t, err)
	if applied.ChangedCount != 3 || applied.Revision != root.Revision+1 || len(list()) != 3 || readPlan(projectB, downstream).RecordRevision != removed.Revision+1 {
		t.Fatalf("expected one revision per changed target and all three rules: %+v", applied)
	}
	input.Revision = applied.WorkItemRevision
	input.Bindings[1].Revision = planActivityRevisionFixture(t, repo, admin, b.ProjectID, b.RootRecordID, b.ActivityID)
	retry, err := apply(operator, input)
	must(t, err)
	if retry.ChangedCount != 0 || retry.Revision != applied.Revision {
		t.Fatalf("reapplying the same bindings changed plan state: %+v", retry)
	}
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events a
		JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
		WHERE a.tenant_id=$1 AND a.request_id=$2 AND a.event_type='work_item.cross_project_plan_date_rule_updated' AND NOT o.customer_visible`,
		admin.TenantID, operator.RequestID).Scan(&events))
	if events != 3 {
		t.Fatalf("expected exactly one internal event for each committed rule, got %d", events)
	}
	preview, err := repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(admin), planningbiz.CrossProjectPlanScheduleInput{Plans: input.Plans, AnchorDate: "2026-12-07", Direction: "forward"})
	must(t, err)
	var due string
	for _, plan := range preview.Plans {
		if plan.ProjectID == projectB.ID {
			due = plan.Items[0].Schedule.StartDate
		}
	}
	if due != "2026-12-11" {
		t.Fatalf("bound outgoing preset did not constrain downstream dates: %s", due)
	}

	// Direct access to a nested task is insufficient to learn that a rule exists
	// when the actor cannot read the ancestors of its pinned node plan.
	secret := createRecord(main, "private-owner", "隐私上级")
	nested, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), main.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "可单独读的子计划", OwnerID: secret.ID}, "")
	must(t, err)
	seed := planning.CrossProjectPlanReference{ProjectID: main.ID, RecordID: nested.ID}
	peerA := createRecord(projectA, "peer-task", "独立上游")
	peerB := createRecord(projectB, "peer-task", "独立下游")
	aRef, bRef := planning.CrossProjectPlanReference{ProjectID: projectA.ID, RecordID: peerA.ID}, planning.CrossProjectPlanReference{ProjectID: projectB.ID, RecordID: peerB.ID}
	a, b = peer(projectA, peerA), peer(projectB, peerB)
	_, err = repo.Planning.UpdateCrossProjectPlanDateRule(ctx, planningActor(admin), main.ID, nested.ID, planningbiz.UpdateCrossProjectPlanDateRuleInput{
		TargetID: "node:" + nested.ID + ":build", Source: a, Revision: planActivityRevisionFixture(t, repo, admin, main.ID, nested.ID, "node:"+nested.ID+":build"),
		SourceDate: "finish", TargetDate: "start", OffsetWorkdays: &manualOffset, Plans: []planning.CrossProjectPlanReference{seed, aRef},
	})
	must(t, err)
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	for _, project := range []definitionmodel.Project{main, projectA, projectB} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
	}
	_, err = repo.WorkItems.Record(ctx, workItemActor(editor), main.ID, nested.ID)
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActor(editor), main.ID, secret.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.Planning.ApplyRecordPlanCrossProjectDateRulePresets(ctx, planningActor(editor), main.ID, nested.ID, planningbiz.ApplyRecordPlanCrossProjectDateRulePresetsInput{
		Revision: planRootRevisionFixture(t, repo, editor, main.ID, nested.ID), Plans: []planning.CrossProjectPlanReference{seed, aRef, bRef},
		Bindings: []planning.RecordPlanCrossProjectDateRulePresetBinding{
			{CrossProjectPlanEndpoint: a, Key: "upstream", Revision: planActivityRevisionFixture(t, repo, editor, a.ProjectID, a.RootRecordID, a.ActivityID)},
			{CrossProjectPlanEndpoint: b, Key: "downstream", Revision: planActivityRevisionFixture(t, repo, editor, b.ProjectID, b.RootRecordID, b.ActivityID)},
		},
	})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
}
