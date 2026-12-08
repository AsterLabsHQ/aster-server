package store_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordBatchTransitionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	other := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	project, err := createProjectInOwnSpace(repo, ctx, owner, store.CreateProjectInput{Name: "逐条校验的批量流转"})
	must(t, err)
	for _, member := range []store.Principal{editor, other} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	const workflow, target = "hotfix", "closed"
	const privateOld, privateNew = "private-batch-evidence-old", "private-batch-evidence-new"
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	privateReaders, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "Private transition field readers", MemberIDs: []string{owner.MemberID},
	})
	must(t, err)
	const privateField = "private-transition-note"
	definition := sampleProjectDefinition()
	definition.Fields = append(definition.Fields, store.ProjectField{ID: privateField, Key: privateField, Name: "Private note", Kind: "text"})
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: privateField, ReadGroupIDs: []string{privateReaders.ID}})
	definition.Types[0].ActionPolicy = &store.WorkItemActionPolicy{
		BatchUpdate: &store.WorkItemActionRule{RoleIDs: []string{"developer"}},
		Transition:  &store.WorkItemActionRule{Assignees: true},
	}
	definition.Workflows[1].Statuses[1].Name = "旧版已通过"
	definition.Types = append(definition.Types, store.ProjectWorkItemType{ID: "delivery", Key: "delivery", Name: "节点交付",
		RoleIDs: []string{"qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"})
	definition.Workflows = append(definition.Workflows, store.ProjectWorkflow{
		ID: "delivery-flow", Key: "delivery-flow", Name: "节点交付", InitialStatusID: "queued",
		Statuses: []store.WorkflowStatus{{ID: "queued", Name: "排队", Category: "todo"},
			{ID: "active", Name: "处理中", Category: "in_progress"}, {ID: "done", Name: "完成", Category: "done"}},
		NodeFlow: &store.ProjectNodeFlow{StartNodeID: "check", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []store.ProjectWorkflowNode{{ID: "check", Name: "检查", Completion: "any", RoleIDs: []string{"qa"}}}},
	})
	publish := func() store.ProjectConfig {
		t.Helper()
		draft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		saved, err := definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition,
		})
		must(t, err)
		config, err := definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.PublishProjectDefinitionDraftInput{
			Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
		})
		must(t, err)
		return config
	}
	createBug := func(title, assignee, qa, developer string) store.Record {
		t.Helper()
		row, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
			TypeID: "bug", Title: title, WorkflowID: workflow, AssigneeIDs: []string{assignee},
			RoleAssignments: map[string][]string{"qa": {qa}, "developer": {developer}},
		}, "")
		must(t, err)
		return row
	}
	validBug := func(title string) store.Record {
		t.Helper()
		return createBug(title, editor.MemberID, editor.MemberID, editor.MemberID)
	}
	item := func(row store.Record, status, evidence string) store.RecordBatchTransitionItem {
		t.Helper()
		entry := store.RecordBatchTransitionItem{ID: row.ID, Revision: currentWorkItemRevision(t, repo, editor, project.ID, row.ID), Status: status}
		if evidence != "" {
			raw, err := json.Marshal(evidence)
			must(t, err)
			entry.TransitionValues = map[string]json.RawMessage{"evidence": raw}
		}
		return entry
	}
	oldConfig := publish()
	old := validBug("旧定义下完成")
	oldIntent := store.RecordBatchTransitionInput{ExpectedConfigRevision: oldConfig.Revision,
		Items: []store.RecordBatchTransitionItem{item(old, target, privateOld)}}
	oldPreview, err := previewWorkItemBatchTransition(repo, ctx, editor, project.ID, oldIntent)
	must(t, err)
	if !oldPreview.CanApply || len(oldPreview.PreviewHash) != 64 {
		t.Fatalf("could not create a valid preview before configuration changed: %+v", oldPreview)
	}
	oldIntent.PreviewHash = oldPreview.PreviewHash
	definition.Workflows[1].Statuses[1].Name = "新版已通过"
	config := publish()
	fresh := validBug("新定义下完成")
	missingValue := validBug("缺少必填表单值")
	batchDenied := createBug("没有批量权限", editor.MemberID, editor.MemberID, other.MemberID)
	transitionDenied := createBug("没有流转操作权限", other.MemberID, editor.MemberID, editor.MemberID)
	roleDenied := createBug("没有固定边角色", editor.MemberID, other.MemberID, editor.MemberID)
	node, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "流程节点负责状态", RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	}, "")
	must(t, err)
	if !node.HasNodeFlow {
		t.Fatalf("fixture failed to use distinct workflow pins and a node flow: old=%+v fresh=%+v node=%+v", old, fresh, node)
	}

	const headerKey = "Idempotency-Key"
	serverFor := func(actor store.Principal) http.Handler {
		t.Helper()
		server := memberAPI(t, repo, actor)
		return server
	}
	editorServer, ownerServer, viewerServer := serverFor(editor), serverFor(owner), serverFor(viewer)
	send := func(server http.Handler, suffix string, input store.RecordBatchTransitionInput, key string, status int, output any) string {
		t.Helper()
		inputJSON, err := json.Marshal(input)
		must(t, err)
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project.ID+"/records/batch-transition:"+suffix, bytes.NewReader(inputJSON))
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set(headerKey, key)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != status || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("batch transition %s returned %d, want %d with no-store: %s", suffix, response.Code, status, response.Body)
		}
		if output != nil {
			must(t, json.Unmarshal(response.Body.Bytes(), output))
		}
		return response.Body.String()
	}
	assertHTTPError := func(server http.Handler, action string, input store.RecordBatchTransitionInput, key string, status int, code string) {
		t.Helper()
		if body := send(server, action, input, key, status, nil); !strings.Contains(body, `"`+code+`"`) {
			t.Fatalf("batch transition %s did not report %s: %s", action, code, body)
		}
	}
	counts := func() [3]int {
		t.Helper()
		var result [3]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM idempotency_keys WHERE (tenant_id,project_id)=($1,$2))`, owner.TenantID, project.ID).
			Scan(&result[0], &result[1], &result[2]))
		return result
	}
	preview := func(input store.RecordBatchTransitionInput, allowed bool) store.RecordBatchUpdatePreview {
		t.Helper()
		before := counts()
		var result store.RecordBatchUpdatePreview
		send(editorServer, "preview", input, "", http.StatusOK, &result)
		if result.ConfigRevision != config.Revision || result.CanApply != allowed || len(result.Items) != len(input.Items) ||
			(allowed && len(result.PreviewHash) != 64) || (!allowed && result.PreviewHash != "") || before != counts() {
			t.Fatalf("preview returned unexpected data or modified history: %+v", result)
		}
		return result
	}
	badRows := store.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision, Items: []store.RecordBatchTransitionItem{
		item(missingValue, target, ""), item(batchDenied, target, privateOld), item(transitionDenied, target, privateOld),
		item(roleDenied, target, privateOld), item(node, "done", ""), item(old, "open", ""), item(fresh, target, privateNew),
	}}
	denied := preview(badRows, false)
	wantReasons := map[string]string{missingValue.ID: "transition_required_field", batchDenied.ID: "record_action_forbidden",
		transitionDenied.ID: "record_action_forbidden", roleDenied.ID: "transition_role_required", node.ID: "record_uses_node_flow",
		old.ID: "record_already_in_status", fresh.ID: ""}
	for _, row := range denied.Items {
		code, found := wantReasons[row.ID]
		if !found || row.Code != code || row.Allowed != (code == "") {
			t.Fatalf("wrong per-row authorization or validation: %+v (want %q)", row, code)
		}
		delete(wantReasons, row.ID)
	}

	input := store.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision,
		Items: []store.RecordBatchTransitionItem{item(fresh, target, privateNew), item(old, target, privateOld)}}
	const key = "finish-verified-batch"
	assertHTTPError(viewerServer, "preview", input, "", http.StatusForbidden, "project_read_only")
	confirmation := preview(input, true)
	for _, row := range confirmation.Items {
		if !row.Allowed || row.Code != "" || row.WillArchive {
			t.Fatalf("ordinary transition preview unexpectedly reports archive: %+v", row)
		}
	}
	fresh, err = updateRecordForTest(repo, ctx, owner, project.ID, fresh.ID, store.UpdateRecordInput{
		Revision: fresh.Revision, Values: map[string]json.RawMessage{privateField: json.RawMessage(`"hidden after preview"`)},
	})
	must(t, err)
	visible, err := readWorkItemRecord(repo, ctx, editor, project.ID, fresh.ID)
	must(t, err)
	if _, exposed := visible.Values[privateField]; exposed || !reflect.DeepEqual(confirmation, preview(input, true)) {
		t.Fatal("an unreadable field edit changed the editor's confirmed transition preview")
	}
	input.PreviewHash = confirmation.PreviewHash
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "viewer")
	must(t, err)
	assertHTTPError(editorServer, "apply", input, key, http.StatusForbidden, "project_read_only")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, installStatusAutomationApp(t, repo, owner, project), nil)
	_, err = previewWorkItemBatchTransition(repo, ctx, app, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = applyWorkItemBatchTransition(repo, ctx, app, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	// A different actor cannot reuse the confirmation, even when the same rows are visible.
	assertHTTPError(ownerServer, "apply", input, key, http.StatusConflict, "invalid_record_batch_preview")
	changedAnswer := input
	changedAnswer.Items = slices.Clone(input.Items)
	changedAnswer.Items[0] = item(fresh, target, "different valid answer")
	assertHTTPError(editorServer, "apply", changedAnswer, key, http.StatusConflict, "invalid_record_batch_preview")
	staleConfig := oldIntent
	staleConfig.PreviewHash = ""
	assertHTTPError(editorServer, "preview", staleConfig, "", http.StatusConflict, "stale_config_revision")
	assertHTTPError(editorServer, "apply", oldIntent, key, http.StatusConflict, "stale_config_revision")
	originalTitle := fresh.Title
	updatedTitle := "预览后修改过标题"
	fresh, err = updateRecordForTest(repo, ctx, owner, project.ID, fresh.ID, store.UpdateRecordInput{Revision: fresh.Revision, Title: &updatedTitle})
	must(t, err)
	fresh, err = updateRecordForTest(repo, ctx, owner, project.ID, fresh.ID, store.UpdateRecordInput{
		Revision: fresh.Revision, Title: &originalTitle,
	})
	must(t, err)
	assertHTTPError(editorServer, "apply", input, key, http.StatusConflict, "stale_revision")
	input.Items[0] = item(fresh, target, privateNew)
	input.PreviewHash = ""
	input.PreviewHash = preview(input, true).PreviewHash

	orderedIDs := []string{old.ID, fresh.ID}
	slices.Sort(orderedIDs)
	beforeFailure := counts()
	_, err = db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE event_outbox ADD CONSTRAINT test_fail_batch_transition_second
		CHECK (event_type <> 'work_item.status_changed' OR (payload #>> '{resource,id}') <> '%s') NOT VALID`, orderedIDs[1]))
	must(t, err)
	send(editorServer, "apply", input, key, http.StatusInternalServerError, nil)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_fail_batch_transition_second`)
	must(t, err)
	if counts() != beforeFailure {
		t.Fatalf("later outbox failure persisted partial audit, events or receipt: before=%v after=%v", beforeFailure, counts())
	}
	for _, original := range []store.Record{old, fresh} {
		row, err := readWorkItemRecord(repo, ctx, owner, project.ID, original.ID)
		must(t, err)
		if row.Revision != original.Revision || row.Status != original.Status || row.ArchivedAt != nil || row.Values["evidence"] != nil {
			t.Fatalf("batch left a partial transition after later write failed: %+v", row)
		}
	}

	var receipt store.WorkItemBatchResult
	send(editorServer, "apply", input, key, http.StatusOK, &receipt)
	if receipt.ConfigRevision != config.Revision || len(receipt.Items) != 2 || receipt.Items[0].ID != orderedIDs[0] || receipt.Items[1].ID != orderedIDs[1] {
		t.Fatalf("unexpected batch transition receipt: %+v", receipt)
	}
	oldCurrent, err := readWorkItemRecord(repo, ctx, owner, project.ID, old.ID)
	must(t, err)
	current, err := readWorkItemRecord(repo, ctx, owner, project.ID, fresh.ID)
	must(t, err)
	if oldCurrent.ArchivedAt != nil || current.ArchivedAt != nil ||
		oldCurrent.Revision != old.Revision+1 || current.Revision != fresh.Revision+1 {
		t.Fatalf("ordinary batch transitions did not revise both active items: old=%+v current=%+v", oldCurrent, current)
	}
	for _, item := range receipt.Items {
		if !item.Revision.Valid() || (item.ID == fresh.ID && item.Revision != currentWorkItemRevision(t, repo, editor, project.ID, fresh.ID)) {
			t.Fatalf("transition receipt did not return the caller's current revision: %+v", item)
		}
	}
	for _, result := range []struct {
		row      store.Record
		revision int64
		evidence string
	}{{oldCurrent, oldConfig.Revision, privateOld}, {current, config.Revision, privateNew}} {
		var evidence string
		must(t, json.Unmarshal(result.row.Values["evidence"], &evidence))
		if result.row.Status != target || result.row.WorkflowID != workflow || evidence != result.evidence {
			t.Fatalf("batch lost row-specific form value or workflow pin: %+v", result.row)
		}
	}
	var eventOrder string
	var publicEvents int
	must(t, db.QueryRowContext(ctx, `SELECT COALESCE(string_agg(event.payload #>> '{resource,id}', ',' ORDER BY event.position), ''),
		count(*) FILTER (WHERE event.customer_visible AND event.customer_payload #>> '{actor,kind}'='member'
			AND event.customer_payload #>> '{data,previousStatus}'='open' AND event.customer_payload #>> '{data,status}'='closed'
			AND position($3 in event.customer_payload::text)=0 AND position($4 in event.customer_payload::text)=0)
		FROM event_outbox event WHERE (event.tenant_id,event.project_id,event.event_type)=($1,$2,'work_item.status_changed')`,
		owner.TenantID, project.ID, privateOld, privateNew).Scan(&eventOrder, &publicEvents))
	if eventOrder != strings.Join(orderedIDs, ",") || publicEvents != 2 {
		t.Fatalf("batch status events lost order, projection, or privacy: order=%q public=%d", eventOrder, publicEvents)
	}
	after := counts()
	var replay store.WorkItemBatchResult
	send(editorServer, "apply", input, key, http.StatusOK, &replay)
	if !reflect.DeepEqual(replay, receipt) || counts() != after || after[2] != beforeFailure[2]+1 {
		t.Fatalf("retry emitted extra events or did not return the original receipt: receipt=%+v replay=%+v", receipt, replay)
	}
}
