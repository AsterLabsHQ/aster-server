package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestRecordStatusArchiveOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	qa := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	developer := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "完成状态后自动归档"})
	must(t, err)
	for _, actor := range []store.Principal{qa, developer} {
		_, err = repo.SetProjectMember(ctx, owner, project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	_, err = repo.SetProjectMember(ctx, owner, project.ID, viewer.MemberID, "viewer")
	must(t, err)
	definition := sampleSpaceConfiguration()
	definition.Types[0].ActionPolicy = &store.WorkItemActionPolicy{
		Transition: &store.WorkItemActionRule{RoleIDs: []string{"qa", "developer"}},
		Archive:    &store.WorkItemActionRule{RoleIDs: []string{"qa"}},
	}
	definition.Types = append(definition.Types, store.SpaceType{ID: "step", Key: "step", Name: "交付工序", IsTask: true})
	definition.Workflows[0].Statuses[1].ArchiveOnEnter = true
	definition.Workflows[0].Transitions = append(definition.Workflows[0].Transitions, store.SpaceWorkflowTransition{From: "closed", To: "open"})
	publish := func(config store.SpaceConfiguration) store.ProjectConfig {
		t.Helper()
		draft, err := repo.ProjectDefinitionDraft(ctx, owner, project.ID)
		must(t, err)
		saved, err := repo.SaveProjectDefinitionDraft(ctx, owner, project.ID, store.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: config,
		})
		must(t, err)
		result, err := repo.PublishProjectDefinitionDraft(ctx, owner, project.ID, store.PublishProjectDefinitionDraftInput{
			Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
		})
		must(t, err)
		return result
	}
	first := publish(definition)
	const open, closed = "open", "closed"
	create := func(title string) store.Record {
		t.Helper()
		row, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{
			TypeID: "bug", Title: title, RoleAssignments: map[string][]string{"qa": {qa.MemberID}, "developer": {developer.MemberID}},
		}, "")
		must(t, err)
		return row
	}
	pinned := create("沿用归档状态的旧工作项")
	child, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: "step", OwnerID: pinned.ID, Title: "尚未归档的子任务"}, "")
	must(t, err)
	assertProjectDefinitionOwner(t, pinned.DefinitionSource, project.ID)

	// The new definition disables auto-archive and changes the current action policy.
	definition.Workflows[0].Statuses[1].ArchiveOnEnter = false
	definition.Types[0].ActionPolicy.Archive = &store.WorkItemActionRule{RoleIDs: []string{"developer"}}
	second := publish(definition)
	fresh := create("使用取消自动归档的新工作项")
	assertProjectDefinitionOwner(t, fresh.DefinitionSource, project.ID)
	if pinned.DefinitionSource.ProjectRevision != first.Revision || fresh.DefinitionSource.ProjectRevision != second.Revision {
		t.Fatalf("fixture did not create records pinned to different definition releases: old=%+v new=%+v", pinned.DefinitionSource, fresh.DefinitionSource)
	}
	changeStatus := func(actor store.Principal, record store.Record, to string) (store.Record, error) {
		t.Helper()
		return repo.UpdateRecord(ctx, actor, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Status: &to})
	}
	archivePage := func() store.ArchivedRecordPage {
		t.Helper()
		page, err := repo.ArchivedRecords(ctx, viewer, project.ID, store.RecordPageQuery{})
		must(t, err)
		return page
	}
	ordinary, err := changeStatus(qa, fresh, closed)
	must(t, err)
	if ordinary.Status != closed || ordinary.ArchivedAt != nil || len(archivePage().Items) != 0 {
		t.Fatalf("new definition, without auto-archive, did not complete normally: %+v", ordinary)
	}
	application := issueEventTestPrincipal(t, repo, installStatusAutomationApp(t, repo, owner, project), nil)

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
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")
	assertSame(rejectedBefore)
	_, err = repo.SetRecordArchived(ctx, owner, project.ID, child.ID, child.Revision, true)
	must(t, err)

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_fail_status_archived_outbox
		CHECK (event_type <> 'work_item.archived') NOT VALID`)
	must(t, err)
	_, outboxError := changeStatus(developer, pinned, closed)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_fail_status_archived_outbox`)
	must(t, err)
	if outboxError == nil {
		t.Fatal("rejecting archive outbox write did not abort the status transition")
	}
	assertSame(rejectedBefore)

	archived, err := changeStatus(developer, pinned, closed)
	must(t, err)
	if archived.Status != closed || archived.Revision != pinned.Revision+1 || archived.ArchivedAt == nil ||
		archived.DefinitionSource == nil || archived.DefinitionSource.ProjectRevision != first.Revision {
		t.Fatalf("transition did not archive in the same revision using the pinned definition: %+v", archived)
	}
	assertArchiveTransitionEvents(t, db, owner, project.ID, archived, open, developer.MemberID)
	_, err = repo.Record(ctx, owner, project.ID, archived.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	page := archivePage()
	if !slices.ContainsFunc(page.Items, func(item store.Record) bool {
		return item.ID == archived.ID && item.ArchivedAt != nil && item.ArchivedAt.Equal(*archived.ArchivedAt) && item.Status == closed && item.Revision == archived.Revision
	}) {
		t.Fatalf("auto-archived record was missing from or inconsistent in archive page: %+v", page)
	}

	restored, err := repo.SetRecordArchived(ctx, owner, project.ID, archived.ID, archived.Revision, false)
	must(t, err)
	if restored.Status != closed || restored.ArchivedAt != nil || restored.Revision != archived.Revision+1 ||
		restored.DefinitionSource == nil || restored.DefinitionSource.ProjectRevision != first.Revision {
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
	again, err := changeStatus(developer, reopened, closed)
	must(t, err)
	if reopened.ArchivedAt != nil || again.Status != closed || again.ArchivedAt == nil || again.Revision != reopened.Revision+1 {
		t.Fatalf("leaving and reentering the pinned auto-archive status did not archive a new occurrence: reopened=%+v again=%+v", reopened, again)
	}
	assertArchiveTransitionEvents(t, db, owner, project.ID, again, open, developer.MemberID)
}

func TestAutomationStatusArchiveOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "自动化归档权限")
	must(t, err)
	const flowID, open, review, closed = "review-flow", "open", "review", "closed"
	const allowedType, restrictedType = "routine", "requires-member"
	release := publishAccessPolicyRelease(t, repo, owner, space.ID, store.SpaceConfiguration{
		Revision: 1,
		Types: []store.SpaceType{
			{ID: allowedType, Key: allowedType, Name: "允许自动归档", WorkflowIDs: []string{flowID}, DefaultWorkflowID: flowID},
			{ID: restrictedType, Key: restrictedType, Name: "仅成员归档", WorkflowIDs: []string{flowID}, DefaultWorkflowID: flowID,
				ActionPolicy: &store.WorkItemActionPolicy{Archive: &store.WorkItemActionRule{ProjectEditors: true}}},
		},
		Workflows: []store.SpaceWorkflow{{ID: flowID, Key: flowID, Name: "验收流程", InitialStatusID: open,
			Statuses: []store.WorkflowStatus{{ID: open, Name: "待处理", Category: "todo"}, {ID: review, Name: "待验收", Category: "in_progress"},
				{ID: closed, Name: "已完成", Category: "done", ArchiveOnEnter: true}},
			Transitions: []store.SpaceWorkflowTransition{{From: open, To: review}, {From: review, To: closed}},
		}},
	})
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "自动化归档", SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
	must(t, err)
	credential := installStatusAutomationApp(t, repo, owner, project)
	createRule := func(ruleID, typeID string) {
		t.Helper()
		_, err := repo.PutAutomationRule(ctx, owner, project.ID, ruleID, store.AutomationRuleInput{
			Name: ruleID, InstallationID: credential.Installation.ID, Enabled: true,
			Trigger: store.AutomationTrigger{EventType: "work_item.status_changed", TypeID: typeID, StatusID: review},
			Action:  store.AutomationAction{Kind: "transition_status", WorkflowID: flowID, FromStatusID: review, ToStatusID: closed},
		})
		must(t, err)
	}
	const allowedRule, restrictedRule = "archival-rule", "member-only-rule"
	createRule(allowedRule, allowedType)
	createRule(restrictedRule, restrictedType)
	reviewItem := func(typeID, title string) (store.Record, string) {
		t.Helper()
		item, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: typeID, Title: title}, "")
		must(t, err)
		target := review
		item, err = repo.UpdateRecord(ctx, owner, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, Status: &target})
		must(t, err)
		return item, statusAutomationEventID(t, db, owner, project, item, "work_item.status_changed")
	}
	allowed, allowedEvent := reviewItem(allowedType, "可由自动化验收")
	restricted, restrictedEvent := reviewItem(restrictedType, "需要成员归档")
	allowTrial, err := repo.PreviewAutomationRule(ctx, owner, project.ID, allowedRule, store.AutomationPreviewInput{EventID: allowedEvent})
	must(t, err)
	denyTrial, err := repo.PreviewAutomationRule(ctx, owner, project.ID, restrictedRule, store.AutomationPreviewInput{EventID: restrictedEvent})
	must(t, err)
	if allowTrial.Status != "would_apply" || denyTrial.Status != "failed" || denyTrial.ReasonCode != "record_action_forbidden" {
		t.Fatalf("automation dry-run did not predict archive permissions: allowed=%+v restricted=%+v", allowTrial, denyTrial)
	}
	for _, item := range []store.Record{allowed, restricted} {
		current, err := repo.Record(ctx, owner, project.ID, item.ID)
		must(t, err)
		if current.Status != review || current.Revision != item.Revision || current.ArchivedAt != nil {
			t.Fatalf("automation preview changed a real record: %+v", current)
		}
	}
	drainAutomation(t, ctx, repo)
	allowRuns, err := repo.ListAutomationRuns(ctx, owner, project.ID, allowedRule, store.RecordPageQuery{})
	must(t, err)
	denyRuns, err := repo.ListAutomationRuns(ctx, owner, project.ID, restrictedRule, store.RecordPageQuery{})
	must(t, err)
	if len(allowRuns.Items) != 1 || allowRuns.Items[0].Status != "succeeded" || allowRuns.Items[0].EventID != allowedEvent ||
		allowRuns.Items[0].ResultRecordID != allowed.ID || allowRuns.Items[0].ID == "" || len(denyRuns.Items) != 1 ||
		denyRuns.Items[0].Status != "failed" || denyRuns.Items[0].ReasonCode != "record_action_forbidden" || denyRuns.Items[0].EventID != restrictedEvent {
		t.Fatalf("unexpected automation receipts for archive permissions: allowed=%+v restricted=%+v", allowRuns, denyRuns)
	}
	denied, err := repo.Record(ctx, owner, project.ID, restricted.ID)
	must(t, err)
	if denied.Status != review || denied.Revision != restricted.Revision || denied.ArchivedAt != nil {
		t.Fatalf("denied archive committed part of the automation action: %+v", denied)
	}
	page, err := repo.ArchivedRecords(ctx, owner, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != allowed.ID || page.Items[0].Status != closed || page.Items[0].Revision != allowed.Revision+1 ||
		page.Items[0].ArchivedAt == nil {
		t.Fatalf("approved automation did not archive with one write: %+v", page)
	}
	archived := page.Items[0]
	assertArchiveTransitionEvents(t, db, owner, project.ID, archived, review, "")
	var attributed, rejectedWrites int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE a.resource_id=$3 AND a.resource_revision=$4 AND a.actor_automation_run_id=$5
			AND a.actor_installation_id=$6 AND e.payload #>> '{actor,kind}'='application'
			AND e.payload #>> '{actor,automationRunId}'=$5 AND e.customer_payload #>> '{actor,kind}'='application'
			AND e.customer_payload #>> '{actor,automationRunId}' IS NULL),
		count(*) FILTER (WHERE a.resource_id=$7 AND a.resource_revision>$8)
		FROM event_outbox e JOIN audit_events a ON (a.tenant_id,a.project_id,a.id)=(e.tenant_id,e.project_id,e.event_id)
		WHERE (a.tenant_id,a.project_id)=($1,$2) AND (a.resource_id=$3 OR a.resource_id=$7)
		AND e.event_type IN ('work_item.status_changed','work_item.archived')`, owner.TenantID, project.ID, archived.ID, archived.Revision,
		allowRuns.Items[0].ID, credential.Installation.ID, denied.ID, denied.Revision).Scan(&attributed, &rejectedWrites))
	if attributed != 2 || rejectedWrites != 0 {
		t.Fatalf("automation archive events lost exact private actor lineage or emitted denied side effects: attributed=%d denied=%d", attributed, rejectedWrites)
	}
}

func assertArchiveTransitionEvents(t *testing.T, db *sql.DB, owner store.Principal, projectID string, record store.Record, previousStatus, actorID string) {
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
