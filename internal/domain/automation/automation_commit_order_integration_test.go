package automation_test

import (
	"context"
	"testing"
	"time"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/eventkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/workitemkit"
)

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
	source, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID,
		workitemkit.CreateWorkItemInput{TypeID: "delivery", Title: "已存在的来源工作项"}, "")
	must(t, err)
	installation := installStatusAutomationApp(t, world, admin, project)
	const ruleID = "commit-order"
	input := automationkit.AutomationRuleInput{
		Name: "按提交顺序处理", Enabled: true, InstallationID: installation.Installation.ID,
		Trigger: automationkit.AutomationTrigger{EventType: "work_item.created", TypeID: "delivery"},
		Action:  automationkit.AutomationAction{Kind: "create_record", TypeID: "delivery", Title: "自动化结果"},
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
			JOIN event_relay_queue q ON (q.tenant_id,q.scope_kind,q.scope_id,q.event_id) = (o.tenant_id,'project',o.project_id,o.event_id)
			WHERE (o.tenant_id,o.project_id,o.event_id)=($1,$2,$3)`, admin.TenantID, project.ID, eventID).
			Scan(&anchor.position, &anchor.sequence))
		return anchor
	}
	stage := func(ctx context.Context) (*platformdb.ManagedTx, string) {
		t.Helper()
		transaction, err := platformdb.BeginManaged(ctx, db, nil)
		must(t, err)
		t.Cleanup(func() { _ = transaction.Rollback() })
		// Emit through the real outbox while bypassing the work-item command's
		// project lock so distinct transactions can commit in reverse order.
		event, snapshot, err := eventkit.WriteProjectEventTx(ctx, transaction.Tx, eventkit.ProjectEventWrite{
			TenantID: admin.TenantID, ProjectID: project.ID, RequestID: admin.RequestID,
			Type: input.Trigger.EventType, Actor: eventkit.ProjectEventActor{Kind: "member", MemberID: admin.MemberID},
			Resource: eventkit.ProjectEventResource{Type: "work_item", ID: source.ID, Revision: source.Revision},
			Data:     map[string]string{"typeId": source.TypeID},
		})
		must(t, err)
		if len(snapshot) == 0 {
			t.Fatal("test event did not get a customer-visible snapshot")
		}
		return transaction, event.EventID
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
			t.Fatal("worker advanced without an eligible new event")
		}
	}
	idle()
	firstCommit, secondCommit := reversePair()
	claim(created.Revision, firstCommit)
	claim(created.Revision, secondCommit)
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
	head, err := eventkit.LockProjectStream(raceCtx, fence, admin.TenantID, project.ID)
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
	pgfixture.WaitForBlockedStatement(t, raceCtx, db, fencePID, "event_relay_streams", activationDone)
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
	idle()

	// Pruning the consumed relay and outbox rows preserves the stored watermark.
	_, err = db.ExecContext(ctx, `WITH removed AS (
		DELETE FROM event_relay_queue WHERE (tenant_id,scope_kind,scope_id,event_id)=($1,'project',$2,$3)
		RETURNING event_id
	) DELETE FROM event_outbox o USING removed r WHERE (o.tenant_id,o.project_id,o.event_id)=($1,$2,r.event_id)`,
		admin.TenantID, project.ID, freshID)
	must(t, err)
	newer, newerID := stage(ctx)
	must(t, newer.Commit())
	claim(activeRevision, anchorOf(newerID))
	idle()
}
