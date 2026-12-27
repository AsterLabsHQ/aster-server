package server_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordStatusArchiveOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	qa := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	developer := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "完成状态后自动归档"})
	must(t, err)
	for _, actor := range []testworld.Actor{qa, developer} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{
		Transition: &configmodel.WorkItemActionRule{RoleIDs: []string{"qa", "developer"}},
		Archive:    &configmodel.WorkItemActionRule{RoleIDs: []string{"qa"}},
	}
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "step", Key: "step", Name: "交付工序", IsTask: true})
	definition.Workflows[0].Statuses[1].ArchiveOnEnter = true
	definition.Workflows[0].Transitions = append(definition.Workflows[0].Transitions, configmodel.ProjectWorkflowTransition{From: "closed", To: "open"})
	publish := func(config configmodel.ProjectDefinition) configmodel.ProjectConfig {
		t.Helper()
		draft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), project.ID)
		must(t, err)
		saved, err := world.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), project.ID, configmodel.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: config,
		})
		must(t, err)
		result, err := world.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
			Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
		})
		must(t, err)
		return result
	}
	_ = publish(definition)
	const open, closed = "open", "closed"
	create := func(title string) workitemmodel.Record {
		t.Helper()
		row, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "bug", Title: title, RoleAssignments: map[string][]string{"qa": {qa.MemberID}, "developer": {developer.MemberID}},
		}, "")
		must(t, err)
		return row
	}
	pinned := create("沿用归档状态的旧工作项")
	child, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "step", OwnerID: pinned.ID, Title: "尚未归档的子任务"}, "")
	must(t, err)

	// The new definition disables auto-archive and changes the current action policy.
	definition.Workflows[0].Statuses[1].ArchiveOnEnter = false
	definition.Types[0].ActionPolicy.Archive = &configmodel.WorkItemActionRule{RoleIDs: []string{"developer"}}
	_ = publish(definition)
	fresh := create("使用取消自动归档的新工作项")
	changeStatus := func(actor testworld.Actor, record workitemmodel.Record, to string) (workitemmodel.Record, error) {
		t.Helper()
		return world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &to})
	}
	archivePage := func() workitemmodel.ArchivedRecordPage {
		t.Helper()
		page, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, viewer), project.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		return page
	}
	ordinary, err := changeStatus(qa, fresh, closed)
	must(t, err)
	if ordinary.Status != closed || ordinary.ArchivedAt != nil || len(archivePage().Items) != 0 {
		t.Fatalf("new definition, without auto-archive, did not complete normally: %+v", ordinary)
	}
	application := issueReviewSubscriber(t, world.OpenPlatform, installStatusAutomationApp(t, world, owner, project), nil)

	// Capture persisted state as well as both event stores to verify rejected transitions.
	type recordArchiveSnapshot struct {
		status               string
		revision, entered    int64
		archived             bool
		audits, outboxEvents int
	}
	snapshot := func(recordID string) recordArchiveSnapshot {
		t.Helper()
		var state recordArchiveSnapshot
		must(t, db.QueryRowContext(ctx, `SELECT status,revision,COALESCE(status_entered_revision,0),archived_at IS NOT NULL,
			(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_type,resource_id)=($1,$2,'work_item',$3::uuid::text)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND payload #>> '{resource,id}' = $3::uuid::text)
			FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`, owner.TenantID, project.ID, recordID).
			Scan(&state.status, &state.revision, &state.entered, &state.archived, &state.audits, &state.outboxEvents))
		return state
	}
	assertSame := func(previous recordArchiveSnapshot) {
		t.Helper()
		if after := snapshot(pinned.ID); previous != after {
			t.Fatalf("failed transition changed record revision, occurrence, audit or outbox: %+v -> %+v", previous, after)
		}
	}
	rejectedBefore := snapshot(pinned.ID)
	_, err = changeStatus(application, pinned, closed)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = changeStatus(qa, pinned, closed)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = changeStatus(developer, pinned, closed)
	requireDomainError(t, err, http.StatusConflict, "record_archive_blocked")
	_, err = changeStatus(owner, pinned, closed)
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")
	assertSame(rejectedBefore)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, child.ID, lifecycleFixtureRevision(t, world, owner, project.ID, child.ID), true)
	must(t, err)

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_fail_status_archived_outbox
		CHECK (event_type <> 'work_item.archived') NOT VALID`)
	must(t, err)
	_, outboxError := changeStatus(owner, pinned, closed)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_fail_status_archived_outbox`)
	must(t, err)
	if outboxError == nil {
		t.Fatal("rejecting archive outbox write did not abort the status transition")
	}
	assertSame(rejectedBefore)

	archived, err := changeStatus(owner, pinned, closed)
	must(t, err)
	if archived.Status != closed || archived.Revision != pinned.Revision+1 || archived.ArchivedAt == nil {
		t.Fatalf("transition did not archive in the same revision using the pinned definition: %+v", archived)
	}
	assertArchiveTransitionEvents(t, db, owner, project.ID, archived, open, owner.MemberID)
	detail, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, archived.ID)
	must(t, err)
	if detail.ArchivedAt == nil || !detail.ArchivedAt.Equal(*archived.ArchivedAt) || detail.Status != closed {
		t.Fatalf("the archived item cannot be read: %+v", detail)
	}
	page := archivePage()
	if !slices.ContainsFunc(page.Items, func(item workitemmodel.ArchivedRecord) bool {
		return item.ID == archived.ID && item.ArchivedByMemberID == owner.MemberID && item.ArchivedAt != nil && item.ArchivedAt.Equal(*archived.ArchivedAt) && item.Status == closed && item.Revision == archived.Revision
	}) {
		t.Fatalf("auto-archived record was missing from or inconsistent in archive page: %+v", page)
	}

	restored, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, archived.ID, lifecycleFixtureRevision(t, world, owner, project.ID, archived.ID), false)
	must(t, err)
	if restored.Status != closed || restored.ArchivedAt != nil || restored.Revision != archived.Revision+1 {
		t.Fatalf("restore changed status, the pinned workflow, or unrelated state: %+v", restored)
	}
	beforeNoop := snapshot(restored.ID)
	same, err := changeStatus(developer, restored, closed)
	must(t, err)
	if same.ArchivedAt != nil || same.Status != closed || same.Revision != restored.Revision {
		t.Fatalf("unchanged status after restore re-archived or revised the item: %+v", same)
	}
	assertSame(beforeNoop)
	reopened, err := changeStatus(developer, restored, open)
	must(t, err)
	again, err := changeStatus(owner, reopened, closed)
	must(t, err)
	if reopened.ArchivedAt != nil || again.Status != closed || again.ArchivedAt == nil || again.Revision != reopened.Revision+1 {
		t.Fatalf("leaving and reentering the pinned auto-archive status did not archive a new occurrence: reopened=%+v again=%+v", reopened, again)
	}
	assertArchiveTransitionEvents(t, db, owner, project.ID, again, open, owner.MemberID)
}

func TestAutomationStatusArchiveOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "自动化归档权限")
	must(t, err)
	const flowID, open, review, closed, accepted = "review-flow", "open", "review", "closed", "accepted"
	const allowedType, restrictedType, ordinaryType = "routine", "requires-member", "ordinary"
	release := publishAPITestTemplate(t, world, owner, space.ID, configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: allowedType, Key: allowedType, Name: "允许自动归档", WorkflowIDs: []string{flowID}, DefaultWorkflowID: flowID},
			{ID: ordinaryType, Key: ordinaryType, Name: "常规完成", WorkflowIDs: []string{flowID}, DefaultWorkflowID: flowID},
			{ID: restrictedType, Key: restrictedType, Name: "仅成员归档", WorkflowIDs: []string{flowID}, DefaultWorkflowID: flowID,
				ActionPolicy: &configmodel.WorkItemActionPolicy{Archive: &configmodel.WorkItemActionRule{ProjectEditors: true}}},
		},
		Workflows: []configmodel.ProjectWorkflow{{ID: flowID, Key: flowID, Name: "验收流程", InitialStatusID: open,
			Statuses: []configmodel.WorkflowStatus{{ID: open, Name: "待处理", Category: "todo"}, {ID: review, Name: "待验收", Category: "in_progress"},
				{ID: closed, Name: "已完成并归档", Category: "done", ArchiveOnEnter: true}, {ID: accepted, Name: "已验收", Category: "done"}},
			Transitions: []configmodel.ProjectWorkflowTransition{{From: open, To: review}, {From: review, To: closed}, {From: review, To: accepted}},
		}},
	})
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "自动化归档", SpaceID: space.ID}, release)
	must(t, err)
	credential := installStatusAutomationApp(t, world, owner, project)
	createRule := func(ruleID, typeID, target string) {
		t.Helper()
		_, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, owner), project.ID, ruleID, automationmodel.AutomationRuleInput{
			Name: ruleID, InstallationID: credential.Installation.ID, Enabled: true,
			Trigger: automationmodel.AutomationTrigger{EventType: "work_item.status_changed", TypeID: typeID, StatusID: review},
			Actions: []automationmodel.AutomationAction{{Kind: "transition_status", WorkflowID: flowID, FromStatusID: review, ToStatusID: target}},
		})
		must(t, err)
	}
	const allowedRule, restrictedRule, ordinaryRule = "archival-rule", "member-only-rule", "ordinary-rule"
	createRule(allowedRule, allowedType, closed)
	createRule(restrictedRule, restrictedType, closed)
	createRule(ordinaryRule, ordinaryType, accepted)
	reviewItem := func(typeID, title string) (workitemmodel.Record, string) {
		t.Helper()
		item, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title}, "")
		must(t, err)
		target := review
		item, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &target})
		must(t, err)
		return item, statusAutomationEventID(t, db, owner, project, item, "work_item.status_changed")
	}
	allowed, allowedEvent := reviewItem(allowedType, "可由自动化验收")
	restricted, restrictedEvent := reviewItem(restrictedType, "需要成员归档")
	allowTrial, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, owner), project.ID, allowedRule, automationmodel.AutomationPreviewInput{EventID: allowedEvent})
	must(t, err)
	denyTrial, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, owner), project.ID, restrictedRule, automationmodel.AutomationPreviewInput{EventID: restrictedEvent})
	must(t, err)
	ordinary, ordinaryEvent := reviewItem(ordinaryType, "无归档的常规验收")
	ordinaryTrial, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, owner), project.ID, ordinaryRule, automationmodel.AutomationPreviewInput{EventID: ordinaryEvent})
	must(t, err)
	if allowTrial.Status != "failed" || allowTrial.ReasonCode != "record_lifecycle_topology_authority_required" ||
		denyTrial.Status != "failed" || denyTrial.ReasonCode != "record_action_forbidden" || ordinaryTrial.Status != "would_apply" {
		t.Fatalf("automation dry-run did not predict archive permissions: allowed=%+v restricted=%+v", allowTrial, denyTrial)
	}
	for _, item := range []workitemmodel.Record{allowed, restricted, ordinary} {
		current, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID)
		must(t, err)
		if current.Status != review || current.Revision != item.Revision || current.ArchivedAt != nil {
			t.Fatalf("automation preview changed a real record: %+v", current)
		}
	}
	drainAutomation(t, ctx, world)
	allowRuns, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, owner), project.ID, allowedRule, automationmodel.RecordPageQuery{})
	must(t, err)
	denyRuns, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, owner), project.ID, restrictedRule, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(allowRuns.Items) != 1 || allowRuns.Items[0].Status != "failed" || allowRuns.Items[0].EventID != allowedEvent ||
		allowRuns.Items[0].ReasonCode != "record_lifecycle_topology_authority_required" || len(denyRuns.Items) != 1 ||
		denyRuns.Items[0].Status != "failed" || denyRuns.Items[0].ReasonCode != "record_action_forbidden" || denyRuns.Items[0].EventID != restrictedEvent {
		t.Fatalf("unexpected automation receipts for archive permissions: allowed=%+v restricted=%+v", allowRuns, denyRuns)
	}
	for _, original := range []workitemmodel.Record{allowed, restricted} {
		current, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, original.ID)
		must(t, err)
		if current.Status != review || current.Revision != original.Revision || current.ArchivedAt != nil {
			t.Fatalf("denied archive committed part of the automation: %+v", current)
		}
	}
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, owner), project.ID, ordinaryRule, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "succeeded" || runs.Items[0].EventID != ordinaryEvent ||
		runs.Items[0].ResultRecordID != ordinary.ID || runs.Items[0].ID == "" {
		t.Fatalf("ordinary automation did not run: %+v", runs)
	}
	current, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, ordinary.ID)
	must(t, err)
	if current.Status != accepted || current.Revision != ordinary.Revision+1 || current.ArchivedAt != nil {
		t.Fatalf("ordinary automated transition did not remain active: %+v", current)
	}
	var attributed, archiveEvents int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE a.resource_id=$3 AND a.resource_revision=$4 AND a.actor_automation_run_id=$5
			AND a.actor_installation_id=$6 AND e.event_type='work_item.status_changed'
			AND e.payload #>> '{actor,kind}'='application' AND e.payload #>> '{actor,automationRunId}'=$5
			AND e.customer_payload #>> '{actor,kind}'='application' AND e.customer_payload #>> '{actor,automationRunId}' IS NULL),
		count(*) FILTER (WHERE e.event_type='work_item.archived')
		FROM event_outbox e JOIN audit_events a ON (a.tenant_id,a.project_id,a.id)=(e.tenant_id,e.project_id,e.event_id)
		WHERE (a.tenant_id,a.project_id)=($1,$2)`, owner.TenantID, project.ID, ordinary.ID, current.Revision,
		runs.Items[0].ID, credential.Installation.ID).Scan(&attributed, &archiveEvents))
	if attributed != 1 || archiveEvents != 0 {
		t.Fatalf("automation receipts lost private attribution or emitted denied archive events: attributed=%d archived=%d", attributed, archiveEvents)
	}
}

func assertArchiveTransitionEvents(t *testing.T, db *sql.DB, owner testworld.Actor, projectID string, record workitemmodel.Record, previousStatus, actorID string) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT e.event_type, e.position, COALESCE(a.actor_member_id, ''),
		a.details, COALESCE(e.customer_payload->'data', 'null'::jsonb)
		FROM event_outbox e JOIN audit_events a ON (a.tenant_id,a.project_id,a.id)=(e.tenant_id,e.project_id,e.event_id)
		WHERE (a.tenant_id,a.project_id,a.resource_type,a.resource_id,a.resource_revision)=($1,$2,'work_item',$3,$4)
		AND e.event_type IN ('work_item.status_changed','work_item.archived') ORDER BY e.position`, owner.TenantID, projectID, record.ID, record.Revision)
	must(t, err)
	defer rows.Close()
	type occurrence struct {
		kind, actor  string
		position     int64
		data, public json.RawMessage
	}
	var events []occurrence
	for rows.Next() {
		var event occurrence
		must(t, rows.Scan(&event.kind, &event.position, &event.actor, &event.data, &event.public))
		events = append(events, event)
	}
	must(t, rows.Err())
	if len(events) != 2 || events[0].kind != "work_item.status_changed" || events[1].kind != "work_item.archived" ||
		events[0].position >= events[1].position || events[0].actor != actorID || events[1].actor != actorID {
		t.Fatalf("missing ordered status and archive events for record %s revision %d: %+v", record.ID, record.Revision, events)
	}
	for _, data := range []json.RawMessage{events[0].data, events[0].public} {
		var status struct {
			PreviousStatus string `json:"previousStatus"`
			Status         string `json:"status"`
		}
		must(t, json.Unmarshal(data, &status))
		if status.PreviousStatus != previousStatus || status.Status != record.Status {
			t.Fatalf("status event lost the transition: %s", data)
		}
	}
	for _, data := range []json.RawMessage{events[1].data, events[1].public} {
		var archive struct {
			ArchivedAt time.Time `json:"archivedAt"`
		}
		must(t, json.Unmarshal(data, &archive))
		if record.ArchivedAt == nil || !archive.ArchivedAt.Equal(*record.ArchivedAt) {
			t.Fatalf("archive event changed lifecycle payload or timestamp: %s", data)
		}
	}
}
