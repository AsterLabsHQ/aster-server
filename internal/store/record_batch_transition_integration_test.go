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

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/api"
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
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "逐条校验的批量流转"})
	must(t, err)
	for _, member := range []store.Principal{editor, other} {
		_, err = repo.SetProjectMember(ctx, owner, project.ID, member.MemberID, "editor")
		must(t, err)
	}
	_, err = repo.SetProjectMember(ctx, owner, project.ID, viewer.MemberID, "viewer")
	must(t, err)

	const workflow, target = "hotfix", "closed"
	const privateOld, privateNew = "private-batch-evidence-old", "private-batch-evidence-new"
	definition := sampleSpaceConfiguration()
	definition.Types[0].ActionPolicy = &store.WorkItemActionPolicy{
		BatchUpdate: &store.WorkItemActionRule{RoleIDs: []string{"developer"}},
		Transition:  &store.WorkItemActionRule{Assignees: true},
	}
	definition.Workflows[1].Statuses[1].ArchiveOnEnter = true
	definition.Types = append(definition.Types, store.SpaceType{ID: "delivery", Key: "delivery", Name: "节点交付",
		RoleIDs: []string{"qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"})
	definition.Workflows = append(definition.Workflows, store.SpaceWorkflow{
		ID: "delivery-flow", Key: "delivery-flow", Name: "节点交付", InitialStatusID: "queued",
		Statuses: []store.WorkflowStatus{{ID: "queued", Name: "排队", Category: "todo"},
			{ID: "active", Name: "处理中", Category: "in_progress"}, {ID: "done", Name: "完成", Category: "done"}},
		NodeFlow: &store.SpaceNodeFlow{StartNodeID: "check", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []store.SpaceWorkflowNode{{ID: "check", Name: "检查", Completion: "any", RoleIDs: []string{"qa"}}}},
	})
	publish := func() store.ProjectConfig {
		t.Helper()
		draft, err := repo.ProjectDefinitionDraft(ctx, owner, project.ID)
		must(t, err)
		saved, err := repo.SaveProjectDefinitionDraft(ctx, owner, project.ID, store.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition,
		})
		must(t, err)
		config, err := repo.PublishProjectDefinitionDraft(ctx, owner, project.ID, store.PublishProjectDefinitionDraftInput{
			Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
		})
		must(t, err)
		return config
	}
	createBug := func(title, assignee, qa, developer string) store.Record {
		t.Helper()
		row, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{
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
		entry := store.RecordBatchTransitionItem{ID: row.ID, Revision: row.Revision, Status: status}
		if evidence != "" {
			raw, err := json.Marshal(evidence)
			must(t, err)
			entry.TransitionValues = map[string]json.RawMessage{"evidence": raw}
		}
		return entry
	}
	oldConfig := publish()
	old := validBug("旧定义下完成即归档")
	oldIntent := store.RecordBatchTransitionInput{ExpectedConfigRevision: oldConfig.Revision,
		Items: []store.RecordBatchTransitionItem{item(old, target, privateOld)}}
	oldPreview, err := repo.PreviewRecordBatchTransition(ctx, editor, project.ID, oldIntent)
	must(t, err)
	if !oldPreview.CanApply || len(oldPreview.PreviewHash) != 64 {
		t.Fatalf("could not create a valid preview before configuration changed: %+v", oldPreview)
	}
	oldIntent.PreviewHash = oldPreview.PreviewHash
	definition.Workflows[1].Statuses[1].ArchiveOnEnter = false
	config := publish()
	fresh := validBug("新定义下完成后保留为活跃")
	missingValue := validBug("缺少必填表单值")
	batchDenied := createBug("没有批量权限", editor.MemberID, editor.MemberID, other.MemberID)
	transitionDenied := createBug("没有流转操作权限", other.MemberID, editor.MemberID, editor.MemberID)
	roleDenied := createBug("没有固定边角色", editor.MemberID, other.MemberID, editor.MemberID)
	node, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "流程节点负责状态", RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	}, "")
	must(t, err)
	assertProjectDefinitionOwner(t, old.DefinitionSource, project.ID)
	assertProjectDefinitionOwner(t, fresh.DefinitionSource, project.ID)
	if old.DefinitionSource.ProjectRevision != oldConfig.Revision || fresh.DefinitionSource.ProjectRevision != config.Revision || !node.HasNodeFlow {
		t.Fatalf("fixture failed to use distinct workflow pins and a node flow: old=%+v fresh=%+v node=%+v", old.DefinitionSource, fresh.DefinitionSource, node)
	}

	const headerKey = "Idempotency-Key"
	const token = "batch-transition-http-fixture-token"
	serverFor := func(actor store.Principal) *kratoshttp.Server {
		t.Helper()
		server := kratoshttp.NewServer()
		must(t, api.Register(server, repo, api.Config{Demo: true, TenantID: actor.TenantID, MemberID: actor.MemberID, BearerToken: token}))
		return server
	}
	editorServer, ownerServer, viewerServer := serverFor(editor), serverFor(owner), serverFor(viewer)
	send := func(server *kratoshttp.Server, suffix string, input store.RecordBatchTransitionInput, key string, status int, output any) string {
		t.Helper()
		inputJSON, err := json.Marshal(input)
		must(t, err)
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project.ID+"/records/batch-transition:"+suffix, bytes.NewReader(inputJSON))
		request.Header.Set("Authorization", "Bearer "+token)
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
	assertHTTPError := func(server *kratoshttp.Server, action string, input store.RecordBatchTransitionInput, key string, status int, code string) {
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
		if !row.Allowed || row.Code != "" || row.WillArchive != (row.ID == old.ID) {
			t.Fatalf("preview incorrectly reported whether the pinned status archives: %+v", row)
		}
	}
	input.PreviewHash = confirmation.PreviewHash
	_, err = repo.SetProjectMember(ctx, owner, project.ID, editor.MemberID, "viewer")
	must(t, err)
	assertHTTPError(editorServer, "apply", input, key, http.StatusForbidden, "project_read_only")
	_, err = repo.SetProjectMember(ctx, owner, project.ID, editor.MemberID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, installStatusAutomationApp(t, repo, owner, project), nil)
	_, err = repo.PreviewRecordBatchTransition(ctx, app, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.ApplyRecordBatchTransition(ctx, app, project.ID, input)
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
	updatedTitle := "预览后修改过标题"
	fresh, err = repo.UpdateRecord(ctx, owner, project.ID, fresh.ID, store.UpdateRecordInput{Revision: fresh.Revision, Title: &updatedTitle})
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
		row, err := repo.Record(ctx, owner, project.ID, original.ID)
		must(t, err)
		if row.Revision != original.Revision || row.Status != original.Status || row.ArchivedAt != nil || row.Values["evidence"] != nil {
			t.Fatalf("batch left a partial transition after later write failed: %+v", row)
		}
	}

	var receipt store.RecordBatchUpdateResult
	send(editorServer, "apply", input, key, http.StatusOK, &receipt)
	if receipt.ConfigRevision != config.Revision || len(receipt.Items) != 2 || receipt.Items[0].ID != orderedIDs[0] || receipt.Items[1].ID != orderedIDs[1] {
		t.Fatalf("unexpected batch transition receipt: %+v", receipt)
	}
	assertBatchLifecycleRevisions(t, receipt.Items, old, fresh)
	archive, err := repo.ArchivedRecords(ctx, owner, project.ID, store.RecordPageQuery{})
	must(t, err)
	current, err := repo.Record(ctx, owner, project.ID, fresh.ID)
	must(t, err)
	if len(archive.Items) != 1 || archive.Items[0].ID != old.ID || archive.Items[0].ArchivedAt == nil || current.ArchivedAt != nil {
		t.Fatalf("batch ignored pinned auto-archive behaviour: active=%+v archive=%+v", current, archive.Items)
	}
	archived := archive.Items[0]
	for _, result := range []struct {
		row      store.Record
		revision int64
		evidence string
	}{{archived, oldConfig.Revision, privateOld}, {current, config.Revision, privateNew}} {
		var evidence string
		must(t, json.Unmarshal(result.row.Values["evidence"], &evidence))
		if result.row.Status != target || result.row.WorkflowID != workflow || result.row.DefinitionSource == nil ||
			result.row.DefinitionSource.ProjectRevision != result.revision || evidence != result.evidence {
			t.Fatalf("batch lost row-specific form value or workflow pin: %+v", result.row)
		}
	}
	assertArchiveTransitionEvents(t, db, owner, project.ID, archived, "open", editor.MemberID)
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
	var replay store.RecordBatchUpdateResult
	send(editorServer, "apply", input, key, http.StatusOK, &replay)
	if !reflect.DeepEqual(replay, receipt) || counts() != after || after[2] != beforeFailure[2]+1 {
		t.Fatalf("retry emitted extra events or did not return the original receipt: receipt=%+v replay=%+v", receipt, replay)
	}
}
