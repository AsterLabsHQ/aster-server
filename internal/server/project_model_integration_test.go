package server_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectModelOnPostgres(t *testing.T) {
	// The shared context covers fixture setup and the demo model scenario.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	projectID := schema.DemoProjectID
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	workspace, err := world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, actor), projectID)
	must(t, err)
	records, err := world.ProjectRecords(ctx, workItemActorForAPITest(t, actor), projectID)
	must(t, err)
	links, err := world.ProjectLinks(ctx, workItemActorForAPITest(t, actor), projectID, records)
	must(t, err)
	typeIDs := map[string]string{}
	for _, kind := range workspace.Types {
		typeIDs[kind.Key] = kind.ID
	}
	if len(typeIDs) < 3 || len(links) < 3 {
		t.Fatalf("incomplete seeded model: types=%v links=%v", typeIDs, links)
	}
	taskType, shotType := typeIDs["task"], typeIDs["shot"]
	recordIDs := map[string]string{}
	for _, record := range records {
		recordIDs[record.Title] = record.ID
	}
	alanID, lampID := recordIDs["阿岚"], recordIDs["油灯"]
	firstShotID, secondShotID := recordIDs["山路相遇"], recordIDs["灯下告别"]
	if taskType == "" || shotType == "" || alanID == "" || lampID == "" || firstShotID == "" || secondShotID == "" {
		t.Fatalf("missing sample work item types or records: types=%v records=%v", typeIDs, recordIDs)
	}

	_, err = world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, testworld.Actor{TenantID: "another-tenant", MemberID: actor.MemberID}), projectID)
	requireStatus(t, err, http.StatusNotFound)

	events := func() int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM event_outbox WHERE project_id = $1", projectID).Scan(&count))
		return count
	}
	before := events()
	taskInput := workitemmodel.CreateWorkItemInput{TypeID: taskType, Title: "材质检查", OwnerID: alanID, AssigneeIDs: []string{"zhou", "chen"}}
	task, err := createAPITestRecord(t, world.WorkItems, ctx, actor, projectID, taskInput, "task-create")
	must(t, err)
	again, err := createAPITestRecord(t, world.WorkItems, ctx, actor, projectID, taskInput, "task-create")
	must(t, err)
	if task.ID != again.ID || len(task.AssigneeIDs) != 2 || task.OwnerID != alanID || events() != before+1 {
		t.Fatalf("unexpected idempotency or task result: %v %v", task, again)
	}
	failedTask := taskInput
	failedTask.Title = "错误指派"
	failedTask.AssigneeIDs = []string{"missing-member"}
	if _, err := createAPITestRecord(t, world.WorkItems, ctx, actor, projectID, failedTask, ""); err == nil || events() != before+1 {
		t.Fatalf("invalid assignment did not roll back: %v", err)
	}
	var failedRows int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM records WHERE title = $1", failedTask.Title).Scan(&failedRows))
	if failedRows != 0 {
		t.Fatal("invalid assignment left a record after rollback")
	}
	status := "in_progress"
	update := workitemtx.UpdateRecordTxInput{Revision: task.Revision, Status: &status, AssigneeIDs: []string{"lin"}}
	updated, err := updateAPITestRecord(t, world.WorkItems, ctx, actor, projectID, task.ID, update)
	must(t, err)
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, actor, projectID, task.ID, update)
	requireStatus(t, err, http.StatusConflict)
	if updated.Status != status || len(updated.AssigneeIDs) != 1 || updated.AssigneeIDs[0] != "lin" {
		t.Fatalf("wrong task after update: %v", updated)
	}

	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), projectID, workitemmodel.Link{RelationID: "cast", SourceID: firstShotID, TargetID: lampID})
	var invalidCategory *errs.Error
	if !errors.As(err, &invalidCategory) || invalidCategory.Code != "invalid_link_category" {
		t.Fatalf("expected prop to be rejected as a cast member: %v", err)
	}
	newShot, err := createAPITestRecord(t, world.WorkItems, ctx, actor, projectID, workitemmodel.CreateWorkItemInput{TypeID: shotType, Title: "SH030"}, "")
	must(t, err)
	results := make(chan error, 2)
	for _, target := range []string{firstShotID, secondShotID} {
		go func() {
			_, err := world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), projectID, workitemmodel.Link{
				RelationID: "shot_reference", SourceID: newShot.ID, TargetID: target,
			})
			results <- err
		}()
	}
	succeeded := 0
	for range 2 {
		if err := <-results; err == nil {
			succeeded++
		} else {
			requireStatus(t, err, http.StatusConflict)
		}
	}
	if succeeded != 1 {
		t.Fatalf("expected one successful link, got %d", succeeded)
	}

	var matched, audits int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM audit_events WHERE project_id = $1", projectID).Scan(&audits))
	must(t, db.QueryRowContext(ctx, `
		SELECT count(*) FROM event_outbox e JOIN audit_events a ON a.id = e.event_id
		WHERE e.project_id = $1 AND e.event_type = a.event_type AND e.schema_version = 1
	`, projectID).Scan(&matched))
	if matched != events() || matched != audits {
		t.Fatalf("audit/outbox mismatch: matched=%d audits=%d outbox=%d", matched, audits, events())
	}
	var validEnvelopes int
	must(t, db.QueryRowContext(ctx, `
		SELECT count(*) FROM event_outbox
		WHERE payload->>'event_id' = event_id
		  AND payload->>'type' = event_type
		  AND payload->>'tenant_id' = tenant_id
		  AND payload->>'project_id' = project_id
		  AND (payload->>'schema_version')::integer = schema_version
		  AND payload->'resource'->>'id' IS NOT NULL
	`).Scan(&validEnvelopes))
	if validEnvelopes != matched {
		t.Fatalf("expected %d matching event envelopes, got %d", matched, validEnvelopes)
	}

	// Fail outbox insertion after the business row and audit row have been written.
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_reject_create
		CHECK (event_type <> 'work_item.created') NOT VALID`)
	must(t, err)
	const rollbackTitle = "验证事件写入失败回滚"
	_, err = createAPITestRecord(t, world.WorkItems, ctx, actor, projectID, workitemmodel.CreateWorkItemInput{TypeID: shotType, Title: rollbackTitle}, "rollback")
	if err == nil {
		t.Fatal("expected outbox insertion to fail")
	}
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM records WHERE title = $1", rollbackTitle).Scan(&failedRows))
	var auditsAfterFailure int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM audit_events WHERE project_id = $1", projectID).Scan(&auditsAfterFailure))
	if failedRows != 0 || auditsAfterFailure != audits || events() != matched {
		t.Fatal("outbox failure left a business record, audit record, or event")
	}
	_, err = db.ExecContext(ctx, "ALTER TABLE event_outbox DROP CONSTRAINT test_reject_create")
	must(t, err)
}
