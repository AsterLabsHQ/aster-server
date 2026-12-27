package automation_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSQ6AutomationKeepsCommitOrderWithoutBlockingOtherRecordsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "Concurrent automation")
	must(t, err)
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin),
		configmodel.CreateProjectInput{Name: "Concurrent automation", SpaceID: space.ID}, configmodel.ProjectDefinition{
			Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "Delivery"}},
		})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, "zhou", "viewer")
	must(t, err)
	installation := installStatusAutomationApp(t, world, admin, project)
	const firstRule, secondRule = "first-rule", "second-rule"
	const eventType = "work_item.created"
	for _, ruleID := range []string{firstRule, secondRule} {
		_, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationRuleInput{
			Name: ruleID, InstallationID: installation.Installation.ID, Enabled: true,
			Trigger: automationmodel.AutomationTrigger{TypeID: "delivery", EventType: eventType},
			Actions: []automationmodel.AutomationAction{{Kind: "send_notification",
				Recipients:           []automationmodel.AutomationNotificationRecipient{{Kind: "record_assignees"}},
				NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "Check your work item"}}},
		})
		must(t, err)
	}
	create := func(title string) (workitemmodel.Record, string) {
		t.Helper()
		item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "delivery", Title: title, AssigneeIDs: []string{"zhou"},
		}, "")
		must(t, err)
		var eventID string
		must(t, db.QueryRowContext(ctx, `SELECT event_id FROM event_outbox
			WHERE (tenant_id,project_id,event_type)=($1,$2,$3) AND payload->'resource'->>'id'=$4`,
			admin.TenantID, project.ID, eventType, item.ID).Scan(&eventID))
		return item, eventID
	}
	blocked, firstEvent := create("Blocked source")
	peer, secondEvent := create("Other source")
	barrier, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer barrier.Rollback()
	var blocker int
	must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3) FOR NO KEY UPDATE`,
		admin.TenantID, project.ID, blocked.ID).Scan(&blocker))
	first := make(chan error, 1)
	go func() {
		advanced, err := world.Automation.RunNextAutomation(ctx)
		if err == nil && !advanced {
			err = errors.New("automation did not advance the first source")
		}
		first <- err
	}()
	pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "FROM records", first)

	probe, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	advanced, err := world.Automation.RunNextAutomation(probe)
	must(t, err)
	if advanced {
		t.Fatal("another worker overtook the consumer holding this project stream")
	}
	title := "Unrelated title committed"
	_, err = world.WorkItems.UpdateRecord(probe, workItemActor(admin), project.ID, peer.ID, workitemtx.UpdateRecordTxInput{
		Revision: peer.Revision, Title: &title,
	})
	must(t, err)
	must(t, barrier.Commit())
	must(t, <-first)

	want := []struct{ rule, event string }{
		{firstRule, firstEvent}, {secondRule, firstEvent}, {firstRule, secondEvent}, {secondRule, secondEvent},
	}
	for index, next := range want {
		if index != 0 {
			advanced, err := world.Automation.RunNextAutomation(ctx)
			must(t, err)
			if !advanced {
				t.Fatalf("no progress for rule %q event %q", next.rule, next.event)
			}
		}
		var total, exact int
		must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (
			WHERE (rule_id,trigger_event_id,status)=($3,$4,'succeeded'))
			FROM automation_runs WHERE (tenant_id,project_id)=($1,$2)`,
			admin.TenantID, project.ID, next.rule, next.event).Scan(&total, &exact))
		if total != index+1 || exact != 1 {
			t.Fatalf("step %d observed %d total and %d exact receipts for %+v", index, total, exact, next)
		}
	}
	advanced, err = world.Automation.RunNextAutomation(ctx)
	must(t, err)
	if advanced {
		t.Fatal("automation ran a duplicate after all candidates were consumed")
	}

	// A blocked record exceeds the attempt deadline. The scoped transaction
	// must release its locks and persist the retry despite the canceled context.
	timed, timedEvent := create("Slow source")
	timeOutAttempt := func() *sql.Tx {
		t.Helper()
		barrier, err := db.BeginTx(ctx, nil)
		must(t, err)
		t.Cleanup(func() { _ = barrier.Rollback() })
		var projectID string
		must(t, barrier.QueryRowContext(ctx, `SELECT id FROM projects
			WHERE (tenant_id,id)=($1,$2) FOR SHARE`, admin.TenantID, project.ID).Scan(&projectID))
		must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM records
			WHERE (tenant_id,project_id,id)=($1,$2,$3) FOR NO KEY UPDATE`,
			admin.TenantID, project.ID, timed.ID).Scan(&blocker))
		attemptContext, cancelAttempt := context.WithTimeout(ctx, 3*time.Second)
		defer cancelAttempt()
		timedResult := make(chan error, 1)
		go func() {
			_, err := world.Automation.RunNextAutomation(attemptContext)
			timedResult <- err
		}()
		pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "FROM records", timedResult)
		if err := <-timedResult; err == nil || !errors.Is(attemptContext.Err(), context.DeadlineExceeded) {
			t.Fatalf("blocked attempt returned %v with context %v", err, attemptContext.Err())
		}
		return barrier
	}
	timeoutBarrier := timeOutAttempt()
	var attempts, receipts int
	var jobKey, failureCode string
	var delayed bool
	must(t, db.QueryRowContext(ctx, `SELECT job_key, attempts, failure_code, available_at > clock_timestamp()
		FROM background_job_leases WHERE (queue_kind,tenant_id,scope_id)=('automation_event',$1,$2) AND attempts > 0`,
		admin.TenantID, project.ID).Scan(&jobKey, &attempts, &failureCode, &delayed))
	if attempts != 1 || failureCode != "automation_worker_timeout" || !delayed {
		t.Fatalf("timeout settlement attempts=%d code=%s delayed=%t", attempts, failureCode, delayed)
	}
	must(t, timeoutBarrier.Commit())
	advancePeerRule, err := world.Automation.RunNextAutomation(ctx)
	must(t, err)
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM automation_runs
		WHERE (tenant_id,project_id,rule_id,trigger_event_id,status)=($1,$2,$3,$4,'succeeded')`,
		admin.TenantID, project.ID, secondRule, timedEvent).Scan(&receipts))
	if !advancePeerRule || receipts != 1 {
		t.Fatalf("timed-out event lease stalled another rule: advanced=%t receipts=%d", advancePeerRule, receipts)
	}

	forceDue := func(attempts int) {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE background_job_leases SET attempts=$4,available_at=clock_timestamp()-interval '1 second'
			WHERE (queue_kind,tenant_id,scope_id,job_key)=('automation_event',$1,$2,$3) AND blocked_at IS NULL`,
			admin.TenantID, project.ID, jobKey, attempts)
		must(t, err)
	}
	position := func() int64 {
		t.Helper()
		var current int64
		must(t, db.QueryRowContext(ctx, `SELECT last_position FROM automation_rule_progress
			WHERE (tenant_id,project_id,rule_id)=($1,$2,$3) ORDER BY rule_revision DESC LIMIT 1`,
			admin.TenantID, project.ID, firstRule).Scan(&current))
		return current
	}
	var failedSequence int64
	must(t, db.QueryRowContext(ctx, `SELECT stream_sequence FROM event_log_positions
		WHERE (tenant_id,scope_kind,scope_id,event_id)=($1,'project',$2,$3)`,
		admin.TenantID, project.ID, timedEvent).Scan(&failedSequence))
	beforeFinal := position()
	if beforeFinal >= failedSequence {
		t.Fatalf("first rule overtook its retry: position=%d event=%d", beforeFinal, failedSequence)
	}
	forceDue(9)
	finalBarrier := timeOutAttempt()
	assertAwaitingFinalization := func() {
		t.Helper()
		var delayed, awaiting bool
		must(t, db.QueryRowContext(ctx, `SELECT attempts,failure_code,available_at>clock_timestamp(),
			blocked_at IS NULL AND lease_token IS NULL FROM background_job_leases
			WHERE (queue_kind,tenant_id,scope_id,job_key)=('automation_event',$1,$2,$3)`,
			admin.TenantID, project.ID, jobKey).Scan(&attempts, &failureCode, &delayed, &awaiting))
		if attempts != 10 || failureCode != "automation_worker_timeout" || !delayed || !awaiting || position() != beforeFinal {
			t.Fatalf("deferred terminal settlement attempts=%d code=%s delayed=%t awaiting=%t", attempts, failureCode, delayed, awaiting)
		}
	}
	assertAwaitingFinalization()
	forceDue(10)
	probeFinal, stopFinal := context.WithTimeout(ctx, 3*time.Second)
	defer stopFinal()
	if advanced, err := world.Automation.RunNextAutomation(probeFinal); advanced || err != nil {
		t.Fatalf("capped lease replayed business or advanced while the project lock was still held: %t, %v", advanced, err)
	}
	assertAwaitingFinalization()
	must(t, finalBarrier.Commit())
	forceDue(10)
	advanced, err = world.Automation.RunNextAutomation(ctx)
	must(t, err)
	var terminalBlocked bool
	must(t, db.QueryRowContext(ctx, `SELECT attempts,blocked_at IS NOT NULL AND lease_token IS NULL
		FROM background_job_leases WHERE (queue_kind,tenant_id,scope_id,job_key)=('automation_event',$1,$2,$3)`,
		admin.TenantID, project.ID, jobKey).Scan(&attempts, &terminalBlocked))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM automation_runs
		WHERE (tenant_id,project_id,rule_id,trigger_event_id)=($1,$2,$3,$4)`,
		admin.TenantID, project.ID, firstRule, timedEvent).Scan(&receipts))
	if !advanced || !terminalBlocked || attempts != 10 || position() != failedSequence || receipts != 0 {
		t.Fatalf("terminal event had advanced=%t blocked=%t attempts=%d position=%d receipts=%d", advanced, terminalBlocked, attempts, position(), receipts)
	}
}

func TestAutomationResumesInCommitOrderAcrossRuleActivationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "automation-commit-order"}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "事件提交顺序")
	must(t, err)
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin),
		configmodel.CreateProjectInput{Name: "自动化提交水位", SpaceID: space.ID}, configmodel.ProjectDefinition{
			Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}},
		})
	must(t, err)
	source, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID,
		workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "已存在的来源工作项"}, "")
	must(t, err)
	installation := installStatusAutomationApp(t, world, admin, project)
	const ruleID = "commit-order"
	input := automationmodel.AutomationRuleInput{
		Name: "按提交顺序处理", Enabled: true, InstallationID: installation.Installation.ID,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "delivery"},
		Actions: []automationmodel.AutomationAction{{Kind: "create_record", TypeID: "delivery", Title: "自动化结果"}},
	}
	created, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	must(t, err)

	type eventAnchor struct {
		id                 string
		position, sequence int64
	}
	anchorOf := func(eventID string) eventAnchor {
		t.Helper()
		anchor := eventAnchor{id: eventID}
		must(t, db.QueryRowContext(ctx, `SELECT o.position, q.stream_sequence FROM event_outbox o
			JOIN event_log_positions q ON (q.tenant_id,q.scope_kind,q.scope_id,q.event_id) = (o.tenant_id,'project',o.project_id,o.event_id)
			WHERE (o.tenant_id,o.project_id,o.event_id)=($1,$2,$3)`, admin.TenantID, project.ID, eventID).
			Scan(&anchor.position, &anchor.sequence))
		return anchor
	}
	stageWithOrigin := func(ctx context.Context, origin string) (*platformdb.ManagedTx, string) {
		t.Helper()
		transaction, err := platformdb.BeginManaged(ctx, db, nil)
		must(t, err)
		t.Cleanup(func() { _ = transaction.Rollback() })
		// Emit through the real outbox while bypassing the work-item command's
		// project lock so distinct transactions can commit in reverse order.
		data := map[string]string{"typeId": source.TypeID}
		if origin != "" {
			data["origin"] = origin
		}
		event, snapshot, err := outbox.WriteProjectEventTx(ctx, transaction.Tx, eventmodel.ProjectEventWrite{
			TenantID: admin.TenantID, ProjectID: project.ID, RequestID: admin.RequestID,
			Type: input.Trigger.EventType, Actor: eventmodel.ProjectEventActor{Kind: "member", MemberID: admin.MemberID},
			Resource: eventmodel.ProjectEventResource{Type: "work_item", ID: source.ID, Revision: source.Revision},
			Data:     data,
		}, eventmodel.CustomerFacts{TenantID: admin.TenantID, ProjectID: project.ID,
			Record: eventmodel.RecordFacts{ProjectID: project.ID, ID: source.ID, TypeID: source.TypeID, Revision: source.Revision,
				Values: map[string]json.RawMessage{}, Type: eventmodel.TypeFacts{ID: source.TypeID, Visibility: "project", ReadGroups: []string{}, Rules: []eventmodel.VisibilityRule{}}}})
		must(t, err)
		if len(snapshot) == 0 {
			t.Fatal("test event did not get a customer-visible snapshot")
		}
		return transaction, event.EventID
	}
	stage := func(ctx context.Context) (*platformdb.ManagedTx, string) {
		return stageWithOrigin(ctx, "")
	}
	reversePair := func() (eventAnchor, eventAnchor) {
		t.Helper()
		raceCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		first, firstID := stage(raceCtx)
		second, secondID := stage(raceCtx)
		must(t, second.Commit())
		must(t, first.Commit())
		earlierAllocation, laterAllocation := anchorOf(firstID), anchorOf(secondID)
		if earlierAllocation.position >= laterAllocation.position || earlierAllocation.sequence != laterAllocation.sequence+1 {
			t.Fatalf("fixture did not reverse commit order: first=%+v second=%+v", earlierAllocation, laterAllocation)
		}
		return laterAllocation, earlierAllocation
	}
	claim := func(revision int64, expected eventAnchor) {
		t.Helper()
		advanced, err := world.Automation.RunNextAutomation(ctx)
		must(t, err)
		if !advanced {
			t.Fatalf("automation did not consume stream sequence %d", expected.sequence)
		}
		var sequence int64
		var receiptCount int
		must(t, db.QueryRowContext(ctx, `SELECT progress.last_position, (SELECT count(*) FROM automation_runs run
			WHERE (run.tenant_id,run.project_id,run.rule_id,run.rule_revision) =
				(progress.tenant_id,progress.project_id,progress.rule_id,progress.rule_revision)
				AND (run.trigger_event_id,run.trigger_position,run.status)=($5,$6,'succeeded'))
			FROM automation_rule_progress progress WHERE (tenant_id,project_id,rule_id,rule_revision)=($1,$2,$3,$4)`,
			admin.TenantID, project.ID, ruleID, revision, expected.id, expected.position).Scan(&sequence, &receiptCount))
		if sequence != expected.sequence || receiptCount != 1 {
			t.Fatalf("revision %d: progress=%d, receipt count=%d, want sequence %d and one successful receipt",
				revision, sequence, receiptCount, expected.sequence)
		}
	}
	idle := func() {
		t.Helper()
		advanced, err := world.Automation.RunNextAutomation(ctx)
		must(t, err)
		if advanced {
			t.Fatal("worker advanced after draining the event log")
		}
	}
	acknowledgeExcluded := func(revision, wantSequence int64) {
		t.Helper()
		var previous int64
		must(t, db.QueryRowContext(ctx, `SELECT last_position FROM automation_rule_progress
			WHERE (tenant_id,project_id,rule_id,rule_revision)=($1,$2,$3,$4)`,
			admin.TenantID, project.ID, ruleID, revision).Scan(&previous))
		advanced, err := world.Automation.RunNextAutomation(ctx)
		must(t, err)
		if !advanced {
			t.Fatal("worker did not advance through excluded events")
		}
		var sequence int64
		var receiptsAtBoundary int
		must(t, db.QueryRowContext(ctx, `SELECT progress.last_position,
			(SELECT count(*) FROM automation_runs run
			 JOIN event_log_positions q ON (q.tenant_id,q.scope_kind,q.scope_id,q.event_id)=
				(run.tenant_id,'project',run.project_id,run.trigger_event_id)
			 WHERE (run.tenant_id,run.project_id,run.rule_id,run.rule_revision)=
				(progress.tenant_id,progress.project_id,progress.rule_id,progress.rule_revision)
			 AND q.stream_sequence > $5 AND q.stream_sequence <= $6)
			FROM automation_rule_progress progress WHERE (tenant_id,project_id,rule_id,rule_revision)=($1,$2,$3,$4)`,
			admin.TenantID, project.ID, ruleID, revision, previous, wantSequence).Scan(&sequence, &receiptsAtBoundary))
		if sequence != wantSequence || receiptsAtBoundary != 0 {
			t.Fatalf("excluded progress=%d, receipts=%d, want %d and no receipt", sequence, receiptsAtBoundary, wantSequence)
		}
	}
	acknowledgeAutomationOutput := func(revision int64) {
		t.Helper()
		var sequence int64
		must(t, db.QueryRowContext(ctx, `SELECT max(stream_sequence) FROM event_log_positions
			WHERE (tenant_id,scope_kind,scope_id,event_type)=($1,'project',$2,$3)`,
			admin.TenantID, project.ID, input.Trigger.EventType).Scan(&sequence))
		acknowledgeExcluded(revision, sequence)
	}
	idle()
	firstCommit, secondCommit := reversePair()
	claim(created.Revision, firstCommit)
	claim(created.Revision, secondCommit)
	acknowledgeAutomationOutput(created.Revision)
	idle()

	paused, err := world.Automation.PauseAutomationRule(ctx, automationActor(admin), project.ID, ruleID, created.Revision)
	must(t, err)
	_, latestPaused := reversePair()
	idle()

	raceCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	fence, err := db.BeginTx(raceCtx, nil)
	must(t, err)
	defer fence.Rollback()
	head, err := outbox.LockProjectStream(raceCtx, fence, admin.TenantID, project.ID)
	must(t, err)
	if head != latestPaused.sequence {
		t.Fatalf("stream fence read sequence %d, want %d", head, latestPaused.sequence)
	}
	var fencePID int
	must(t, fence.QueryRowContext(raceCtx, `SELECT pg_backend_pid()`).Scan(&fencePID))
	input.ExpectedRevision = paused.Revision
	activationDone := make(chan error, 1)
	go func() {
		_, err := world.Automation.PutAutomationRule(raceCtx, automationActor(admin), project.ID, ruleID, input)
		activationDone <- err
	}()
	pgfixture.WaitForBlockedStatement(t, raceCtx, db, fencePID, "event_log_streams", activationDone)
	must(t, fence.Commit())
	must(t, <-activationDone)
	activeRevision := paused.Revision + 1
	var start, progress int64
	must(t, db.QueryRowContext(ctx, `SELECT rule.start_position, progress.last_position FROM automation_rule_revisions rule
		JOIN automation_rule_progress progress ON (progress.tenant_id,progress.project_id,progress.rule_id,progress.rule_revision)
			= (rule.tenant_id,rule.project_id,rule.rule_id,rule.revision)
		WHERE (rule.tenant_id,rule.project_id,rule.rule_id,rule.revision)=($1,$2,$3,$4)`,
		admin.TenantID, project.ID, ruleID, activeRevision).Scan(&start, &progress))
	if start != latestPaused.sequence || progress != latestPaused.sequence {
		t.Fatalf("reactivation anchored at (%d,%d), want latest paused commit %d", start, progress, latestPaused.sequence)
	}
	idle()
	fresh, freshID := stage(ctx)
	must(t, fresh.Commit())
	claim(activeRevision, anchorOf(freshID))
	acknowledgeAutomationOutput(activeRevision)
	idle()

	// Pruning the consumed log positions and outbox rows preserves the stored watermark.
	_, err = db.ExecContext(ctx, `WITH removed AS (
		DELETE FROM event_log_positions WHERE (tenant_id,scope_kind,scope_id,event_id)=($1,'project',$2,$3)
		RETURNING event_id
	) DELETE FROM event_outbox o USING removed r WHERE (o.tenant_id,o.project_id,o.event_id)=($1,$2,r.event_id)`,
		admin.TenantID, project.ID, freshID)
	must(t, err)
	newer, newerID := stage(ctx)
	must(t, newer.Commit())
	claim(activeRevision, anchorOf(newerID))
	acknowledgeAutomationOutput(activeRevision)
	idle()

	// An excluded prefix must stop before the first independently eligible
	// event, even when additional excluded rows follow it.
	for _, origin := range []string{"import", "import", "", "import"} {
		transaction, _ := stageWithOrigin(ctx, origin)
		must(t, transaction.Commit())
	}
	var tail int64
	must(t, db.QueryRowContext(ctx, `SELECT max(stream_sequence) FROM event_log_positions
		WHERE (tenant_id,scope_kind,scope_id,event_type)=($1,'project',$2,$3)`,
		admin.TenantID, project.ID, input.Trigger.EventType).Scan(&tail))
	acknowledgeExcluded(activeRevision, tail-2)
	var eligibleID string
	must(t, db.QueryRowContext(ctx, `SELECT event_id FROM event_log_positions
		WHERE (tenant_id,scope_kind,scope_id,stream_sequence)=($1,'project',$2,$3)`,
		admin.TenantID, project.ID, tail-1).Scan(&eligibleID))
	claim(activeRevision, anchorOf(eligibleID))
	acknowledgeAutomationOutput(activeRevision)
	idle()

	orphan, orphanID := stage(ctx)
	must(t, orphan.Commit())
	orphanAnchor := anchorOf(orphanID)
	_, err = db.ExecContext(ctx, `DELETE FROM event_outbox WHERE (tenant_id,project_id,event_id)=($1,$2,$3)`, admin.TenantID, project.ID, orphanID)
	must(t, err)
	advanced, err := world.Automation.RunNextAutomation(ctx)
	if advanced || err == nil || !strings.Contains(err.Error(), "missing its matching outbox or audit entry") {
		t.Fatalf("an incomplete log entry must surface an error without advancing: %v, %v", advanced, err)
	}
	var jobKey string
	var attempt int
	var delayed bool
	must(t, db.QueryRowContext(ctx, `SELECT job_key, attempts, available_at > clock_timestamp()
		FROM background_job_leases WHERE (queue_kind,tenant_id,scope_id)=('automation_event',$1,$2)`,
		admin.TenantID, project.ID).Scan(&jobKey, &attempt, &delayed))
	if attempt != 1 || !delayed {
		t.Fatalf("orphan retry has attempts=%d delayed=%t, want one delayed attempt", attempt, delayed)
	}
	later, laterID := stage(ctx)
	must(t, later.Commit())
	idle()
	for n := 2; n <= 10; n++ {
		_, err := db.ExecContext(ctx, `UPDATE background_job_leases SET available_at = clock_timestamp() - interval '1 second'
			WHERE (queue_kind,tenant_id,scope_id,job_key)=('automation_event',$1,$2,$3)`,
			admin.TenantID, project.ID, jobKey)
		must(t, err)
		advanced, err := world.Automation.RunNextAutomation(ctx)
		if advanced != (n == 10) || err == nil || !strings.Contains(err.Error(), "missing its matching outbox or audit entry") {
			t.Fatalf("orphan attempt %d: advanced=%t, err=%v", n, advanced, err)
		}
	}
	var blocked bool
	var position int64
	must(t, db.QueryRowContext(ctx, `SELECT attempts, blocked_at IS NOT NULL AND lease_token IS NULL
		FROM background_job_leases WHERE (queue_kind,tenant_id,scope_id,job_key)=('automation_event',$1,$2,$3)`,
		admin.TenantID, project.ID, jobKey).Scan(&attempt, &blocked))
	must(t, db.QueryRowContext(ctx, `SELECT last_position FROM automation_rule_progress
		WHERE (tenant_id,project_id,rule_id,rule_revision)=($1,$2,$3,$4)`,
		admin.TenantID, project.ID, ruleID, activeRevision).Scan(&position))
	if attempt != 10 || !blocked || position != orphanAnchor.sequence {
		t.Fatalf("orphan attempt=%d blocked=%t position=%d, want DLQ and sequence %d", attempt, blocked, position, orphanAnchor.sequence)
	}
	claim(activeRevision, anchorOf(laterID))
	acknowledgeAutomationOutput(activeRevision)
	idle()
}
