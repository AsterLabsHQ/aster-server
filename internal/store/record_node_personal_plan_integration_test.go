package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestRecordNodePersonalPlanOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	first := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	second := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	other := store.Principal{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "个人排期空间")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Fields = append(config.Fields, store.ProjectField{ID: "private-note", Key: "private-note", Name: "仅验证人可见", Kind: "text"})
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "private-note", ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"}})
	config.Roles[0].Multiple = true
	config.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = store.NodeScheduleModePerPerson
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	alternate := config.Workflows[0]
	alternate.ID, alternate.Key, alternate.Name = "alternate-flow", "alternate-flow", "替代流程"
	alternateGraph := *alternate.NodeFlow
	alternateGraph.Nodes = slices.Clone(alternateGraph.Nodes)
	alternateGraph.Nodes[0].DefaultScheduleMode = ""
	alternate.NodeFlow = &alternateGraph
	config.Workflows = append(config.Workflows, alternate)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, alternate.ID)
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "负责人各自填写排期", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, member := range []store.Principal{first, second, other} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: "多人计划", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {first.MemberID, second.MemberID}, "developer": {first.MemberID}}}, "")
	must(t, err)
	planning := store.PlanningForTest(repo)
	read := func(actor store.Principal) planningfixture.RecordNodePersonalPlan {
		t.Helper()
		plan, err := planning.GetRecordNodePersonalPlan(ctx, actor, project.ID, item.ID, "intake")
		must(t, err)
		return plan
	}
	write := func(actor store.Principal, previous planningfixture.RecordNodePersonalPlan, next *planningfixture.Schedule) (planningfixture.RecordNodePersonalPlan, error) {
		t.Helper()
		return planning.UpdateRecordNodePersonalPlan(ctx, actor, project.ID, item.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
			RecordRevision: previous.RecordRevision, Revision: previous.Revision, ScheduleSet: true, Schedule: next,
		})
	}
	setMode := func(actor store.Principal, before planningfixture.RecordNodePersonalPlan, mode string) planningfixture.RecordNodePersonalPlan {
		t.Helper()
		updated, err := planning.UpdateRecordNodePersonalPlan(ctx, actor, project.ID, item.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
			RecordRevision: before.RecordRevision, Revision: before.Revision, Mode: mode,
		})
		must(t, err)
		return updated
	}
	initial := read(first)
	initialSecond := read(second)
	if initial.Mode != store.NodeScheduleModePerPerson || initial.ConfiguredMode != initial.Mode ||
		!initial.RecordRevision.Valid() || !initial.Revision.Valid() ||
		initial.RecordRevision == initialSecond.RecordRevision || initial.Revision == initialSecond.Revision ||
		!initial.CanEditOwn || !initial.CanChangeMode || initial.Summary != nil || initial.OwnSchedule != nil {
		t.Fatalf("pinned planning defaults are incorrect: %+v", initial)
	}
	if outsider := read(other); outsider.CanEditOwn || outsider.CanChangeMode {
		t.Fatalf("nonowner received schedule controls: %+v", outsider)
	}
	_, err = planning.GetRecordNodePersonalPlan(ctx, other, project.ID, item.ID, "build")
	requireDomainError(t, err, http.StatusNotFound, "node_personal_plan_not_found")
	_, err = planning.GetRecordNodePersonalPlan(ctx, first, project.ID, item.ID, "build")
	must(t, err)
	ownerFlow, err := repo.RecordNodeFlow(ctx, first, project.ID, item.ID)
	must(t, err)
	otherFlow, err := repo.RecordNodeFlow(ctx, other, project.ID, item.ID)
	must(t, err)
	if !requireNodeState(t, ownerFlow, "build", "inactive").CanReadPersonalPlan ||
		requireNodeState(t, otherFlow, "build", "inactive").CanReadPersonalPlan ||
		!requireNodeState(t, otherFlow, "intake", "active").CanReadPersonalPlan {
		t.Fatal("node-flow planning capability did not match the current read boundary")
	}
	hidden, err := updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{"private-note": json.RawMessage(`"hidden correction"`)},
	})
	must(t, err)
	firstRecord, err := readWorkItemRecord(repo, ctx, first, project.ID, item.ID)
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
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, repo, admin, project, "个人排期集成", "editor", scopes)
	application := issueEventTestPrincipal(t, repo, credential, scopes)
	app := read(application)
	if app.ContributorCount != 2 || app.OwnSchedule != nil || app.CanEditOwn || app.CanChangeMode {
		t.Fatalf("application read returned invalid scope: %+v", app)
	}
	_, err = write(application, app, scheduleB)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = planning.GetRecordNodePersonalPlan(ctx, application, project.ID, item.ID, "build")
	requireDomainError(t, err, http.StatusNotFound, "node_personal_plan_not_found")
	legacy, err := store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, item.ID, store.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, item.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, item.ID),
		RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "intake",
			Schedule: store.Schedule{StartDate: "2026-12-05"}}}},
	})
	must(t, err)
	if legacy.Revision != 1 || !reflect.DeepEqual(read(first), afterWidening) {
		t.Fatal("the ordinary plan save changed the personal schedule ledger")
	}
	manualOff := setMode(admin, read(admin), store.NodeScheduleModeNodeTotal)
	if manualOff.Summary == nil || manualOff.Summary.StartDate != "2026-12-05" || manualOff.ContributorCount != 0 || manualOff.CanEditOwn {
		t.Fatalf("node-total mode mixed individual schedules into the ordinary plan: %+v", manualOff)
	}
	manualOn := setMode(first, read(first), store.NodeScheduleModePerPerson)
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
	currentRecord, err := readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
	must(t, err)
	updated, err := updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: currentRecord.Revision,
		RoleAssignments: map[string][]string{"lead": {second.MemberID}, "developer": {first.MemberID}},
	})
	must(t, err)
	if removed := read(first); removed.OwnSchedule != nil || removed.CanEditOwn || removed.ContributorCount != 1 ||
		removed.Summary == nil || *removed.Summary.EstimateMinutes != minutesB {
		t.Fatalf("removed owner still affects current projection: %+v", removed)
	}
	_, err = write(second, secondBeforeRoleChange, nil)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: updated.Revision,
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

	projectConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	for _, workflowID := range []string{alternate.ID, config.Workflows[0].ID} {
		beforeMigration := read(first)
		currentRecord, err := readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
		must(t, err)
		migration := store.RecordWorkflowMigrationInput{ExpectedConfigRevision: projectConfig.Revision,
			Records: []store.RecordWorkflowMigrationRecordInput{{RecordID: item.ID, ExpectedRevision: currentRecord.WorkItemRevision, TargetWorkflowID: workflowID}},
		}
		preview, err := previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, migration)
		must(t, err)
		_, err = applyWorkItemWorkflowMigration(repo, ctx, admin, project.ID, migration, preview.PreviewHash)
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
	nextDraft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	nextDraft.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = ""
	nextDraft.Types[0].ActionPolicy = &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{Creator: true}}
	nextRelease := publishDefinitionFixture(t, repo, admin, space.ID, nextDraft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, projectConfig.Revision, nextRelease.Revision)
	must(t, err)
	retained := read(first)
	if retained.ConfiguredMode != store.NodeScheduleModePerPerson || retained.CanEditOwn || retained.CanChangeMode {
		t.Fatalf("release adoption either drifted the workflow default or ignored the live update rule: %+v", retained)
	}
	_, err = write(first, retained, scheduleA)
	requireDomainError(t, err, http.StatusForbidden, "node_personal_plan_edit_forbidden")
	newItem, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: "新版排期", TypeID: "delivery"}, "")
	must(t, err)
	newPlan, err := planning.GetRecordNodePersonalPlan(ctx, admin, project.ID, newItem.ID, "intake")
	must(t, err)
	if newPlan.ConfiguredMode != store.NodeScheduleModeNodeTotal {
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
