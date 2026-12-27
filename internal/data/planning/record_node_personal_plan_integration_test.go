package planning_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordNodePersonalPlanOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	second := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	other := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "个人排期空间")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Fields = append(config.Fields, configmodel.ProjectField{ID: "private-note", Key: "private-note", Name: "仅验证人可见", Kind: "text"})
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "private-note", ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"}})
	config.Roles[0].Multiple = true
	config.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = planning.NodeScheduleModePerPerson
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	alternate := config.Workflows[0]
	alternate.ID, alternate.Key, alternate.Name = "alternate-flow", "alternate-flow", "替代流程"
	alternateGraph := *alternate.NodeFlow
	alternateGraph.Nodes = slices.Clone(alternateGraph.Nodes)
	alternateGraph.Nodes[0].DefaultScheduleMode = ""
	alternate.NodeFlow = &alternateGraph
	config.Workflows = append(config.Workflows, alternate)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, alternate.ID)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "负责人各自填写排期", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, member := range []testworld.Actor{first, second, other} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{Title: "多人计划", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {first.MemberID, second.MemberID}, "developer": {first.MemberID}}}, "")
	must(t, err)
	plans := repo.Planning
	read := func(actor testworld.Actor) planningfixture.RecordNodePersonalPlan {
		t.Helper()
		plan, err := plans.GetRecordNodePersonalPlan(ctx, planningActor(actor), project.ID, item.ID, "intake")
		must(t, err)
		return plan
	}
	write := func(actor testworld.Actor, previous planningfixture.RecordNodePersonalPlan, next *planningfixture.Schedule) (planningfixture.RecordNodePersonalPlan, error) {
		t.Helper()
		return plans.UpdateRecordNodePersonalPlan(ctx, planningActor(actor), project.ID, item.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
			RecordRevision: previous.RecordRevision, Revision: previous.Revision, ScheduleSet: true, Schedule: next,
		})
	}
	setMode := func(actor testworld.Actor, before planningfixture.RecordNodePersonalPlan, mode string) planningfixture.RecordNodePersonalPlan {
		t.Helper()
		updated, err := plans.UpdateRecordNodePersonalPlan(ctx, planningActor(actor), project.ID, item.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
			RecordRevision: before.RecordRevision, Revision: before.Revision, Mode: mode,
		})
		must(t, err)
		return updated
	}
	initial := read(first)
	initialSecond := read(second)
	if initial.Mode != planning.NodeScheduleModePerPerson || initial.ConfiguredMode != initial.Mode ||
		!initial.RecordRevision.Valid() || !initial.Revision.Valid() ||
		initial.RecordRevision == initialSecond.RecordRevision || initial.Revision == initialSecond.Revision ||
		!initial.CanEditOwn || !initial.CanChangeMode || initial.Summary != nil || initial.OwnSchedule != nil {
		t.Fatalf("pinned planning defaults are incorrect: %+v", initial)
	}
	if outsider := read(other); outsider.CanEditOwn || outsider.CanChangeMode {
		t.Fatalf("nonowner received schedule controls: %+v", outsider)
	}
	_, err = plans.GetRecordNodePersonalPlan(ctx, planningActor(other), project.ID, item.ID, "build")
	requireDomainError(t, err, http.StatusNotFound, "node_personal_plan_not_found")
	_, err = plans.GetRecordNodePersonalPlan(ctx, planningActor(first), project.ID, item.ID, "build")
	must(t, err)
	ownerFlow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(first), project.ID, item.ID)
	must(t, err)
	otherFlow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(other), project.ID, item.ID)
	must(t, err)
	if !requireNodeState(t, ownerFlow, "build", "inactive").CanReadPersonalPlan ||
		requireNodeState(t, otherFlow, "build", "inactive").CanReadPersonalPlan ||
		!requireNodeState(t, otherFlow, "intake", "active").CanReadPersonalPlan {
		t.Fatal("node-flow planning capability did not match the current read boundary")
	}
	hidden, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{"private-note": json.RawMessage(`"hidden correction"`)},
	})
	must(t, err)
	firstRecord, err := repo.WorkItems.Record(ctx, workItemActor(first), project.ID, item.ID)
	must(t, err)
	if _, visible := firstRecord.Values["private-note"]; visible || hidden.Revision == item.Revision ||
		string(hidden.Values["private-note"]) != `"hidden correction"` || !reflect.DeepEqual(read(first), initial) {
		t.Fatal("editing a hidden field changed the personal plan or either of its public revisions")
	}
	minutesA, minutesB := 60, 125
	scheduleA := &planningfixture.Schedule{StartDate: "2026-11-23", DueDate: "2026-11-25", EstimateMinutes: &minutesA}
	scheduleB := &planningfixture.Schedule{DueDate: "2026-11-24", EstimateMinutes: &minutesB}
	_, err = write(other, initial, scheduleA)
	requireDomainError(t, err, http.StatusForbidden, "node_personal_plan_edit_forbidden")
	_, err = write(first, initial, &planningfixture.Schedule{})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_node_personal_plan")
	one, err := write(first, initial, scheduleA)
	must(t, err)
	if one.RecordRevision != initial.RecordRevision || one.Revision == initial.Revision || one.ContributorCount != 1 ||
		one.OwnSchedule == nil || *one.OwnSchedule.EstimateMinutes != minutesA || read(second).OwnSchedule != nil {
		t.Fatalf("first schedule changed the wrong revision or exposed the wrong slot: %+v", one)
	}
	_, err = write(second, initial, scheduleB)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	_, err = write(second, initialSecond, scheduleB)
	requireDomainError(t, err, http.StatusConflict, "stale_node_personal_plan_revision")
	two, err := write(second, read(second), scheduleB)
	must(t, err)
	if two.Summary == nil || two.Summary.StartDate != "2026-11-23" || two.Summary.DueDate != "2026-11-25" ||
		*two.Summary.EstimateMinutes != 185 || two.ContributorCount != 2 || *two.OwnSchedule.EstimateMinutes != minutesB ||
		read(admin).OwnSchedule != nil || *read(first).OwnSchedule.EstimateMinutes != minutesA {
		t.Fatalf("combined projection is incorrect: %+v", two)
	}
	beforePrivateSchedule := read(first)
	shifted, err := write(second, two, &planningfixture.Schedule{StartDate: "2026-11-24", DueDate: "2026-11-25", EstimateMinutes: &minutesB})
	must(t, err)
	if shifted.Revision == two.Revision || !reflect.DeepEqual(shifted.Summary, two.Summary) ||
		!reflect.DeepEqual(read(first), beforePrivateSchedule) {
		t.Fatal("a different owner's private dates changed a caller's visible projection or CAS")
	}
	scheduleA.StartDate = "2026-11-22"
	afterWidening, err := write(first, beforePrivateSchedule, scheduleA)
	must(t, err)
	if afterWidening.Summary == nil || afterWidening.Summary.StartDate != scheduleA.StartDate ||
		afterWidening.Revision == beforePrivateSchedule.Revision {
		t.Fatalf("widening the aggregate did not change the visible plan: %+v", afterWidening)
	}
	_, err = write(second, shifted, scheduleB)
	requireDomainError(t, err, http.StatusConflict, "stale_node_personal_plan_revision")
	scopes := []string{"work_items:read", "work_items:write"}
	credential := installLinkTestApplication(t, repo, admin, project, "个人排期集成", "editor", scopes)
	application := issueEventTestPrincipal(t, repo, credential, scopes)
	app := read(application)
	if app.ContributorCount != 2 || app.OwnSchedule != nil || app.CanEditOwn || app.CanChangeMode {
		t.Fatalf("application read returned invalid scope: %+v", app)
	}
	_, err = write(application, app, scheduleB)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = plans.GetRecordNodePersonalPlan(ctx, planningActor(application), project.ID, item.ID, "build")
	requireDomainError(t, err, http.StatusNotFound, "node_personal_plan_not_found")
	legacy, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, item.ID, planningbiz.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, item.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, item.ID),
		RecordPlanSettings: planningbiz.RecordPlanSettings{NodeSchedules: []planning.RecordPlanNodeSchedule{{NodeID: "intake",
			Schedule: planningbiz.Schedule{StartDate: "2026-12-05"}}}},
	})
	must(t, err)
	if legacy.Revision != 1 || !reflect.DeepEqual(read(first), afterWidening) {
		t.Fatal("the ordinary plan save changed the personal schedule ledger")
	}
	manualOff := setMode(admin, read(admin), planning.NodeScheduleModeNodeTotal)
	if manualOff.Summary == nil || manualOff.Summary.StartDate != "2026-12-05" || manualOff.ContributorCount != 0 || manualOff.CanEditOwn {
		t.Fatalf("node-total mode mixed individual schedules into the ordinary plan: %+v", manualOff)
	}
	manualOn := setMode(first, read(first), planning.NodeScheduleModePerPerson)
	if manualOn.OwnSchedule == nil || *manualOn.OwnSchedule.EstimateMinutes != minutesA || manualOn.ContributorCount != 2 ||
		manualOn.Revision == afterWidening.Revision {
		t.Fatalf("switching mode lost the retained personal schedules: %+v", manualOn)
	}
	unchanged, err := write(first, manualOn, scheduleA)
	must(t, err)
	if unchanged.Revision != manualOn.Revision {
		t.Fatal("saving identical data advanced the personal plan revision")
	}
	secondBeforeRoleChange := read(second)
	currentRecord, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, item.ID)
	must(t, err)
	updated, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: currentRecord.Revision,
		RoleAssignments: map[string][]string{"lead": {second.MemberID}, "developer": {first.MemberID}},
	})
	must(t, err)
	if removed := read(first); removed.OwnSchedule != nil || removed.CanEditOwn || removed.ContributorCount != 1 ||
		removed.Summary == nil || *removed.Summary.EstimateMinutes != minutesB {
		t.Fatalf("removed owner still affects current projection: %+v", removed)
	}
	_, err = write(second, secondBeforeRoleChange, nil)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: updated.Revision,
		RoleAssignments: map[string][]string{"lead": {first.MemberID, second.MemberID}, "developer": {first.MemberID}},
	})
	must(t, err)
	if restored := read(first); restored.OwnSchedule == nil || restored.ContributorCount != 2 {
		t.Fatalf("restored owner lost their retained plan on the same pin: %+v", restored)
	}
	cleared, err := write(second, read(second), nil)
	must(t, err)
	if cleared.OwnSchedule != nil || cleared.ContributorCount != 1 || cleared.Summary.DueDate != scheduleA.DueDate {
		t.Fatalf("explicit clear exposed an older schedule: %+v", cleared)
	}

	projectConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	for _, workflowID := range []string{alternate.ID, config.Workflows[0].ID} {
		beforeMigration := read(first)
		currentRecord, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, item.ID)
		must(t, err)
		migration := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: projectConfig.Revision,
			Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: item.ID, ExpectedRevision: currentRecord.WorkItemRevision, TargetWorkflowID: workflowID}},
		}
		preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, migration)
		must(t, err)
		_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, migration, preview.PreviewHash)
		must(t, err)
		if migrated := read(first); migrated.Revision == beforeMigration.Revision || migrated.ContributorCount != 0 || migrated.OwnSchedule != nil {
			t.Fatalf("workflow migration revived a previous node visit: %+v", migrated)
		}
	}
	// A failure at the audit boundary must not leave an unreported plan revision.
	statement := `ALTER TABLE audit_events ADD CONSTRAINT node_personal_plan_audit_failure_test
		CHECK (event_type <> 'work_item.node_personal_plan_updated' OR request_id <> 'reject-personal-plan-audit') NOT VALID`
	_, err = db.ExecContext(ctx, statement)
	must(t, err)
	failingActor := first
	failingActor.RequestID = "reject-personal-plan-audit"
	beforeFailure := read(first)
	if _, err := write(failingActor, beforeFailure, scheduleA); err == nil || !strings.Contains(err.Error(), "node_personal_plan_audit_failure_test") {
		t.Fatalf("expected the audit constraint to fail the write: %v", err)
	}
	if after := read(first); !reflect.DeepEqual(after, beforeFailure) || after.Summary != nil {
		t.Fatalf("failed event left an unreported plan: %+v", after)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT node_personal_plan_audit_failure_test`)
	must(t, err)

	// Publishing a new mode affects new work items, but the live action policy
	// still governs writes to an existing item with an older workflow snapshot.
	nextDraft := readProjectDefinition(t, repo, admin, project.ID)
	nextDraft.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = ""
	nextDraft.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}
	nextRelease := publishPlanTemplate(t, repo, admin, space.ID, nextDraft)
	_, err = adoptPlanDefinition(ctx, repo, admin, project.ID, projectConfig.Revision, *nextRelease.Definition)
	must(t, err)
	retained := read(first)
	if retained.ConfiguredMode != planning.NodeScheduleModePerPerson || retained.CanEditOwn || retained.CanChangeMode {
		t.Fatalf("release adoption either drifted the workflow default or ignored the live update rule: %+v", retained)
	}
	_, err = write(first, retained, scheduleA)
	requireDomainError(t, err, http.StatusForbidden, "node_personal_plan_edit_forbidden")
	newItem, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{Title: "新版排期", TypeID: "delivery"}, "")
	must(t, err)
	newPlan, err := plans.GetRecordNodePersonalPlan(ctx, planningActor(admin), project.ID, newItem.ID, "intake")
	must(t, err)
	if newPlan.ConfiguredMode != planning.NodeScheduleModeNodeTotal {
		t.Fatalf("new work item did not receive the new workflow default: %+v", newPlan)
	}

	var ledger, audited, internal int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM record_node_personal_plan_revisions WHERE (tenant_id,project_id,record_id)=($1,$2,$3)),
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_id)=($1,$2,$3::uuid::text)
			AND event_type='work_item.node_personal_plan_updated'
			AND to_jsonb(resource_revision)=details->'personalPlanRevision'
			AND EXISTS (SELECT 1 FROM record_node_personal_plan_revisions p
				WHERE (p.tenant_id,p.project_id,p.record_id) = ($1,$2,$3)
				AND p.revision=resource_revision AND to_jsonb(p.record_revision)=details->'recordRevision')
			AND details - ARRAY['nodeId','personalPlanRevision','recordRevision'] = '{}'::jsonb),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)
			AND event_type='work_item.node_personal_plan_updated' AND NOT customer_visible AND customer_payload IS NULL
			AND payload#>'{resource,revision}' = payload#>'{data,personalPlanRevision}'
			AND jsonb_typeof(payload#>'{data,recordRevision}') = 'number')`,
		admin.TenantID, project.ID, item.ID).Scan(&ledger, &audited, &internal))
	if ledger != 7 || audited != ledger || internal != ledger {
		t.Fatalf("personal schedule history or internal audit was lost or leaked: ledger=%d audits=%d events=%d", ledger, audited, internal)
	}
}
