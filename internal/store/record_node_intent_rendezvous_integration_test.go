package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestRecordNodeIntentPrivateReviewRendezvousOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	first := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	second := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "私有会签")
	must(t, err)
	config := reviewConclusionConfiguration()
	flow := config.Workflows[0].NodeFlow
	intake := &flow.Nodes[0]
	intake.Completion, intake.RoleIDs, intake.Conclusion = "all", []string{"lead", "developer"}, flow.Nodes[2].Conclusion
	intake.Conclusion.Rules[0].Comparison, intake.Conclusion.Rules[0].Percent = store.NodeConclusionVeto, nil
	flow.Nodes[2].Conclusion = nil
	config.Types[0].FieldBindings[1].ReadRoleIDs = []string{"lead"}
	config.Types[0].FieldBindings[1].WriteRoleIDs = []string{"lead"}
	config.Forms[0].Fields = append(config.Forms[0].Fields, store.ProjectFormField{FieldID: "evidence"})
	single := reviewConclusionConfiguration().Workflows[0]
	single.ID, single.Key, single.Name = "single-review", "single-review", "任选负责人评审"
	single.NodeFlow.Nodes[0].Conclusion = single.NodeFlow.Nodes[2].Conclusion
	single.NodeFlow.Nodes[0].Conclusion.Overall = ""
	single.NodeFlow.Nodes[0].Conclusion.Rules = nil
	single.NodeFlow.Nodes[0].Conclusion.FallbackOptionID = ""
	single.NodeFlow.Nodes[2].Conclusion = nil
	config.Workflows = append(config.Workflows, single)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, single.ID)
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "私有会签", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, member := range []store.Principal{first, second} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "需要会签",
		Values:          map[string]json.RawMessage{"extended": json.RawMessage("true")},
		RoleAssignments: map[string][]string{"lead": {first.MemberID}, "developer": {second.MemberID}, "qa": {second.MemberID}}}, "")
	must(t, err)

	command := func(member store.Principal, conclusion string, values map[string]json.RawMessage) store.RecordNodeActionInput {
		t.Helper()
		view, _, err := store.NodeSubmissionProjectionForTest(ctx, db, member, project.ID, record.ID, notificationfixture.MemberNotification{})
		must(t, err)
		node := requireNodeState(t, view, "intake", "active")
		if !node.CanSubmit || !node.SubmissionRevision.Valid() {
			t.Fatalf("owner lacks admission: %+v", node)
		}
		return store.RecordNodeActionInput{Revision: node.SubmissionRevision, Attempt: node.Attempt,
			Action: "confirm", ConclusionID: conclusion, Comment: member.MemberID + "-opinion", Values: values}
	}
	enqueue := func(member store.Principal, key string, input store.RecordNodeActionInput) store.RecordNodeIntentReceipt {
		t.Helper()
		receipt, err := enqueueWorkItemNodeIntent(repo, ctx, member, project.ID, record.ID, "intake", key, input)
		must(t, err)
		return receipt
	}
	run := func() {
		t.Helper()
		worked, err := runNextWorkItemNodeIntent(repo, ctx)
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
	private := func() {
		t.Helper()
		view, err := repo.RecordNodeFlow(ctx, admin, project.ID, record.ID)
		must(t, err)
		if node := requireNodeState(t, view, "intake", "active"); len(node.ConfirmedMemberIDs) != 0 || node.Conclusion != nil {
			t.Fatalf("provisional review facts reached the active attempt: %+v", node)
		}
		if got := auditVoters(); len(got) != 0 {
			t.Fatalf("provisional opinions reached the public transition ledger: %v", got)
		}
	}
	state := func(receipt store.RecordNodeIntentReceipt, want, diagnostic string) {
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

	_, err = enqueueWorkItemNodeIntent(repo, ctx, second, project.ID, record.ID, "intake", "forbidden-form", command(second, "go", form))
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	failedInput := command(second, "nogo", nil)
	failed := enqueue(second, "second-veto", failedInput)
	run()
	private()
	state(failed, "pending", "")
	if replay := enqueue(second, "second-veto", failedInput); replay != failed {
		t.Fatalf("review veto changed its accepted receipt: %+v", replay)
	}

	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, first.MemberID, "viewer")
	must(t, err)
	state(firstConsent, "revoked", "intent_authority_changed")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, first.MemberID, "editor")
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
	view, err := repo.RecordNodeFlow(ctx, admin, project.ID, record.ID)
	must(t, err)
	node := requireNodeState(t, view, "intake", "completed")
	if !slices.Equal(node.ConfirmedMemberIDs, []string{second.MemberID, first.MemberID}) ||
		node.Conclusion == nil || node.Conclusion.Outcome != store.NodeConclusionPassed || node.Conclusion.DecidedByMemberID != first.MemberID {
		t.Fatalf("wrong final reviewer, votes or conclusion: %+v", node)
	}
	if got := auditVoters(); !slices.Equal(got, []string{second.MemberID, first.MemberID}) {
		t.Fatalf("native audit lost actual authors: %v", got)
	}
	row, err := readWorkItemRecord(repo, ctx, admin, project.ID, record.ID)
	must(t, err)
	if string(row.Values["extended"]) != "false" || string(row.Values["evidence"]) != `"validated protected evidence"` {
		t.Fatalf("winning form did not apply its controlled branch and protected value: %+v", row.Values)
	}
	peerRow, err := readWorkItemRecord(repo, ctx, second, project.ID, record.ID)
	must(t, err)
	if peerRow.Values["evidence"] != nil || string(peerRow.Values["extended"]) != "false" {
		t.Fatalf("the other reviewer did not retain the projected branch only: %+v", peerRow.Values)
	}
	// The any-owner path can retry a veto without materializing the earlier
	// negative opinion or needing a peer in the rendezvous.
	record, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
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
	view, err = repo.RecordNodeFlow(ctx, admin, project.ID, record.ID)
	must(t, err)
	node = requireNodeState(t, view, "intake", "completed")
	if !slices.Equal(node.ConfirmedMemberIDs, []string{first.MemberID}) || node.Conclusion == nil ||
		node.Conclusion.DecidedByMemberID != first.MemberID || node.Conclusion.Outcome != store.NodeConclusionPassed {
		t.Fatalf("any-owner retry did not complete with the current authorized opinion: %+v", node)
	}
}

func TestRecordNodeIntentUnfencedRecursiveAudiencesFailClosedOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	for _, kind := range []string{"related", "manager"} {
		t.Run(kind, func(t *testing.T) {
			space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), kind+"-intent-scope")
			must(t, err)
			config := nodeFlowConfiguration()
			rule := store.WorkItemVisibilityRule{ID: kind, Name: kind, Match: "all", Conditions: []store.WorkItemVisibilityCondition{
				{FieldID: "extended", Operator: "equals", Value: json.RawMessage("true")},
			}}
			if kind == "related" {
				config.Relations = []store.Relation{{ID: "peer", Name: "Peer", ReverseName: "Peer root",
					SourceTypeID: "delivery", TargetTypeID: "delivery"}}
				rule.RelatedParticipants = []store.WorkItemRelatedParticipant{{RelationID: "peer", Direction: "forward"}}
			} else {
				rule.ManagersOf = []store.WorkItemManagerAudience{{Source: "creator", Scope: "chain"}}
			}
			config.Types[0].VisibilityRules = []store.WorkItemVisibilityRule{rule}
			release := publishDefinitionFixture(t, repo, admin, space.ID, config)
			project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: kind + "-intent-scope", SpaceID: space.ID}, release.Revision)
			must(t, err)
			_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
			must(t, err)
			record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
				TypeID: "delivery", Title: kind, Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
				RoleAssignments: map[string][]string{"lead": {member.MemberID}, "developer": {member.MemberID}, "qa": {member.MemberID}},
			}, "")
			must(t, err)
			view, err := readWorkItemNodeSubmissionFlow(repo, ctx, member, project.ID, record.ID)
			must(t, err)
			active := requireNodeState(t, view, "intake", "active")
			if view.SubmissionProfile != "direct_project_administrator" || active.CanSubmit || active.SubmissionRevision.Valid() {
				t.Fatalf("declared durable profile and issued capability disagree: %+v", view)
			}
			input := store.RecordNodeActionInput{Revision: store.RecordNodeRevision("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"),
				Attempt: active.Attempt, Action: "confirm"}
			_, err = enqueueWorkItemNodeIntent(repo, ctx, member, project.ID, record.ID, "intake", "safe-admission", input)
			requireDomainError(t, err, http.StatusForbidden, "node_intent_profile_requires_project_admin")
			var count int
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_node_intents WHERE (tenant_id,project_id)=($1,$2)`,
				admin.TenantID, project.ID).Scan(&count))
			if count != 0 {
				t.Fatal("unsupported admission queued work")
			}

			privileged, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
				TypeID: "delivery", Title: "direct admin",
				Values:          map[string]json.RawMessage{"extended": json.RawMessage("false")},
				RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID}},
			}, "")
			must(t, err)
			view, err = readWorkItemNodeSubmissionFlow(repo, ctx, admin, project.ID, privileged.ID)
			must(t, err)
			current := requireNodeState(t, view, "intake", "active")
			if view.SubmissionProfile != "direct_project_administrator" || !current.CanSubmit || !current.SubmissionRevision.Valid() {
				t.Fatal("the direct project administrator did not retain ordinary authority")
			}
			input.Revision, input.Attempt = current.SubmissionRevision, current.Attempt
			_, err = enqueueWorkItemNodeIntent(repo, ctx, admin, project.ID, privileged.ID, "intake", "complete-authority", input)
			must(t, err)
			worked, err := runNextWorkItemNodeIntent(repo, ctx)
			must(t, err)
			if !worked {
				t.Fatal("direct administrator intent was not due")
			}
			view, err = readWorkItemNodeSubmissionFlow(repo, ctx, admin, project.ID, privileged.ID)
			must(t, err)
			requireNodeState(t, view, "intake", "completed")
		})
	}
}

func TestRecordNodeIntentRendezvousDoesNotSplitBatchesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	primary := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	peer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "批量会签")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Workflows[0].NodeFlow.Nodes[0].Completion = "all"
	config.Workflows[0].NodeFlow.Nodes[0].RoleIDs = []string{"lead", "developer"}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "批量会签", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{primary, peer} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	definition, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	var targets []store.Record
	for _, title := range []string{"批量会签甲", "批量会签乙"} {
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title,
			Values:          map[string]json.RawMessage{"extended": json.RawMessage("false")},
			RoleAssignments: map[string][]string{"lead": {primary.MemberID}, "developer": {peer.MemberID}, "qa": {peer.MemberID}}},
			"")
		must(t, err)
		targets = append(targets, record)
	}
	item := func(actor store.Principal, record store.Record) store.RecordBatchNodeActionItem {
		t.Helper()
		view, _, err := store.NodeSubmissionProjectionForTest(ctx, db, actor, project.ID, record.ID, notificationfixture.MemberNotification{})
		must(t, err)
		node := requireNodeState(t, view, "intake", "active")
		return store.RecordBatchNodeActionItem{ID: record.ID, NodeID: node.NodeID,
			RecordNodeActionInput: store.RecordNodeActionInput{Revision: node.SubmissionRevision, Attempt: node.Attempt, Action: "confirm"}}
	}
	batch := func(actor store.Principal, key string) store.RecordNodeIntentReceipt {
		t.Helper()
		input := store.RecordBatchNodeActionInput{ExpectedConfigRevision: definition.Revision, IdempotencyKey: key,
			Items: []store.RecordBatchNodeActionItem{item(actor, targets[0]), item(actor, targets[1])}}
		preview, err := previewWorkItemNodeIntentBatch(repo, ctx, actor, project.ID, input)
		must(t, err)
		if !preview.CanApply {
			t.Fatalf("batch did not pass visible admission: %+v", preview)
		}
		input.PreviewHash = preview.PreviewHash
		receipt, err := enqueueWorkItemNodeIntentBatch(repo, ctx, actor, project.ID, input)
		must(t, err)
		return receipt
	}
	run := func() {
		t.Helper()
		worked, err := runNextWorkItemNodeIntent(repo, ctx)
		must(t, err)
		if !worked {
			t.Fatal("expected a due intent")
		}
	}
	assertRound := func(want string, voters int) {
		t.Helper()
		for _, record := range targets {
			view, err := repo.RecordNodeFlow(ctx, admin, project.ID, record.ID)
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
	_, err = withdrawWorkItemNodeIntent(repo, ctx, peer, project.ID, peerBatch.ID)
	must(t, err)
	for index, record := range targets {
		command := item(peer, record)
		_, err := enqueueWorkItemNodeIntent(repo, ctx, peer, project.ID, record.ID, command.NodeID,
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
