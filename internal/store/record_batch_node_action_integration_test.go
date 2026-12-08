package store_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordBatchNodeActionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	other := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	viewer := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "批量节点流程")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types[0].IsTask = true
	definition.Types[0].ActionPolicy = &store.WorkItemActionPolicy{
		BatchUpdate: &store.WorkItemActionRule{RoleIDs: []string{"lead", "developer"}},
	}
	publish := func() definitionVersion {
		t.Helper()
		draft, err := saveDefinitionFixtureDraft(ctx, repo, owner, space.ID, definition)
		must(t, err)
		release, err := publishDefinitionFixtureDraft(ctx, repo, owner, space.ID, draft.Revision)
		must(t, err)
		definition.Revision = draft.Revision
		return release
	}
	first := publish()
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "多版本节点操作", SpaceID: space.ID}, first.Revision)
	must(t, err)
	for _, member := range []store.Principal{reviewer, other} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	load := func(recordID string) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, owner, project.ID, recordID)
		must(t, err)
		return flow
	}
	entry := func(actor store.Principal, flow store.RecordNodeFlow, nodeID string, values map[string]json.RawMessage) store.RecordBatchNodeActionItem {
		t.Helper()
		current, err := repo.RecordNodeFlow(ctx, actor, project.ID, flow.RecordID)
		must(t, err)
		node := requireNodeState(t, current, nodeID, "active")
		revision := node.ActionRevision
		if revision == "" {
			// Denial cases still send a well-formed precondition.
			revision = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
		}
		return store.RecordBatchNodeActionItem{ID: flow.RecordID, NodeID: nodeID,
			RecordNodeActionInput: store.RecordNodeActionInput{Revision: revision, Attempt: node.Attempt, Action: "confirm", Values: values}}
	}
	confirm := func(actor store.Principal, flow store.RecordNodeFlow, nodeID string, values map[string]json.RawMessage) store.RecordNodeFlow {
		t.Helper()
		item := entry(actor, flow, nodeID, values)
		updated, err := repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, nodeID, item.RecordNodeActionInput)
		must(t, err)
		return updated
	}
	create := func(title, developer string, qa []string) store.RecordNodeFlow {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": {developer}, "qa": qa}}, "")
		must(t, err)
		return confirm(owner, load(record.ID), "intake", map[string]json.RawMessage{"extended": json.RawMessage("true")})
	}
	both := []string{reviewer.MemberID, other.MemberID}
	older := confirm(other, create("历史版本的最后一票", reviewer.MemberID, both), "verify", nil)
	definition.Workflows[0].NodeFlow.Nodes[2].Name = "新版验证节点"
	second := publish()
	config, err := publishDefinitionFixtureToProject(ctx, repo, owner, project.ID, 1, second.Revision)
	must(t, err)
	newer := create("当前版本的第一票", reviewer.MemberID, both)
	denied := create("能签核但无批量授权", other.MemberID, both)
	notAssigned := create("有批量授权但无签核资格", reviewer.MemberID, []string{other.MemberID})
	const privateEvidence = "private-batch-node-form-answer"
	const privateReturn = "private-batch-node-return-reason"
	answers := map[string]json.RawMessage{"evidence": json.RawMessage(`"` + privateEvidence + `"`)}
	oldEntry, newEntry := entry(reviewer, older, "verify", answers), entry(reviewer, newer, "verify", nil)
	badRound := newEntry
	badRound.Attempt++
	counts := func() [3]int {
		t.Helper()
		var result [3]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id) = ($1, $2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id) = ($1, $2)),
			(SELECT count(*) FROM idempotency_keys WHERE (tenant_id, project_id) = ($1, $2))`, owner.TenantID, project.ID).
			Scan(&result[0], &result[1], &result[2]))
		return result
	}
	preview := func(actor store.Principal, entries []store.RecordBatchNodeActionItem, wantErrors map[string]string) string {
		t.Helper()
		before := counts()
		result, err := repo.PreviewNativeRecordBatchNodeActions(ctx, actor, project.ID, store.RecordBatchNodeActionInput{
			ExpectedConfigRevision: config.Revision, Items: entries,
		})
		must(t, err)
		allowed := len(wantErrors) == 0
		if result.ConfigRevision != config.Revision || result.CanApply != allowed || len(result.Items) != len(entries) ||
			(result.PreviewHash != "") != allowed || counts() != before {
			t.Fatalf("unexpected or mutating node action preview: %+v", result)
		}
		for _, item := range result.Items {
			want := wantErrors[item.ID]
			if item.Code != want || item.Allowed != (want == "") {
				t.Fatalf("preview row %+v, want code %q", item, want)
			}
		}
		return result.PreviewHash
	}
	preview(reviewer, []store.RecordBatchNodeActionItem{entry(reviewer, older, "verify", nil), entry(reviewer, newer, "verify", answers),
		entry(reviewer, denied, "verify", nil), entry(reviewer, notAssigned, "verify", nil)}, map[string]string{
		older.RecordID: "transition_required_field", newer.RecordID: "node_values_requires_completion",
		denied.RecordID: "record_action_forbidden", notAssigned.RecordID: "node_role_required",
	})
	preview(reviewer, []store.RecordBatchNodeActionItem{badRound}, map[string]string{newer.RecordID: "node_attempt_conflict"})
	input := store.RecordBatchNodeActionInput{ExpectedConfigRevision: config.Revision, Items: []store.RecordBatchNodeActionItem{newEntry, oldEntry}}
	input.PreviewHash = preview(reviewer, input.Items, nil)
	asyncInput := store.RecordBatchNodeActionInput{
		ExpectedConfigRevision: config.Revision, IdempotencyKey: "node-votes", Items: slices.Clone(input.Items),
	}
	for i := range asyncInput.Items {
		entry := &asyncInput.Items[i]
		public, err := readWorkItemNodeSubmissionFlow(repo, ctx, reviewer, project.ID, entry.ID)
		must(t, err)
		entry.Revision = requireNodeState(t, public, entry.NodeID, "active").SubmissionRevision
	}
	admission, err := previewWorkItemNodeIntentBatch(repo, ctx, reviewer, project.ID, asyncInput)
	must(t, err)
	if !admission.CanApply || admission.PreviewHash == "" {
		t.Fatalf("assigned reviewer lost batch submission authority: %+v", admission)
	}
	asyncInput.PreviewHash = admission.PreviewHash
	receipt, err := enqueueWorkItemNodeIntentBatch(repo, ctx, reviewer, project.ID, asyncInput)
	must(t, err)
	assertImmutableReceipt := func() {
		t.Helper()
		before := counts()
		replayed, err := enqueueWorkItemNodeIntentBatch(repo, ctx, reviewer, project.ID, asyncInput)
		must(t, err)
		var queued int
		must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM record_node_intents WHERE tenant_id=$1 AND project_id=$2", owner.TenantID, project.ID).Scan(&queued))
		if replayed != receipt || queued != 1 || counts() != before {
			t.Fatalf("receipt replay exposed current execution or wrote again: first=%+v replay=%+v queued=%d", receipt, replayed, queued)
		}
	}
	_, err = repo.PreviewNativeRecordBatchNodeActions(ctx, viewer, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, owner, project.ID, input)
	requireDomainError(t, err, http.StatusConflict, "invalid_record_batch_preview")
	changed := input
	changed.Items = []store.RecordBatchNodeActionItem{badRound, oldEntry}
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, reviewer, project.ID, changed)
	requireDomainError(t, err, http.StatusConflict, "invalid_record_batch_preview")
	app := issueEventTestPrincipal(t, repo, installStatusAutomationApp(t, repo, owner, project), nil)
	_, err = repo.PreviewNativeRecordBatchNodeActions(ctx, app, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, app, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	ids := []string{older.RecordID, newer.RecordID}
	slices.Sort(ids)
	oldBefore, newBefore := load(older.RecordID), load(newer.RecordID)
	before := counts()
	_, err = db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE event_outbox ADD CONSTRAINT test_fail_second_batch_node
		CHECK (event_type <> 'work_item.node_confirmed' OR (payload #>> '{resource,id}') <> '%s') NOT VALID`, ids[1]))
	must(t, err)
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, reviewer, project.ID, input)
	if err == nil {
		t.Fatal("second node event did not trigger a write failure")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_fail_second_batch_node`)
	must(t, err)
	if counts() != before || !reflect.DeepEqual(load(older.RecordID), oldBefore) || !reflect.DeepEqual(load(newer.RecordID), newBefore) {
		t.Fatal("failed batch persisted node progress, audit, event, or receipt")
	}
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, reviewer, project.ID, input)
	must(t, err)
	older, newer = load(older.RecordID), load(newer.RecordID)
	requireNodeState(t, older, "verify", "completed")
	partial := requireNodeState(t, newer, "verify", "active")
	if !slices.Equal(partial.ConfirmedMemberIDs, []string{reviewer.MemberID}) {
		t.Fatalf("batch ignored individual workflow pins or votes: old=%+v new=%+v", older, newer)
	}
	oldRecord, err := readWorkItemRecord(repo, ctx, owner, project.ID, older.RecordID)
	must(t, err)
	if string(oldRecord.Values["evidence"]) != string(answers["evidence"]) {
		t.Fatalf("final node vote did not save its form: %+v", oldRecord.Values)
	}
	slices.Reverse(asyncInput.Items)
	assertImmutableReceipt()

	changeDeveloper := func(memberID string) {
		t.Helper()
		current, err := readWorkItemRecord(repo, ctx, owner, project.ID, newer.RecordID)
		must(t, err)
		current.RoleAssignments["developer"] = []string{memberID}
		_, err = updateRecordForTest(repo, ctx, owner, project.ID, current.ID, store.UpdateRecordInput{
			Revision: current.Revision, RoleAssignments: current.RoleAssignments,
		})
		must(t, err)
	}
	changeDeveloper(other.MemberID)
	assertImmutableReceipt()
	changeDeveloper(reviewer.MemberID)

	older = confirm(reviewer, older, "build", nil)
	newer = confirm(reviewer, confirm(other, newer, "verify", answers), "build", nil)
	assertImmutableReceipt()
	returns := []store.RecordBatchNodeActionItem{entry(owner, older, "ship", nil), entry(owner, newer, "ship", nil)}
	for i := range returns {
		returns[i].Action, returns[i].TargetNodeID, returns[i].Reason = "return", "intake", "  "+privateReturn+"  "
	}
	early, late := returns[0], returns[1]
	if late.ID < early.ID {
		early, late = late, early
	}
	late.Action, late.TargetNodeID, late.Reason = "confirm", "", ""
	_, err = db.ExecContext(ctx, `UPDATE tasks child SET owner_id = parent.id
		FROM records parent WHERE (parent.tenant_id, parent.project_id, parent.id) = ($1, $2, $3)
		AND (child.tenant_id, child.project_id, child.id) = ($1, $2, $4)`, owner.TenantID, project.ID, early.ID, late.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO record_plan_activity_dependencies
		(tenant_id, project_id, root_record_id, target_record_id, target_node_id, predecessor_record_id, predecessor_node_id, kind)
		VALUES ($1, $2, $3, $4, '', $3, 'intake', 'finish_to_finish')`, owner.TenantID, project.ID, early.ID, late.ID)
	must(t, err)
	conflicting := []store.RecordBatchNodeActionItem{late, early}
	conflictHash := preview(owner, conflicting, nil)
	beforeConflict := counts()
	earlyRevision, lateRevision := load(early.ID).Revision, load(late.ID).Revision
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, owner, project.ID, store.RecordBatchNodeActionInput{
		ExpectedConfigRevision: config.Revision, Items: conflicting, PreviewHash: conflictHash,
	})
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	if counts() != beforeConflict || load(early.ID).Revision != earlyRevision || load(late.ID).Revision != lateRevision {
		t.Fatal("a preceding return changed the later prerequisite and the failed batch still left writes")
	}
	_, err = db.ExecContext(ctx, `DELETE FROM record_plan_activity_dependencies
		WHERE (tenant_id, project_id, target_record_id, target_node_id, predecessor_record_id, predecessor_node_id) =
		($1, $2, $3, '', $4, 'intake')`, owner.TenantID, project.ID, late.ID, early.ID)
	must(t, err)

	invalidTarget := returns[0]
	invalidTarget.TargetNodeID = "quick"
	preview(owner, []store.RecordBatchNodeActionItem{invalidTarget}, map[string]string{older.RecordID: "invalid_node_return"})
	returnHash := preview(owner, returns, nil)
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, owner, project.ID, store.RecordBatchNodeActionInput{
		ExpectedConfigRevision: config.Revision, Items: returns, PreviewHash: returnHash,
	})
	must(t, err)
	for _, id := range ids {
		flow := load(id)
		if requireNodeState(t, flow, "intake", "active").Attempt != 2 || requireNodeAttempt(t, flow, "ship", 1).ReturnReason != privateReturn {
			t.Fatalf("return did not restart the pinned flow with a private audit reason: %+v", flow)
		}
	}
	var returned, exposed int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type = 'work_item.node_returned'),
		count(*) FILTER (WHERE position($3 IN customer_payload::text) > 0 OR position($4 IN customer_payload::text) > 0)
		FROM event_outbox WHERE (tenant_id, project_id) = ($1, $2)`, owner.TenantID, project.ID, privateReturn, privateEvidence).
		Scan(&returned, &exposed))
	if returned != 2 || exposed != 0 {
		t.Fatalf("unexpected delivery of node returns or private values: returns=%d exposed=%d", returned, exposed)
	}
	selected, err := readWorkItemRecord(repo, ctx, owner, project.ID, late.ID)
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, owner, project.ID, late.ID, selected.WorkItemRevision, true)
	must(t, err)
	assertImmutableReceipt()
}

func TestRecordBatchNodeAttachmentClaimsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "批量节点附件验收")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types[0].IsTask = true
	definition.Fields[1].Kind = "attachment"
	definition.Workflows[0].NodeFlow = &store.ProjectNodeFlow{
		StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
		Nodes: []store.ProjectWorkflowNode{{ID: "intake", Name: "提交交付材料", Completion: "any", RoleIDs: []string{"lead"}, FormID: "verification-form"}},
	}
	release := publishDefinitionFixture(t, repo, owner, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "批量提交附件", SpaceID: space.ID}, release.Revision)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	create := func(title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
			TypeID: "delivery", Title: title, RoleAssignments: map[string][]string{"lead": {owner.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	left, right := create("第一份交付材料"), create("第二份交付材料")
	for _, record := range []store.Record{left, right} {
		_, err := db.ExecContext(ctx, `INSERT INTO record_plan_activity_dependencies
			(tenant_id, project_id, root_record_id, target_record_id, target_node_id, predecessor_record_id, predecessor_node_id, kind)
			VALUES ($1, $2, $3, $3, '', $3, 'intake', 'finish_to_finish')`, owner.TenantID, project.ID, record.ID)
		must(t, err)
	}
	leftBody, rightBody := []byte("第一份交付材料"), []byte("第二份交付材料")
	leftFile := uploadAttachmentTestFile(t, repo, owner, project.ID, "a.txt", leftBody)
	staleFile := uploadAttachmentTestFile(t, repo, owner, project.ID, "b.txt", rightBody)
	rightFile := uploadAttachmentTestFile(t, repo, owner, project.ID, "c.txt", rightBody)
	makeInput := func(rightID string) store.RecordBatchNodeActionInput {
		t.Helper()
		return store.RecordBatchNodeActionInput{ExpectedConfigRevision: config.Revision, Items: []store.RecordBatchNodeActionItem{
			{ID: left.ID, NodeID: "intake", RecordNodeActionInput: store.RecordNodeActionInput{Revision: batchNodeActionFixtureRevision(t, repo, owner, project.ID, left.ID, "intake"), Attempt: 1, Action: "confirm",
				Values: map[string]json.RawMessage{"evidence": attachmentFieldValue(t, leftFile.ID)}}},
			{ID: right.ID, NodeID: "intake", RecordNodeActionInput: store.RecordNodeActionInput{Revision: batchNodeActionFixtureRevision(t, repo, owner, project.ID, right.ID, "intake"), Attempt: 1, Action: "confirm",
				Values: map[string]json.RawMessage{"evidence": attachmentFieldValue(t, rightID)}}},
		}}
	}
	duplicate, err := repo.PreviewNativeRecordBatchNodeActions(ctx, owner, project.ID, makeInput(leftFile.ID))
	must(t, err)
	if duplicate.CanApply || duplicate.PreviewHash != "" || len(duplicate.Items) != 2 || !duplicate.Items[0].Allowed ||
		duplicate.Items[1].Code != "invalid_attachment_reference" {
		t.Fatalf("preview did not reject a second claim for a staged file: %+v", duplicate)
	}
	stale := makeInput(staleFile.ID)
	ready, err := repo.PreviewNativeRecordBatchNodeActions(ctx, owner, project.ID, stale)
	must(t, err)
	if !ready.CanApply || ready.PreviewHash == "" {
		t.Fatalf("independent files failed preview: %+v", ready)
	}
	_, err = db.ExecContext(ctx, `UPDATE project_attachments SET expires_at = uploaded_at + interval '1 microsecond'
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, owner.TenantID, project.ID, staleFile.ID)
	must(t, err)
	stale.PreviewHash = ready.PreviewHash
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, owner, project.ID, stale)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	var claims, completions int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM project_attachments WHERE (tenant_id, project_id) = ($1, $2) AND record_id IS NOT NULL),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id) = ($1, $2) AND event_type = 'work_item.node_completed')`,
		owner.TenantID, project.ID).Scan(&claims, &completions))
	if claims != 0 || completions != 0 {
		t.Fatalf("preview or failed confirmation wrote %d claims and %d completion events", claims, completions)
	}
	valid := makeInput(rightFile.ID)
	ready, err = repo.PreviewNativeRecordBatchNodeActions(ctx, owner, project.ID, valid)
	must(t, err)
	valid.PreviewHash = ready.PreviewHash
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, owner, project.ID, valid)
	must(t, err)
	for _, row := range []struct {
		record store.Record
		file   workitemfixture.WorkItemAttachment
		body   []byte
	}{{left, leftFile, leftBody}, {right, rightFile, rightBody}} {
		current, err := readWorkItemRecord(repo, ctx, owner, project.ID, row.record.ID)
		must(t, err)
		if current.Status != "released" || current.Revision != row.record.Revision+1 {
			t.Fatalf("unexpected completed work item: %+v", current)
		}
		assertAttachmentIDs(t, current, "evidence", row.file.ID)
		assertAttachmentTestDownload(t, repo, owner, project.ID, current.ID, row.file, row.body)
	}
}

func TestRecordBatchNodeActionPersistsReconciledStatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "批次联动修订验收")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types[0].IsTask = true
	release := publishDefinitionFixture(t, repo, owner, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "同一批次的节点唤醒", SpaceID: space.ID}, release.Revision)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	create := func(title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": {owner.MemberID}, "qa": {owner.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	a, b := create("第一个样例"), create("第二个样例")
	if b.ID < a.ID {
		a, b = b, a
	}
	_, err = db.ExecContext(ctx, `INSERT INTO record_plan_activity_dependencies
		(tenant_id, project_id, root_record_id, target_record_id, target_node_id, predecessor_record_id, predecessor_node_id, kind)
		VALUES ($1, $2, $3, $3, 'verify', $4, '', 'finish_to_start')`, owner.TenantID, project.ID, a.ID, b.ID)
	must(t, err)
	step := func(id, node string, values map[string]json.RawMessage) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.ActOnRecordNode(ctx, owner, project.ID, id, node, store.RecordNodeActionInput{
			Revision: batchNodeActionFixtureRevision(t, repo, owner, project.ID, id, node), Attempt: 1, Action: "confirm", Values: values,
		})
		must(t, err)
		return flow
	}
	aBefore := step(a.ID, "intake", map[string]json.RawMessage{"extended": json.RawMessage("true")})
	requireNodeState(t, aBefore, "verify", "waiting")
	requireNodeState(t, aBefore, "build", "active")
	bBefore := step(b.ID, "intake", map[string]json.RawMessage{"extended": json.RawMessage("false")})
	bBefore = step(b.ID, "build", nil)
	bBefore = step(b.ID, "quick", nil)
	requireNodeState(t, bBefore, "ship", "active")
	input := store.RecordBatchNodeActionInput{ExpectedConfigRevision: config.Revision, Items: []store.RecordBatchNodeActionItem{
		{ID: b.ID, NodeID: "ship", RecordNodeActionInput: store.RecordNodeActionInput{Revision: requireNodeState(t, bBefore, "ship", "active").ActionRevision, Attempt: 1, Action: "confirm"}},
		{ID: a.ID, NodeID: "build", RecordNodeActionInput: store.RecordNodeActionInput{Revision: requireNodeState(t, aBefore, "build", "active").ActionRevision, Attempt: 1, Action: "confirm"}},
	}}
	preview, err := repo.PreviewNativeRecordBatchNodeActions(ctx, owner, project.ID, input)
	must(t, err)
	if !preview.CanApply || preview.PreviewHash == "" {
		t.Fatalf("unrelated active branch and its sibling's predecessor failed preview: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, owner, project.ID, input)
	must(t, err)
	after, err := repo.RecordNodeFlow(ctx, owner, project.ID, a.ID)
	must(t, err)
	requireNodeState(t, after, "build", "completed")
	requireNodeState(t, after, "verify", "active")
	bAfter, err := repo.RecordNodeFlow(ctx, owner, project.ID, b.ID)
	must(t, err)
	requireNodeState(t, bAfter, "ship", "completed")
	if after.Revision != aBefore.Revision+2 || bAfter.Revision != bBefore.Revision+1 {
		t.Fatalf("batch did not persist the reconciled revisions: A %d to %d, B %d to %d",
			aBefore.Revision, after.Revision, bBefore.Revision, bAfter.Revision)
	}
}

func batchNodeActionFixtureRevision(t *testing.T, repo *store.Store, actor store.Principal, projectID, recordID, nodeID string) store.RecordNodeRevision {
	t.Helper()
	flow, err := repo.RecordNodeFlow(t.Context(), actor, projectID, recordID)
	must(t, err)
	revision := requireNodeState(t, flow, nodeID, "active").ActionRevision
	if !revision.Valid() {
		t.Fatalf("fixture has no action revision for %s / %s", recordID, nodeID)
	}
	return revision
}
