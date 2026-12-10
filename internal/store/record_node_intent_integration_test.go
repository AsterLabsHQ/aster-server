package store_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestRecordNodeIntentAtomicGroupAndGrantABAOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	owner := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "节点提交测试")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types = append(definition.Types, store.ProjectWorkItemType{ID: "wbs-task", Key: "wbs-task", Name: "任务", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	newProject := func(name string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return project
	}
	target, source := newProject("目标"), newProject("隐藏上游")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), target.ID, owner.MemberID, "editor")
	must(t, err)
	newRecord := func(title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, target.ID, store.CreateRecordInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": {owner.MemberID}, "qa": {owner.MemberID}}}, "")
		must(t, err)
		return record
	}
	first, last := newRecord("先应用"), newRecord("后应用")
	if first.ID > last.ID {
		first, last = last, first
	}
	upstream, err := createRecordForTest(repo, ctx, admin, source.ID, store.CreateRecordInput{TypeID: "wbs-task", Title: "前置"}, "")
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, owner, source.ID, upstream.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, target.ID, last.ID, store.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + last.ID + ":intake", Revision: planActivityRevisionFixture(t, repo, admin, target.ID, last.ID, "node:"+last.ID+":intake"), Kind: "finish_to_finish",
		Predecessor: store.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID},
	})
	must(t, err)
	itemFor := func(record store.Record) store.RecordBatchNodeActionItem {
		t.Helper()
		flow, _, err := store.NodeSubmissionProjectionForTest(ctx, db, owner, target.ID, record.ID, notificationfixture.MemberNotification{})
		must(t, err)
		node := requireNodeState(t, flow, "intake", "active")
		if !node.CanSubmit || !node.SubmissionRevision.Valid() {
			t.Fatalf("assigned member lost submission scope: %+v", node)
		}
		return store.RecordBatchNodeActionItem{ID: record.ID, NodeID: node.NodeID, RecordNodeActionInput: store.RecordNodeActionInput{
			Revision: node.SubmissionRevision, Attempt: node.Attempt, Action: "confirm",
			Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
		}}
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), target.ID)
	must(t, err)
	group := store.RecordBatchNodeActionInput{ExpectedConfigRevision: config.Revision, IdempotencyKey: "atomic-node-group",
		Items: []store.RecordBatchNodeActionItem{itemFor(last), itemFor(first)}}
	preview, err := previewWorkItemNodeIntentBatch(repo, ctx, owner, target.ID, group)
	must(t, err)
	if !preview.CanApply || preview.PreviewHash == "" || len(preview.Items) != 2 {
		t.Fatalf("hidden predecessor affected admission of batch: %+v", preview)
	}
	group.PreviewHash = preview.PreviewHash
	accepted, err := enqueueWorkItemNodeIntentBatch(repo, ctx, owner, target.ID, group)
	must(t, err)
	if !store.ValidWorkItemID(accepted.ID) || accepted.AcceptedAt.IsZero() || !accepted.ExpiresAt.After(accepted.AcceptedAt) {
		t.Fatalf("incomplete receipt: %+v", accepted)
	}
	replay := func() {
		t.Helper()
		retry := group
		retry.Items = slices.Clone(group.Items)
		slices.Reverse(retry.Items)
		got, err := enqueueWorkItemNodeIntentBatch(repo, ctx, owner, target.ID, retry)
		must(t, err)
		if got != accepted {
			t.Fatalf("receipt changed during processing: got=%+v want=%+v", got, accepted)
		}
	}
	assertStates := func(state string) {
		t.Helper()
		for _, record := range []store.Record{first, last} {
			flow, err := repo.RecordNodeFlow(ctx, owner, target.ID, record.ID)
			must(t, err)
			requireNodeState(t, flow, "intake", state)
		}
	}
	loadJob := func(id string) (string, string, int) {
		t.Helper()
		var state string
		var reason sql.NullString
		var failures int
		must(t, db.QueryRowContext(ctx, `SELECT state,diagnostic_code,failures FROM record_node_intents WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			owner.TenantID, target.ID, id).Scan(&state, &reason, &failures))
		return state, reason.String, failures
	}
	expedite := func(id string) {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE record_node_intents SET next_attempt_at=LEAST(expires_at,clock_timestamp())
            WHERE (tenant_id,project_id,id)=($1,$2,$3) AND state='pending'`, owner.TenantID, target.ID, id)
		must(t, err)
	}
	work := func() error {
		t.Helper()
		processed, err := runNextWorkItemNodeIntent(repo, ctx)
		if !processed {
			t.Fatalf("worker did not claim scheduled job: %v", err)
		}
		return err
	}

	must(t, work())
	assertStates("active")
	if state, code, failures := loadJob(accepted.ID); state != "pending" || code != "plan_activity_predecessors_incomplete_for_finish" || failures != 0 {
		t.Fatalf("business wait consumed technical budget: %s %s %d", state, code, failures)
	}
	replay()
	for _, status := range []string{"in_progress", "done"} {
		upstream, err = updateRecordForTest(repo, ctx, admin, source.ID, upstream.ID, store.UpdateRecordInput{Revision: upstream.Revision, Status: &status})
		must(t, err)
	}

	// A PostgreSQL failure while writing the second item happens after the
	// first item has applied inside the savepoint. Both writes must roll back.
	_, err = db.ExecContext(ctx, `CREATE FUNCTION reject_second_node_intent_test() RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN RAISE EXCEPTION 'synthetic node-intent write failure'; END; $$`)
	must(t, err)
	_, err = db.ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER reject_second_node_intent_test BEFORE UPDATE ON records
        FOR EACH ROW WHEN (NEW.id='%s'::uuid) EXECUTE FUNCTION reject_second_node_intent_test()`, last.ID))
	must(t, err)
	expedite(accepted.ID)
	if err := work(); err == nil {
		t.Fatal("expected the second item's synthetic write failure")
	}
	assertStates("active")
	if state, code, failures := loadJob(accepted.ID); state != "pending" || code != "intent_technical_failure" || failures != 1 {
		t.Fatalf("technical failure was not deferred: %s %s %d", state, code, failures)
	}
	replay()
	_, err = db.ExecContext(ctx, `DROP TRIGGER reject_second_node_intent_test ON records`)
	must(t, err)
	expedite(accepted.ID)
	must(t, work())
	assertStates("completed")
	replay()
	if withdrawn, err := withdrawWorkItemNodeIntent(repo, ctx, owner, target.ID, accepted.ID); err != nil || withdrawn != accepted {
		t.Fatalf("withdraw exposed the private applied state: %+v %v", withdrawn, err)
	}

	revokedRow := newRecord("角色撤销后重新授权")
	command := itemFor(revokedRow)
	other, err := enqueueWorkItemNodeIntent(repo, ctx, owner, target.ID, command.ID, command.NodeID, "project-grant-aba", command.RecordNodeActionInput)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), target.ID, owner.MemberID, "viewer")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), target.ID, owner.MemberID, "editor")
	must(t, err)
	must(t, work())
	flow, err := repo.RecordNodeFlow(ctx, owner, target.ID, revokedRow.ID)
	must(t, err)
	requireNodeState(t, flow, "intake", "active")
	if state, code, _ := loadJob(other.ID); state != "revoked" || code != "intent_authority_changed" {
		t.Fatalf("regrant revived the earlier authority: %s %s", state, code)
	}
	replayRevoked, err := enqueueWorkItemNodeIntent(repo, ctx, owner, target.ID, command.ID, command.NodeID, "project-grant-aba", command.RecordNodeActionInput)
	must(t, err)
	if replayRevoked != other {
		t.Fatalf("replay disclosed the private revocation: %+v", replayRevoked)
	}
}
