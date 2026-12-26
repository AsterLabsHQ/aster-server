package server_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/nodecomplete"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordNodeIntentPrivateReviewRendezvousOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	nodeWorker := nodecomplete.New(platformdb.NewTxManager(db), world.WorkItems)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	second := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "私有会签")
	must(t, err)
	config := projectfixture.ReviewConclusionDefinition()
	flow := config.Workflows[0].NodeFlow
	intake := &flow.Nodes[0]
	intake.Completion, intake.RoleIDs, intake.Conclusion = "all", []string{"lead", "developer"}, flow.Nodes[2].Conclusion
	intake.Conclusion.Rules[0].Comparison, intake.Conclusion.Rules[0].Percent = workitemmodel.NodeConclusionVeto, nil
	flow.Nodes[2].Conclusion = nil
	config.Types[0].FieldBindings[1].ReadRoleIDs = []string{"lead"}
	config.Types[0].FieldBindings[1].WriteRoleIDs = []string{"lead"}
	config.Fields = append(config.Fields, configmodel.ProjectField{ID: "contact", Key: "contact", Name: "联系人", Kind: "member"})
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "contact"})
	config.Forms[0].Fields = append(config.Forms[0].Fields,
		configmodel.ProjectFormField{FieldID: "evidence"},
		configmodel.ProjectFormField{FieldID: "contact"},
	)
	single := projectfixture.ReviewConclusionDefinition().Workflows[0]
	single.ID, single.Key, single.Name = "single-review", "single-review", "任选负责人评审"
	single.NodeFlow.Nodes[0].Conclusion = single.NodeFlow.Nodes[2].Conclusion
	single.NodeFlow.Nodes[0].Conclusion.Overall = ""
	single.NodeFlow.Nodes[0].Conclusion.Rules = nil
	single.NodeFlow.Nodes[0].Conclusion.FallbackOptionID = ""
	single.NodeFlow.Nodes[2].Conclusion = nil
	config.Workflows = append(config.Workflows, single)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, single.ID)
	release := publishAPITestTemplate(t, world, admin, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "私有会签", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []testworld.Actor{first, second} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "需要会签",
		Values:          map[string]json.RawMessage{"extended": json.RawMessage("true")},
		RoleAssignments: map[string][]string{"lead": {first.MemberID}, "developer": {second.MemberID}, "qa": {second.MemberID}}}, "")
	must(t, err)

	command := func(member testworld.Actor, conclusion string, values map[string]json.RawMessage) workitemmodel.RecordNodeActionInput {
		t.Helper()
		view, err := world.WorkItems.RecordNodeSubmissionFlow(ctx, workItemActorForAPITest(t, member), project.ID, record.ID)
		must(t, err)
		node := requireNodeState(t, view, "intake", "active")
		if !node.CanSubmit || !node.SubmissionRevision.Valid() {
			t.Fatalf("owner lacks admission: %+v", node)
		}
		return workitemmodel.RecordNodeActionInput{Revision: node.SubmissionRevision, Attempt: node.Attempt,
			Action: "confirm", ConclusionID: conclusion, Comment: member.MemberID + "-opinion", Values: values}
	}
	enqueue := func(member testworld.Actor, key string, input workitemmodel.RecordNodeActionInput) workitemmodel.RecordNodeIntentReceipt {
		t.Helper()
		receipt, err := world.WorkItems.EnqueueRecordNodeIntent(ctx, workItemActorForAPITest(t, member), project.ID, record.ID, "intake", key, input)
		must(t, err)
		return receipt
	}
	run := func() {
		t.Helper()
		worked, err := nodeWorker.RunNextRecordNodeIntent(ctx)
		must(t, err)
		if !worked {
			t.Fatal("expected a due intent")
		}
	}
	auditVoters := func() []string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT actor_member_id FROM audit_events
            WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND event_type='work_item.node_confirmed'
            ORDER BY actor_member_id`, admin.TenantID, project.ID, record.ID)
		must(t, err)
		defer rows.Close()
		var voters []string
		for rows.Next() {
			var memberID string
			must(t, rows.Scan(&memberID))
			voters = append(voters, memberID)
		}
		must(t, rows.Err())
		return voters
	}
	confirmationsInOutbox := func() int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
			WHERE (tenant_id, project_id, payload#>>'{resource,id}') = ($1, $2, $3)
				AND event_type = 'work_item.node_confirmed'`, admin.TenantID, project.ID, record.ID).Scan(&count))
		return count
	}
	private := func() {
		t.Helper()
		view, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
		must(t, err)
		if node := requireNodeState(t, view, "intake", "active"); len(node.ConfirmedMemberIDs) != 0 || node.Conclusion != nil {
			t.Fatalf("provisional review facts reached the active attempt: %+v", node)
		}
		if got := auditVoters(); len(got) != 0 {
			t.Fatalf("provisional opinions reached the transition audit: %v", got)
		}
		if got := confirmationsInOutbox(); got != 0 {
			t.Fatalf("provisional opinions queued %d node confirmation events", got)
		}
	}
	state := func(receipt workitemmodel.RecordNodeIntentReceipt, want, diagnostic string) {
		t.Helper()
		var got string
		var code sql.NullString
		must(t, db.QueryRowContext(ctx, `SELECT state,diagnostic_code FROM record_node_intents WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			admin.TenantID, project.ID, receipt.ID).Scan(&got, &code))
		if got != want || (diagnostic != "" && code.String != diagnostic) {
			t.Fatalf("private intent state %s / %s, want %s / %s", got, code.String, want, diagnostic)
		}
	}

	form := map[string]json.RawMessage{"extended": json.RawMessage("false"), "evidence": json.RawMessage(`"validated protected evidence"`)}
	firstInput := command(first, "go", form)
	firstConsent := enqueue(first, "first-private-vote", firstInput)
	if !firstConsent.ExpiresAt.IsZero() {
		t.Fatalf("round-bound vote advertises a processing deadline: %v", firstConsent.ExpiresAt)
	}
	run()
	private()
	state(firstConsent, "pending", "node_intent_waiting_for_countersignatures")

	_, err = world.WorkItems.EnqueueRecordNodeIntent(ctx, workItemActorForAPITest(t, second), project.ID, record.ID, "intake", "forbidden-form", command(second, "go", form))
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	failedInput := command(second, "nogo", nil)
	failed := enqueue(second, "second-veto", failedInput)
	run()
	private()
	state(failed, "pending", "")
	if replay := enqueue(second, "second-veto", failedInput); replay != failed {
		t.Fatalf("review veto changed its accepted receipt: %+v", replay)
	}

	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, first.MemberID, "viewer")
	must(t, err)
	state(firstConsent, "revoked", "intent_authority_changed")
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, first.MemberID, "editor")
	must(t, err)
	revised := enqueue(second, "second-pass", command(second, "go", nil))
	run()
	private()
	state(revised, "pending", "node_intent_waiting_for_countersignatures")
	state(failed, "revoked", "superseded")
	var durable bool
	must(t, db.QueryRowContext(ctx, `UPDATE record_node_intents SET accepted_at = accepted_at - interval '2 years'
		WHERE (tenant_id,project_id,id)=($1,$2,$3)
		RETURNING expires_at = 'infinity'::timestamptz`, admin.TenantID, project.ID, revised.ID).Scan(&durable))
	if !durable {
		t.Fatal("the prior consent must remain valid for the current node round")
	}

	replacement := enqueue(first, "first-grant-reissued", command(first, "go", form))
	run()
	state(firstConsent, "revoked", "intent_authority_changed")
	state(revised, "applied", "")
	state(replacement, "applied", "")
	view, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
	must(t, err)
	node := requireNodeState(t, view, "intake", "completed")
	if !slices.Equal(node.ConfirmedMemberIDs, []string{second.MemberID, first.MemberID}) ||
		node.Conclusion == nil || node.Conclusion.Outcome != workitemmodel.NodeConclusionPassed || node.Conclusion.DecidedByMemberID != first.MemberID {
		t.Fatalf("wrong final reviewer, votes or conclusion: %+v", node)
	}
	if got := auditVoters(); !slices.Equal(got, []string{second.MemberID, first.MemberID}) {
		t.Fatalf("native audit lost actual authors: %v", got)
	}
	if got := confirmationsInOutbox(); got != 2 {
		t.Fatalf("the completed round queued %d confirmation events, want 2", got)
	}
	row, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
	must(t, err)
	if string(row.Values["extended"]) != "false" || string(row.Values["evidence"]) != `"validated protected evidence"` {
		t.Fatalf("winning form did not apply its controlled branch and protected value: %+v", row.Values)
	}
	peerRow, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, second), project.ID, record.ID)
	must(t, err)
	if peerRow.Values["evidence"] != nil || string(peerRow.Values["extended"]) != "false" {
		t.Fatalf("the other reviewer did not retain the projected branch only: %+v", peerRow.Values)
	}
	// A contact can leave the project between two owners' confirmations.
	// Only the submitter of the now-invalid form needs to submit again.
	const departingContact = "lin"
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, departingContact, "editor")
	must(t, err)
	record, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "联系人变更后的会签",
		RoleAssignments: map[string][]string{"lead": {first.MemberID}, "developer": {second.MemberID}, "qa": {second.MemberID}},
	}, "")
	must(t, err)

	contact, err := json.Marshal(departingContact)
	must(t, err)
	staleForm := map[string]json.RawMessage{"extended": json.RawMessage("false"), "contact": contact}
	stale := enqueue(first, "original-contact", command(first, "go", staleForm))
	run()
	state(stale, "pending", "node_intent_waiting_for_countersignatures")

	must(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, departingContact))
	valid := enqueue(second, "unaffected-consent", command(second, "go", nil))
	run()
	state(stale, "revoked", "invalid_member_reference")
	state(valid, "pending", "node_intent_waiting_for_countersignatures")
	private()

	corrected := enqueue(first, "updated-contact", command(first, "go", form))
	run()
	state(valid, "applied", "")
	state(corrected, "applied", "")
	if got := confirmationsInOutbox(); got != 2 {
		t.Fatalf("correcting the form queued %d confirmation events, want 2", got)
	}

	// The any-owner path can retry a veto without materializing the earlier
	// negative opinion or needing a peer in the rendezvous.
	record, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", WorkflowID: single.ID, Title: "任选负责人评审",
		RoleAssignments: map[string][]string{"lead": {first.MemberID}, "developer": {second.MemberID}, "qa": {second.MemberID}},
	}, "")
	must(t, err)
	oneVeto := enqueue(first, "any-veto", command(first, "nogo", form))
	run()
	private()
	state(oneVeto, "pending", "")
	onePass := enqueue(first, "any-pass", command(first, "go", form))
	run()
	state(oneVeto, "revoked", "superseded")
	state(onePass, "applied", "")
	view, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
	must(t, err)
	node = requireNodeState(t, view, "intake", "completed")
	if !slices.Equal(node.ConfirmedMemberIDs, []string{first.MemberID}) || node.Conclusion == nil ||
		node.Conclusion.DecidedByMemberID != first.MemberID || node.Conclusion.Outcome != workitemmodel.NodeConclusionPassed {
		t.Fatalf("any-owner retry did not complete with the current authorized opinion: %+v", node)
	}

	for _, recovering := range []testworld.Actor{first, second} {
		record, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "delivery", Title: "恢复已停止的会签 " + recovering.MemberID,
			RoleAssignments: map[string][]string{"lead": {first.MemberID}, "developer": {second.MemberID}, "qa": {second.MemberID}},
		}, "")
		must(t, err)
		firstKey, secondKey := record.ID+"-first", record.ID+"-second"
		firstVote, secondVote := command(first, "go", form), command(second, "go", nil)
		exhausted, pending := enqueue(first, firstKey, firstVote), enqueue(second, secondKey, secondVote)
		// Leave the other vote available to the rendezvous, without letting
		// its own worker mask an accidental retry of the exhausted one.
		_, err = db.ExecContext(ctx, `UPDATE record_node_intents SET next_attempt_at='infinity'::timestamptz
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, pending.ID)
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE record_node_intents SET failures=9
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, exhausted.ID)
		must(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO background_job_leases (queue_kind,tenant_id,scope_id,job_key,attempts)
			VALUES ('record_node_intent',$1,$2,$3,9)`, admin.TenantID, project.ID, exhausted.ID)
		must(t, err)
		_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT fixture_stop_durable_vote
			CHECK (event_type <> 'work_item.node_confirmed') NOT VALID`)
		must(t, err)
		worked, err := nodeWorker.RunNextRecordNodeIntent(ctx)
		if !worked || err == nil {
			t.Fatalf("tenth attempt did not report an execution failure: worked=%t err=%v", worked, err)
		}
		_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT fixture_stop_durable_vote`)
		must(t, err)
		state(exhausted, "pending", "intent_technical_failure")
		private()
		var failures int
		var blocked bool
		readStopped := func() {
			t.Helper()
			must(t, db.QueryRowContext(ctx, `SELECT attempts,blocked_at IS NOT NULL FROM background_job_leases
				WHERE (queue_kind,tenant_id,scope_id,job_key)=('record_node_intent',$1,$2,$3)`,
				admin.TenantID, project.ID, exhausted.ID).Scan(&failures, &blocked))
			if failures != 10 || !blocked {
				t.Fatalf("durable vote queued another automatic attempt: attempts=%d blocked=%t", failures, blocked)
			}
		}
		readStopped()
		_, err = db.ExecContext(ctx, `UPDATE record_node_intents SET next_attempt_at=clock_timestamp()
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, exhausted.ID)
		must(t, err)
		if replay := enqueue(first, firstKey, firstVote); replay != exhausted {
			t.Fatalf("same-key retry changed the immutable acceptance receipt: %+v", replay)
		}
		worked, err = nodeWorker.RunNextRecordNodeIntent(ctx)
		must(t, err)
		if worked {
			t.Fatal("exhausted lease was polled again after its backoff elapsed")
		}

		if recovering.MemberID == first.MemberID {
			fresh := enqueue(first, record.ID+"-fresh", firstVote)
			state(exhausted, "revoked", "superseded")
			run()
			state(fresh, "applied", "")
			state(pending, "applied", "")
		} else {
			fresh := enqueue(second, record.ID+"-peer", secondVote)
			state(pending, "revoked", "superseded")
			run()
			state(fresh, "applied", "")
			state(exhausted, "applied", "")
		}
		readStopped()
		if got := auditVoters(); !slices.Equal(got, []string{second.MemberID, first.MemberID}) {
			t.Fatalf("explicit recovery did not apply exactly one vote from each member: %v", got)
		}
	}
}

func TestRecordNodeIntentUnfencedRecursiveAudiencesFailClosedOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	nodeWorker := nodecomplete.New(platformdb.NewTxManager(db), world.WorkItems)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	for _, kind := range []string{"related", "manager"} {
		t.Run(kind, func(t *testing.T) {
			space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), kind+"-intent-scope")
			must(t, err)
			config := projectfixture.NodeFlowDefinition()
			rule := configmodel.WorkItemVisibilityRule{ID: kind, Name: kind, Match: "all", Conditions: []configmodel.WorkItemVisibilityCondition{
				{FieldID: "extended", Operator: "equals", Value: json.RawMessage("true")},
			}}
			if kind == "related" {
				config.Relations = []configmodel.Relation{{ID: "peer", Name: "Peer", ReverseName: "Peer root",
					SourceTypeID: "delivery", TargetTypeID: "delivery"}}
				rule.RelatedParticipants = []configmodel.WorkItemRelatedParticipant{{RelationID: "peer", Direction: "forward"}}
			} else {
				rule.ManagersOf = []configmodel.WorkItemManagerAudience{{Source: "creator", Scope: "chain"}}
			}
			config.Types[0].VisibilityRules = []configmodel.WorkItemVisibilityRule{rule}
			release := publishAPITestTemplate(t, world, admin, space.ID, config)
			project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: kind + "-intent-scope", SpaceID: space.ID}, release)
			must(t, err)
			_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
			must(t, err)
			record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "delivery", Title: kind, Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
				RoleAssignments: map[string][]string{"lead": {member.MemberID}, "developer": {member.MemberID}, "qa": {member.MemberID}},
			}, "")
			must(t, err)
			view, err := world.WorkItems.RecordNodeSubmissionFlow(ctx, workItemActorForAPITest(t, member), project.ID, record.ID)
			must(t, err)
			active := requireNodeState(t, view, "intake", "active")
			if view.SubmissionProfile != "direct_project_administrator" || active.CanSubmit || active.SubmissionRevision.Valid() {
				t.Fatalf("declared durable profile and issued capability disagree: %+v", view)
			}
			work, err := world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, member), workitemmodel.MyWorkQuery{
				ByDueDate: true, ProjectIDs: []string{project.ID},
			})
			must(t, err)
			if len(work.Items) != 0 || len(work.DueDates) != 0 || work.Summary == nil || *work.Summary != (workitemmodel.MyWorkSummary{}) {
				t.Fatalf("a node limited to direct administrators reached an editor's queue: %+v", work)
			}
			input := workitemmodel.RecordNodeActionInput{Revision: workitemmodel.RecordNodeRevision("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"),
				Attempt: active.Attempt, Action: "confirm"}
			_, err = world.WorkItems.EnqueueRecordNodeIntent(ctx, workItemActorForAPITest(t, member), project.ID, record.ID, "intake", "safe-admission", input)
			requireDomainError(t, err, http.StatusForbidden, "node_intent_profile_requires_project_admin")
			var count int
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_node_intents WHERE (tenant_id,project_id)=($1,$2)`,
				admin.TenantID, project.ID).Scan(&count))
			if count != 0 {
				t.Fatal("unsupported admission queued work")
			}

			privileged, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "delivery", Title: "direct admin",
				Values:          map[string]json.RawMessage{"extended": json.RawMessage("false")},
				RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID}},
			}, "")
			must(t, err)
			view, err = world.WorkItems.RecordNodeSubmissionFlow(ctx, workItemActorForAPITest(t, admin), project.ID, privileged.ID)
			must(t, err)
			current := requireNodeState(t, view, "intake", "active")
			if view.SubmissionProfile != "direct_project_administrator" || !current.CanSubmit || !current.SubmissionRevision.Valid() {
				t.Fatal("the direct project administrator did not retain ordinary authority")
			}
			work, err = world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, admin), workitemmodel.MyWorkQuery{ProjectIDs: []string{project.ID}})
			must(t, err)
			if len(work.Items) != 1 || work.Items[0].Record.ID != privileged.ID || work.Summary == nil || work.Summary.WaitingForMe != 1 {
				t.Fatalf("direct administrator lost their own confirmation: %+v", work)
			}
			input.Revision, input.Attempt = current.SubmissionRevision, current.Attempt
			_, err = world.WorkItems.EnqueueRecordNodeIntent(ctx, workItemActorForAPITest(t, admin), project.ID, privileged.ID, "intake", "complete-authority", input)
			must(t, err)
			worked, err := nodeWorker.RunNextRecordNodeIntent(ctx)
			must(t, err)
			if !worked {
				t.Fatal("direct administrator intent was not due")
			}
			view, err = world.WorkItems.RecordNodeSubmissionFlow(ctx, workItemActorForAPITest(t, admin), project.ID, privileged.ID)
			must(t, err)
			requireNodeState(t, view, "intake", "completed")
		})
	}
}

func TestRecordNodeIntentRendezvousDoesNotSplitBatchesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	nodeWorker := nodecomplete.New(platformdb.NewTxManager(db), world.WorkItems)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	primary := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	peer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "批量会签")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Workflows[0].NodeFlow.Nodes[0].Completion = "all"
	config.Workflows[0].NodeFlow.Nodes[0].RoleIDs = []string{"lead", "developer"}
	release := publishAPITestTemplate(t, world, admin, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "批量会签", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range []testworld.Actor{primary, peer} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	definition, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	var targets []workitemmodel.Record
	for _, title := range []string{"批量会签甲", "批量会签乙"} {
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title,
			Values:          map[string]json.RawMessage{"extended": json.RawMessage("false")},
			RoleAssignments: map[string][]string{"lead": {primary.MemberID}, "developer": {peer.MemberID}, "qa": {peer.MemberID}}},
			"")
		must(t, err)
		targets = append(targets, record)
	}
	item := func(actor testworld.Actor, record workitemmodel.Record) workitemmodel.RecordBatchNodeActionItem {
		t.Helper()
		view, err := world.WorkItems.RecordNodeSubmissionFlow(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID)
		must(t, err)
		node := requireNodeState(t, view, "intake", "active")
		return workitemmodel.RecordBatchNodeActionItem{ID: record.ID, NodeID: node.NodeID,
			RecordNodeActionInput: workitemmodel.RecordNodeActionInput{Revision: node.SubmissionRevision, Attempt: node.Attempt, Action: "confirm"}}
	}
	batch := func(actor testworld.Actor, key string) workitemmodel.RecordNodeIntentReceipt {
		t.Helper()
		input := workitemmodel.RecordBatchNodeActionInput{ExpectedConfigRevision: definition.Revision, IdempotencyKey: key,
			Items: []workitemmodel.RecordBatchNodeActionItem{item(actor, targets[0]), item(actor, targets[1])}}
		preview, err := world.WorkItems.PreviewRecordNodeIntentBatch(ctx, workItemActorForAPITest(t, actor), project.ID, input)
		must(t, err)
		if !preview.CanApply {
			t.Fatalf("batch did not pass visible admission: %+v", preview)
		}
		input.PreviewHash = preview.PreviewHash
		receipt, err := world.WorkItems.EnqueueRecordNodeIntentBatch(ctx, workItemActorForAPITest(t, actor), project.ID, input)
		must(t, err)
		return receipt
	}
	run := func() {
		t.Helper()
		worked, err := nodeWorker.RunNextRecordNodeIntent(ctx)
		must(t, err)
		if !worked {
			t.Fatal("expected a due intent")
		}
	}
	assertRound := func(want string, voters int) {
		t.Helper()
		for _, record := range targets {
			view, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
			must(t, err)
			node := requireNodeState(t, view, "intake", want)
			if len(node.ConfirmedMemberIDs) != voters {
				t.Fatalf("batch leaked a partial vote: %+v", node)
			}
		}
	}
	primaryBatch := batch(primary, "primary-group")
	peerBatch := batch(peer, "peer-group")
	run()
	run()
	assertRound("active", 0)
	_, err = world.WorkItems.WithdrawRecordNodeIntent(ctx, workItemActorForAPITest(t, peer), project.ID, peerBatch.ID)
	must(t, err)
	for index, record := range targets {
		command := item(peer, record)
		_, err := world.WorkItems.EnqueueRecordNodeIntent(ctx, workItemActorForAPITest(t, peer), project.ID, record.ID, command.NodeID,
			[]string{"standalone-first", "standalone-second"}[index], command.RecordNodeActionInput)
		must(t, err)
		run()
		assertRound("active", 0)
	}
	_, err = db.ExecContext(ctx, `UPDATE record_node_intents SET next_attempt_at=LEAST(expires_at,statement_timestamp())
        WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, primaryBatch.ID)
	must(t, err)
	run()
	assertRound("completed", 2)
}
