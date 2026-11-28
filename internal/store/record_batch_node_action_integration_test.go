package store_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordBatchNodeActionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	other := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	viewer := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	space, err := repo.CreateSpace(ctx, owner, "批量节点流程")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types[0].IsTask = true
	definition.Types[0].ActionPolicy = &store.WorkItemActionPolicy{
		BatchUpdate: &store.WorkItemActionRule{RoleIDs: []string{"lead", "developer"}},
	}
	publish := func() store.SpaceRelease {
		t.Helper()
		draft, err := repo.SaveSpaceDraft(ctx, owner, space.ID, definition)
		must(t, err)
		release, err := repo.PublishSpaceDraft(ctx, owner, space.ID, draft.Revision)
		must(t, err)
		definition.Revision = draft.Revision
		return release
	}
	first := publish()
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "多版本节点操作", SpaceID: space.ID, SpaceReleaseRevision: first.Revision,
	})
	must(t, err)
	for _, member := range []store.Principal{reviewer, other} {
		_, err = repo.SetProjectMember(ctx, owner, project.ID, member.MemberID, "editor")
		must(t, err)
	}
	_, err = repo.SetProjectMember(ctx, owner, project.ID, viewer.MemberID, "viewer")
	must(t, err)
	load := func(recordID string) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, owner, project.ID, recordID)
		must(t, err)
		return flow
	}
	entry := func(flow store.RecordNodeFlow, nodeID string, values map[string]json.RawMessage) store.RecordBatchNodeActionItem {
		t.Helper()
		attempt := requireNodeState(t, flow, nodeID, "active").Attempt
		return store.RecordBatchNodeActionItem{ID: flow.RecordID, NodeID: nodeID,
			RecordNodeActionInput: store.RecordNodeActionInput{Revision: flow.Revision, Attempt: attempt, Action: "confirm", Values: values}}
	}
	confirm := func(actor store.Principal, flow store.RecordNodeFlow, nodeID string, values map[string]json.RawMessage) store.RecordNodeFlow {
		t.Helper()
		item := entry(flow, nodeID, values)
		updated, err := repo.ActOnRecordNode(ctx, actor, project.ID, item.ID, nodeID, item.RecordNodeActionInput)
		must(t, err)
		return updated
	}
	create := func(title, developer string, qa []string) store.RecordNodeFlow {
		t.Helper()
		record, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": {developer}, "qa": qa}}, "")
		must(t, err)
		return confirm(owner, load(record.ID), "intake", map[string]json.RawMessage{"extended": json.RawMessage("true")})
	}
	both := []string{reviewer.MemberID, other.MemberID}
	older := confirm(other, create("历史版本的最后一票", reviewer.MemberID, both), "verify", nil)
	definition.Workflows[0].NodeFlow.Nodes[2].Name = "新版验证节点"
	second := publish()
	config, err := repo.AdoptProjectSpaceRelease(ctx, owner, project.ID, 1, second.Revision)
	must(t, err)
	newer := create("当前版本的第一票", reviewer.MemberID, both)
	denied := create("能签核但无批量授权", other.MemberID, both)
	notAssigned := create("有批量授权但无签核资格", reviewer.MemberID, []string{other.MemberID})
	const privateEvidence = "private-batch-node-form-answer"
	const privateReturn = "private-batch-node-return-reason"
	answers := map[string]json.RawMessage{"evidence": json.RawMessage(`"` + privateEvidence + `"`)}
	oldEntry, newEntry := entry(older, "verify", answers), entry(newer, "verify", nil)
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
		result, err := repo.PreviewRecordBatchNodeAction(ctx, actor, project.ID, store.RecordBatchNodeActionInput{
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
	preview(reviewer, []store.RecordBatchNodeActionItem{entry(older, "verify", nil), entry(newer, "verify", answers),
		entry(denied, "verify", nil), entry(notAssigned, "verify", nil)}, map[string]string{
		older.RecordID: "transition_required_field", newer.RecordID: "node_values_requires_completion",
		denied.RecordID: "record_action_forbidden", notAssigned.RecordID: "node_role_required",
	})
	preview(reviewer, []store.RecordBatchNodeActionItem{badRound}, map[string]string{newer.RecordID: "node_attempt_conflict"})
	input := store.RecordBatchNodeActionInput{ExpectedConfigRevision: config.Revision, Items: []store.RecordBatchNodeActionItem{newEntry, oldEntry},
		IdempotencyKey: "node-votes"}
	input.PreviewHash = preview(reviewer, input.Items, nil)
	_, err = repo.PreviewRecordBatchNodeAction(ctx, viewer, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = repo.ApplyRecordBatchNodeAction(ctx, owner, project.ID, input)
	requireDomainError(t, err, http.StatusConflict, "invalid_record_batch_preview")
	changed := input
	changed.Items = []store.RecordBatchNodeActionItem{badRound, oldEntry}
	_, err = repo.ApplyRecordBatchNodeAction(ctx, reviewer, project.ID, changed)
	requireDomainError(t, err, http.StatusConflict, "invalid_record_batch_preview")
	app := issueEventTestPrincipal(t, repo, installStatusAutomationApp(t, repo, owner, project), nil)
	_, err = repo.PreviewRecordBatchNodeAction(ctx, app, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.ApplyRecordBatchNodeAction(ctx, app, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	ids := []string{older.RecordID, newer.RecordID}
	slices.Sort(ids)
	oldBefore, newBefore := load(older.RecordID), load(newer.RecordID)
	before := counts()
	_, err = db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE event_outbox ADD CONSTRAINT test_fail_second_batch_node
		CHECK (event_type <> 'work_item.node_confirmed' OR (payload #>> '{resource,id}') <> '%s') NOT VALID`, ids[1]))
	must(t, err)
	_, err = repo.ApplyRecordBatchNodeAction(ctx, reviewer, project.ID, input)
	if err == nil {
		t.Fatal("second node event did not trigger a write failure")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_fail_second_batch_node`)
	must(t, err)
	if counts() != before || !reflect.DeepEqual(load(older.RecordID), oldBefore) || !reflect.DeepEqual(load(newer.RecordID), newBefore) {
		t.Fatal("failed batch persisted node progress, audit, event, or receipt")
	}
	receipt, err := repo.ApplyRecordBatchNodeAction(ctx, reviewer, project.ID, input)
	must(t, err)
	if len(receipt.Items) != 2 || receipt.Items[0].ID != ids[0] || receipt.Items[1].ID != ids[1] {
		t.Fatalf("unordered or incomplete receipt: %+v", receipt)
	}
	older, newer = load(older.RecordID), load(newer.RecordID)
	for _, item := range receipt.Items {
		if current := load(item.ID); current.Revision != item.Revision {
			t.Fatalf("receipt does not return final revision: %+v", item)
		}
	}
	requireNodeState(t, older, "verify", "completed")
	partial := requireNodeState(t, newer, "verify", "active")
	if older.SpaceReleaseRevision != first.Revision || newer.SpaceReleaseRevision != second.Revision ||
		!slices.Equal(partial.ConfirmedMemberIDs, []string{reviewer.MemberID}) {
		t.Fatalf("batch ignored individual workflow pins or votes: old=%+v new=%+v", older, newer)
	}
	oldRecord, err := repo.Record(ctx, owner, project.ID, older.RecordID)
	must(t, err)
	if string(oldRecord.Values["evidence"]) != string(answers["evidence"]) {
		t.Fatalf("final node vote did not save its form: %+v", oldRecord.Values)
	}
	afterVotes := counts()
	slices.Reverse(input.Items)
	replayed, err := repo.ApplyRecordBatchNodeAction(ctx, reviewer, project.ID, input)
	must(t, err)
	if !reflect.DeepEqual(replayed, receipt) || counts() != afterVotes || afterVotes[2] != before[2]+1 {
		t.Fatalf("replay changed events or receipt: first=%+v replay=%+v", receipt, replayed)
	}

	older = confirm(reviewer, older, "build", nil)
	newer = confirm(reviewer, confirm(other, newer, "verify", answers), "build", nil)
	returns := []store.RecordBatchNodeActionItem{entry(older, "ship", nil), entry(newer, "ship", nil)}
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
	_, err = repo.ApplyRecordBatchNodeAction(ctx, owner, project.ID, store.RecordBatchNodeActionInput{
		ExpectedConfigRevision: config.Revision, Items: conflicting, PreviewHash: conflictHash, IdempotencyKey: "node-dependent-return",
	})
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	if counts() != beforeConflict || load(early.ID).Revision != early.Revision || load(late.ID).Revision != late.Revision {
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
	_, err = repo.ApplyRecordBatchNodeAction(ctx, owner, project.ID, store.RecordBatchNodeActionInput{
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
}

func TestRecordBatchNodeAttachmentClaimsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "批量节点附件验收")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types[0].IsTask = true
	definition.Fields[1].Kind = "attachment"
	definition.Workflows[0].NodeFlow = &store.SpaceNodeFlow{
		StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
		Nodes: []store.SpaceWorkflowNode{{ID: "intake", Name: "提交交付材料", Completion: "any", RoleIDs: []string{"lead"}, FormID: "verification-form"}},
	}
	release := publishAccessPolicyRelease(t, repo, owner, space.ID, definition)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "批量提交附件", SpaceID: space.ID, SpaceReleaseRevision: release.Revision,
	})
	must(t, err)
	config, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	create := func(title string) store.Record {
		t.Helper()
		record, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{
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
			{ID: left.ID, NodeID: "intake", RecordNodeActionInput: store.RecordNodeActionInput{Revision: left.Revision, Attempt: 1, Action: "confirm",
				Values: map[string]json.RawMessage{"evidence": attachmentFieldValue(t, leftFile.ID)}}},
			{ID: right.ID, NodeID: "intake", RecordNodeActionInput: store.RecordNodeActionInput{Revision: right.Revision, Attempt: 1, Action: "confirm",
				Values: map[string]json.RawMessage{"evidence": attachmentFieldValue(t, rightID)}}},
		}}
	}
	duplicate, err := repo.PreviewRecordBatchNodeAction(ctx, owner, project.ID, makeInput(leftFile.ID))
	must(t, err)
	if duplicate.CanApply || duplicate.PreviewHash != "" || len(duplicate.Items) != 2 || !duplicate.Items[0].Allowed ||
		duplicate.Items[1].Code != "invalid_attachment_reference" {
		t.Fatalf("preview did not reject a second claim for a staged file: %+v", duplicate)
	}
	stale := makeInput(staleFile.ID)
	ready, err := repo.PreviewRecordBatchNodeAction(ctx, owner, project.ID, stale)
	must(t, err)
	if !ready.CanApply || ready.PreviewHash == "" {
		t.Fatalf("independent files failed preview: %+v", ready)
	}
	_, err = db.ExecContext(ctx, `UPDATE project_attachments SET expires_at = uploaded_at + interval '1 microsecond'
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, owner.TenantID, project.ID, staleFile.ID)
	must(t, err)
	stale.PreviewHash = ready.PreviewHash
	_, err = repo.ApplyRecordBatchNodeAction(ctx, owner, project.ID, stale)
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
	ready, err = repo.PreviewRecordBatchNodeAction(ctx, owner, project.ID, valid)
	must(t, err)
	valid.PreviewHash = ready.PreviewHash
	result, err := repo.ApplyRecordBatchNodeAction(ctx, owner, project.ID, valid)
	must(t, err)
	if len(result.Items) != 2 {
		t.Fatalf("incomplete node batch receipt: %+v", result)
	}
	for _, row := range []struct {
		record store.Record
		file   store.WorkItemAttachment
		body   []byte
	}{{left, leftFile, leftBody}, {right, rightFile, rightBody}} {
		current, err := repo.Record(ctx, owner, project.ID, row.record.ID)
		must(t, err)
		if current.Status != "released" || current.Revision != row.record.Revision+1 {
			t.Fatalf("unexpected completed work item: %+v", current)
		}
		assertAttachmentIDs(t, current, "evidence", row.file.ID)
		assertAttachmentTestDownload(t, repo, owner, project.ID, current.ID, row.file, row.body)
	}
}

func TestRecordBatchNodeActionReturnsReconciledRevisionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "批次联动修订验收")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types[0].IsTask = true
	release := publishAccessPolicyRelease(t, repo, owner, space.ID, definition)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "同一批次的节点唤醒", SpaceID: space.ID, SpaceReleaseRevision: release.Revision,
	})
	must(t, err)
	config, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	create := func(title string) store.Record {
		t.Helper()
		record, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title,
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
	step := func(id string, revision int64, node string, values map[string]json.RawMessage) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.ActOnRecordNode(ctx, owner, project.ID, id, node, store.RecordNodeActionInput{
			Revision: revision, Attempt: 1, Action: "confirm", Values: values,
		})
		must(t, err)
		return flow
	}
	aBefore := step(a.ID, a.Revision, "intake", map[string]json.RawMessage{"extended": json.RawMessage("true")})
	requireNodeState(t, aBefore, "verify", "waiting")
	requireNodeState(t, aBefore, "build", "active")
	bBefore := step(b.ID, b.Revision, "intake", map[string]json.RawMessage{"extended": json.RawMessage("false")})
	bBefore = step(b.ID, bBefore.Revision, "build", nil)
	bBefore = step(b.ID, bBefore.Revision, "quick", nil)
	requireNodeState(t, bBefore, "ship", "active")
	input := store.RecordBatchNodeActionInput{ExpectedConfigRevision: config.Revision, Items: []store.RecordBatchNodeActionItem{
		{ID: b.ID, NodeID: "ship", RecordNodeActionInput: store.RecordNodeActionInput{Revision: bBefore.Revision, Attempt: 1, Action: "confirm"}},
		{ID: a.ID, NodeID: "build", RecordNodeActionInput: store.RecordNodeActionInput{Revision: aBefore.Revision, Attempt: 1, Action: "confirm"}},
	}}
	preview, err := repo.PreviewRecordBatchNodeAction(ctx, owner, project.ID, input)
	must(t, err)
	if !preview.CanApply || preview.PreviewHash == "" {
		t.Fatalf("unrelated active branch and its sibling's predecessor failed preview: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	result, err := repo.ApplyRecordBatchNodeAction(ctx, owner, project.ID, input)
	must(t, err)
	after, err := repo.RecordNodeFlow(ctx, owner, project.ID, a.ID)
	must(t, err)
	requireNodeState(t, after, "build", "completed")
	requireNodeState(t, after, "verify", "active")
	want := []store.RecordBatchUpdateItem{{ID: a.ID, Revision: aBefore.Revision + 2}, {ID: b.ID, Revision: bBefore.Revision + 1}}
	if !slices.Equal(want, result.Items) || after.Revision != want[0].Revision {
		t.Fatalf("receipt omitted the later reconciliation revision: actual=%+v want=%+v flowRevision=%d", result.Items, want, after.Revision)
	}
}
