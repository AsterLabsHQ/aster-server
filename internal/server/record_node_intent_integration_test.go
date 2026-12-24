package server_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/nodecomplete"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordNodeIntentAtomicGroupAndGrantABAOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	nodeWorker := nodecomplete.New(platformdb.NewTxManager(db), world.WorkItems)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "节点提交测试")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "wbs-task", Key: "wbs-task", Name: "任务", IsTask: true})
	release := publishAPITestTemplate(t, world, admin, space.ID, definition)
	newProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		return project
	}
	target, source := newProject("目标"), newProject("隐藏上游")
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), target.ID, owner.MemberID, "editor")
	must(t, err)
	newRecord := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, target.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": {owner.MemberID}, "qa": {owner.MemberID}}}, "")
		must(t, err)
		return record
	}
	first, last := newRecord("先应用"), newRecord("后应用")
	if first.ID > last.ID {
		first, last = last, first
	}
	upstream, err := createAPITestRecord(t, world.WorkItems, ctx, admin, source.ID, workitemmodel.CreateWorkItemInput{TypeID: "wbs-task", Title: "前置"}, "")
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), source.ID, upstream.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = world.Planning.UpdateCrossProjectPlanDependency(ctx, planningActorForAPITest(t, admin), target.ID, last.ID, planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + last.ID + ":intake", Revision: notificationPlanActivityRevision(t, world, admin, target.ID, last.ID, "node:"+last.ID+":intake"), Kind: "finish_to_finish",
		Predecessor: planning.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID},
	})
	must(t, err)
	itemFor := func(record workitemmodel.Record) workitemmodel.RecordBatchNodeActionItem {
		t.Helper()
		flow, err := world.WorkItems.RecordNodeSubmissionFlow(ctx, workItemActorForAPITest(t, owner), target.ID, record.ID)
		must(t, err)
		node := requireNodeState(t, flow, "intake", "active")
		if !node.CanSubmit || !node.SubmissionRevision.Valid() {
			t.Fatalf("assigned member lost submission scope: %+v", node)
		}
		return workitemmodel.RecordBatchNodeActionItem{ID: record.ID, NodeID: node.NodeID, RecordNodeActionInput: workitemmodel.RecordNodeActionInput{
			Revision: node.SubmissionRevision, Attempt: node.Attempt, Action: "confirm",
			Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
		}}
	}
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), target.ID)
	must(t, err)
	group := workitemmodel.RecordBatchNodeActionInput{ExpectedConfigRevision: config.Revision, IdempotencyKey: "atomic-node-group",
		Items: []workitemmodel.RecordBatchNodeActionItem{itemFor(last), itemFor(first)}}
	preview, err := world.WorkItems.PreviewRecordNodeIntentBatch(ctx, workItemActorForAPITest(t, owner), target.ID, group)
	must(t, err)
	if !preview.CanApply || preview.PreviewHash == "" || len(preview.Items) != 2 {
		t.Fatalf("hidden predecessor affected admission of batch: %+v", preview)
	}
	group.PreviewHash = preview.PreviewHash
	accepted, err := world.WorkItems.EnqueueRecordNodeIntentBatch(ctx, workItemActorForAPITest(t, owner), target.ID, group)
	must(t, err)
	if !workitemmodel.ValidWorkItemID(accepted.ID) || accepted.AcceptedAt.IsZero() || !accepted.ExpiresAt.After(accepted.AcceptedAt) {
		t.Fatalf("incomplete receipt: %+v", accepted)
	}
	replay := func() {
		t.Helper()
		retry := group
		retry.Items = slices.Clone(group.Items)
		slices.Reverse(retry.Items)
		got, err := world.WorkItems.EnqueueRecordNodeIntentBatch(ctx, workItemActorForAPITest(t, owner), target.ID, retry)
		must(t, err)
		if got != accepted {
			t.Fatalf("receipt changed during processing: got=%+v want=%+v", got, accepted)
		}
	}
	assertStates := func(state string) {
		t.Helper()
		for _, record := range []workitemmodel.Record{first, last} {
			flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), target.ID, record.ID)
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
		_, err = db.ExecContext(ctx, `UPDATE background_job_leases SET available_at=clock_timestamp()
			WHERE (queue_kind,tenant_id,scope_id,job_key)=('record_node_intent',$1,$2,$3)`, owner.TenantID, target.ID, id)
		must(t, err)
	}
	work := func() error {
		t.Helper()
		processed, err := nodeWorker.RunNextRecordNodeIntent(ctx)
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
	readSubmission := func(actor testworld.Actor, recordID, nodeID string) *configmodel.RecordNodeSubmission {
		t.Helper()
		view, err := world.WorkItems.RecordNodeSubmissionFlow(ctx, workItemActorForAPITest(t, actor), target.ID, recordID)
		must(t, err)
		for i := range view.Nodes {
			if view.Nodes[i].NodeID == nodeID {
				return view.Nodes[i].Submission
			}
		}
		t.Fatalf("node %s missing from node flow: %+v", nodeID, view.Nodes)
		return nil
	}
	if sub := readSubmission(owner, first.ID, "intake"); sub == nil || sub.ReceiptID != accepted.ID || sub.Action != "confirm" ||
		sub.State != "pending" || sub.Code != "plan_activity_predecessors_incomplete_for_finish" || sub.Message == "" || sub.SubmittedAt.IsZero() {
		t.Fatalf("pending node submission missing or wrong: %+v", sub)
	}
	if peerSub := readSubmission(admin, first.ID, "intake"); peerSub != nil {
		t.Fatalf("another member observed owner's pending submission: %+v", peerSub)
	}
	replay()
	for _, status := range []string{"in_progress", "done"} {
		upstream, err = updateAPITestRecord(t, world.WorkItems, ctx, admin, source.ID, upstream.ID, workitemtx.UpdateRecordTxInput{Revision: upstream.Revision, Status: &status})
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
	if sub := readSubmission(owner, first.ID, "intake"); sub == nil || sub.State != "pending" ||
		sub.Code != "node_submission_retry_pending" || sub.Message == "" || strings.Contains(sub.Message, "synthetic") {
		t.Fatalf("technical retry leaked internal error or lost state: %+v", sub)
	}
	replay()
	_, err = db.ExecContext(ctx, `DROP TRIGGER reject_second_node_intent_test ON records`)
	must(t, err)
	expedite(accepted.ID)
	must(t, work())
	assertStates("completed")
	if sub := readSubmission(owner, first.ID, "intake"); sub == nil || sub.ReceiptID != accepted.ID || sub.Action != "confirm" ||
		sub.State != "applied" || sub.Code != "" || sub.Message != "" || sub.SubmittedAt.IsZero() {
		t.Fatalf("applied node submission missing or wrong: %+v", sub)
	}
	if peerSub := readSubmission(admin, first.ID, "intake"); peerSub != nil {
		t.Fatalf("another member observed owner's applied submission: %+v", peerSub)
	}
	replay()
	if withdrawn, err := world.WorkItems.WithdrawRecordNodeIntent(ctx, workItemActorForAPITest(t, owner), target.ID, accepted.ID); err != nil || withdrawn != accepted {
		t.Fatalf("withdraw exposed the private applied state: %+v %v", withdrawn, err)
	}

	revokedRow := newRecord("角色撤销后重新授权")
	command := itemFor(revokedRow)
	other, err := world.WorkItems.EnqueueRecordNodeIntent(ctx, workItemActorForAPITest(t, owner), target.ID, command.ID, command.NodeID, "project-grant-aba", command.RecordNodeActionInput)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), target.ID, owner.MemberID, "viewer")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), target.ID, owner.MemberID, "editor")
	must(t, err)
	must(t, work())
	flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), target.ID, revokedRow.ID)
	must(t, err)
	requireNodeState(t, flow, "intake", "active")
	if state, code, _ := loadJob(other.ID); state != "revoked" || code != "intent_authority_changed" {
		t.Fatalf("regrant revived the earlier authority: %s %s", state, code)
	}
	if sub := readSubmission(owner, revokedRow.ID, "intake"); sub == nil || sub.ReceiptID != other.ID || sub.Action != "confirm" ||
		sub.State != "rejected" || sub.Code != "node_intent_authority_changed" || sub.Message == "" || sub.SubmittedAt.IsZero() {
		t.Fatalf("rejected node submission missing or wrong: %+v", sub)
	}
	if peerSub := readSubmission(admin, revokedRow.ID, "intake"); peerSub != nil {
		t.Fatalf("another member observed owner's rejected submission: %+v", peerSub)
	}
	replayRevoked, err := world.WorkItems.EnqueueRecordNodeIntent(ctx, workItemActorForAPITest(t, owner), target.ID, command.ID, command.NodeID, "project-grant-aba", command.RecordNodeActionInput)
	must(t, err)
	if replayRevoked != other {
		t.Fatalf("replay disclosed the private revocation: %+v", replayRevoked)
	}
}
