package server_test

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

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordBatchTransitionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	other := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "逐条校验的批量流转"})
	must(t, err)
	for _, member := range []testworld.Actor{editor, other} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	const workflow, target = "hotfix", "closed"
	const privateOld, privateNew = "private-batch-evidence-old", "private-batch-evidence-new"
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	privateReaders, err := world.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, owner), owner.RequestID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "Private transition field readers", MemberIDs: []string{owner.MemberID},
	})
	must(t, err)
	const privateField = "private-transition-note"
	definition := projectfixture.SampleDefinition()
	definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: privateField, Key: privateField, Name: "Private note", Kind: "text"})
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: privateField, ReadGroupIDs: []string{privateReaders.ID}})
	definition.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{
		BatchUpdate: &configmodel.WorkItemActionRule{RoleIDs: []string{"developer"}},
		Transition:  &configmodel.WorkItemActionRule{Assignees: true},
	}
	// The form of this transition needs a field that only its readers may fill in.
	definition.Workflows[1].Statuses = append(definition.Workflows[1].Statuses, configmodel.WorkflowStatus{ID: "sealed", Name: "已封存", Category: "done"})
	definition.Workflows[1].Transitions = append(definition.Workflows[1].Transitions,
		configmodel.ProjectWorkflowTransition{From: "open", To: "sealed", FormID: "seal"})
	definition.Forms = append(definition.Forms, configmodel.ProjectForm{ID: "seal", Key: "seal", Name: "封存表单", TypeID: "bug", Context: "transition",
		Fields: []configmodel.ProjectFormField{{FieldID: privateField, Required: true}}})
	definition.Workflows[1].Statuses[1].Name = "旧版已通过"
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "delivery", Key: "delivery", Name: "节点交付",
		RoleIDs: []string{"qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"})
	definition.Workflows = append(definition.Workflows, configmodel.ProjectWorkflow{
		ID: "delivery-flow", Key: "delivery-flow", Name: "节点交付", InitialStatusID: "queued",
		Statuses: []configmodel.WorkflowStatus{{ID: "queued", Name: "排队", Category: "todo"},
			{ID: "active", Name: "处理中", Category: "in_progress"}, {ID: "done", Name: "完成", Category: "done"}},
		NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "check", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []configmodel.ProjectWorkflowNode{{ID: "check", Name: "检查", Completion: "any", CompletionTips: "核对交付物", RoleIDs: []string{"qa"}}}},
	})
	publish := func() configmodel.ProjectConfig {
		t.Helper()
		draft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), project.ID)
		must(t, err)
		saved, err := world.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), project.ID, configmodel.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition,
		})
		must(t, err)
		config, err := world.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
			Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
		})
		must(t, err)
		return config
	}
	createBug := func(title, assignee, qa, developer string) workitemmodel.Record {
		t.Helper()
		row, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "bug", Title: title, WorkflowID: workflow, AssigneeIDs: []string{assignee},
			RoleAssignments: map[string][]string{"qa": {qa}, "developer": {developer}},
		}, "")
		must(t, err)
		return row
	}
	validBug := func(title string) workitemmodel.Record {
		t.Helper()
		return createBug(title, editor.MemberID, editor.MemberID, editor.MemberID)
	}
	item := func(row workitemmodel.Record, status, evidence string) workitemdata.RecordBatchTransitionItem {
		t.Helper()
		entry := workitemdata.RecordBatchTransitionItem{ID: row.ID, Revision: currentWorkItemRevision(t, world, editor, project.ID, row.ID), Status: status}
		if evidence != "" {
			raw, err := json.Marshal(evidence)
			must(t, err)
			entry.TransitionValues = map[string]json.RawMessage{"evidence": raw}
		}
		return entry
	}
	oldConfig := publish()
	old := validBug("旧定义下完成")
	oldIntent := workitembiz.RecordBatchTransitionInput{ExpectedConfigRevision: oldConfig.Revision,
		Items: []workitemdata.RecordBatchTransitionItem{item(old, target, privateOld)}}
	oldPreview, err := world.WorkItems.PreviewRecordBatchTransition(ctx, workItemActorForAPITest(t, editor), project.ID, oldIntent)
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
	node, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "流程节点负责状态", RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	}, "")
	must(t, err)
	if !node.HasNodeFlow {
		t.Fatalf("fixture failed to use distinct workflow pins and a node flow: old=%+v fresh=%+v node=%+v", old, fresh, node)
	}

	const headerKey = "Idempotency-Key"
	serverFor := func(actor testworld.Actor) http.Handler {
		t.Helper()
		server := memberTestHandler(t, world, actor, api.Config{})
		return server
	}
	editorServer, ownerServer, viewerServer := serverFor(editor), serverFor(owner), serverFor(viewer)
	send := func(server http.Handler, suffix string, input workitembiz.RecordBatchTransitionInput, key string, status int, output any) string {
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
	assertHTTPError := func(server http.Handler, action string, input workitembiz.RecordBatchTransitionInput, key string, status int, code string) {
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
	preview := func(input workitembiz.RecordBatchTransitionInput, allowed bool) workitembiz.RecordBatchUpdatePreview {
		t.Helper()
		before := counts()
		var result workitembiz.RecordBatchUpdatePreview
		send(editorServer, "preview", input, "", http.StatusOK, &result)
		if result.ConfigRevision != config.Revision || result.CanApply != allowed || len(result.Items) != len(input.Items) ||
			(allowed && len(result.PreviewHash) != 64) || (!allowed && result.PreviewHash != "") || before != counts() {
			t.Fatalf("preview returned unexpected data or modified history: %+v", result)
		}
		return result
	}
	badRows := workitembiz.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision, Items: []workitemdata.RecordBatchTransitionItem{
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

	targets := func(server http.Handler, status int, ids ...string) map[string]workitembiz.RecordTransitionTargetItem {
		t.Helper()
		body, err := json.Marshal(map[string][]string{"recordIds": ids})
		must(t, err)
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project.ID+"/records/batch-transition:targets", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		before := counts()
		server.ServeHTTP(response, request)
		if response.Code != status || before != counts() {
			t.Fatalf("transition targets returned %d, want %d without writes: %s", response.Code, status, response.Body)
		}
		var result workitembiz.RecordTransitionTargets
		must(t, json.Unmarshal(response.Body.Bytes(), &result))
		items := make(map[string]workitembiz.RecordTransitionTargetItem)
		for i, item := range result.Items {
			if item.ID != ids[i] || result.ConfigRevision != config.Revision {
				t.Fatalf("targets changed the request order or configuration: %+v", result)
			}
			items[item.ID] = item
		}
		return items
	}
	const unknown = "019232bc-0080-7000-8003-000000000001"
	sealed := workitembiz.RecordTransitionTarget{Status: "sealed", HasForm: true, RequiresForm: true, Code: "field_write_forbidden"}
	reachable := targets(editorServer, http.StatusOK, missingValue.ID, batchDenied.ID, transitionDenied.ID, roleDenied.ID, node.ID, old.ID, unknown)
	t.Run("board actions", func(t *testing.T) {
		for _, actor := range []testworld.Actor{editor, viewer} {
			before := counts()
			handler := memberTestHandler(t, world, actor, api.Config{WorkItemQuery: world.WorkItemQuery})
			request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project.ID+"/records:group",
				strings.NewReader(`{"groupBy":{"property":"status"},"windows":[{"statusId":"queued","limit":10},{"statusId":"open","limit":10}]}`))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || strings.Contains(response.Body.String(), privateOld) || strings.Contains(response.Body.String(), privateNew) {
				t.Fatalf("board returned %d or exposed a private form value", response.Code)
			}
			var board workitemquery.RecordGroupResult
			must(t, json.Unmarshal(response.Body.Bytes(), &board))
			ids := []string{missingValue.ID, batchDenied.ID, transitionDenied.ID, roleDenied.ID, node.ID, old.ID}
			capabilities, err := world.WorkItems.RecordCapabilities(ctx, workItemActorForAPITest(t, actor), project.ID, ids)
			must(t, err)
			if board.ConfigRevision != capabilities.ConfigRevision || len(board.Windows) != 2 || before != counts() {
				t.Fatal("board changed history or used a different configuration")
			}
			checked := 0
			for _, page := range board.Windows {
				for _, card := range page.Items {
					i := slices.Index(ids, card.Record.ID)
					if i < 0 {
						continue
					}
					checked++
					targets := card.TransitionTargets
					if card.Record.Values[privateField] != nil || !reflect.DeepEqual(card.Capabilities, capabilities.Items[i]) {
						t.Errorf("incorrect field projection or permissions for %s", card.Record.ID)
					}
					if actor.MemberID == editor.MemberID {
						if !reflect.DeepEqual(targets, reachable[card.Record.ID]) {
							t.Errorf("board actions disagree with transition targets for %s", card.Record.ID)
						}
					} else if targets.Code != "project_read_only" || targets.BatchAllowed || targets.Targets == nil ||
						len(targets.Targets)+len(targets.NodeTargets) != 0 || targets.Status != card.Record.Status {
						t.Errorf("viewer got unexpected transition targets for %s", card.Record.ID)
					}
				}
			}
			if checked != len(ids) {
				t.Fatalf("checked %d of %d cards for %s", checked, len(ids), actor.MemberID)
			}
		}
	})
	for id, want := range map[string]workitembiz.RecordTransitionTargetItem{
		missingValue.ID:     {Status: "open", BatchAllowed: true, Targets: []workitembiz.RecordTransitionTarget{{Status: target, Allowed: true, HasForm: true, RequiresForm: true}, sealed}},
		batchDenied.ID:      {Status: "open", Targets: []workitembiz.RecordTransitionTarget{{Status: target, Allowed: true, HasForm: true, RequiresForm: true}, sealed}},
		transitionDenied.ID: {Status: "open", Code: "record_action_forbidden"},
		roleDenied.ID:       {Status: "open", BatchAllowed: true, Targets: []workitembiz.RecordTransitionTarget{{Status: target, HasForm: true, Code: "transition_role_required"}, sealed}},
		node.ID:             {Status: "queued", BatchAllowed: true},
		unknown:             {Code: "record_not_found"},
	} {
		got := reachable[id]
		if got.Status != want.Status || got.Code != want.Code || got.BatchAllowed != want.BatchAllowed || len(got.Targets) != len(want.Targets) {
			t.Fatalf("targets of %s = %+v, want %+v", id, got, want)
		}
		for i := range want.Targets {
			got.Targets[i].Message = ""
			if got.Targets[i] != want.Targets[i] {
				t.Fatalf("target %d of %s = %+v, want %+v", i, id, got.Targets[i], want.Targets[i])
			}
		}
	}
	if check := reachable[node.ID].NodeTargets; len(check) != 1 || !check[0].Allowed || check[0].Node.ID != "check" || check[0].CompletionTips != "核对交付物" || check[0].Status != "done" {
		t.Fatalf("node targets = %+v", check)
	}
	capabilities := func(actor testworld.Actor, ids ...string) string {
		t.Helper()
		result, err := world.WorkItems.RecordCapabilities(ctx, workItemActorForAPITest(t, actor), project.ID, ids)
		must(t, err)
		var lines []string
		for i, item := range result.Items {
			if item.ID != ids[i] || result.ConfigRevision != config.Revision {
				t.Fatalf("capabilities changed the request order or configuration: %+v", result)
			}
			private := ""
			if slices.Contains(item.WritableFieldIDs, privateField) {
				private = "+private"
			}
			lines = append(lines, fmt.Sprintf("%s%s %d%s", item.Code, strings.Join(item.Actions, ","), min(len(item.WritableFieldIDs), 1), private))
		}
		return strings.Join(lines, "; ")
	}
	for _, trial := range []struct {
		actor testworld.Actor
		ids   []string
		want  string
	}{
		{editor, []string{old.ID, batchDenied.ID, transitionDenied.ID, unknown}, "freeze,update,batchUpdate,transition,export,changeType 1; freeze,update,transition,export,changeType 1; freeze,update,batchUpdate,export,changeType 1; record_not_found 0"},
		{owner, []string{old.ID}, "archive,terminate,freeze,delete,update,batchUpdate,transition,export,changeType 1+private"},
		{viewer, []string{old.ID}, "export 0"},
		{editor, []string{node.ID}, "freeze,update,batchUpdate,export,changeType 0"},
	} {
		if got := capabilities(trial.actor, trial.ids...); got != trial.want {
			t.Errorf("capabilities of %s = %q, want %q", trial.actor.MemberID, got, trial.want)
		}
	}
	unpublished, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: "未发布", SpaceID: project.SpaceID})
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE projects SET current_config_revision=NULL WHERE (tenant_id,id)=($1,$2)`, owner.TenantID, unpublished.ID)
	must(t, err)
	_, err = world.WorkItems.RecordCapabilities(ctx, workItemActorForAPITest(t, owner), unpublished.ID, []string{old.ID})
	requireDomainError(t, err, http.StatusConflict, "project_unpublished")
	targets(viewerServer, http.StatusForbidden, old.ID)
	targets(editorServer, http.StatusBadRequest, old.ID, old.ID)
	targets(editorServer, http.StatusBadRequest)

	input := workitembiz.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision,
		Items: []workitemdata.RecordBatchTransitionItem{item(fresh, target, privateNew), item(old, target, privateOld)}}
	input.Items[1].Values = map[string]json.RawMessage{"priority": json.RawMessage(`"normal"`)}
	input.Items[1].AssigneeIDs = []string{editor.MemberID, other.MemberID}
	const key = "finish-verified-batch"
	assertHTTPError(viewerServer, "preview", input, "", http.StatusForbidden, "project_read_only")
	hidden := input
	hidden.Items = slices.Clone(input.Items)
	hidden.Items[1].Values = map[string]json.RawMessage{privateField: json.RawMessage(`"not allowed"`)}
	for _, row := range preview(hidden, false).Items {
		if row.ID == old.ID && row.Code != "field_write_forbidden" || row.ID == fresh.ID && !row.Allowed {
			t.Fatalf("mixed transition lost the field policy for %s: %+v", row.ID, row)
		}
	}
	confirmation := preview(input, true)
	for _, row := range confirmation.Items {
		if !row.Allowed || row.Code != "" || row.WillArchive {
			t.Fatalf("ordinary transition preview unexpectedly reports archive: %+v", row)
		}
	}
	fresh, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, fresh.ID, workitemtx.UpdateRecordTxInput{
		Revision: fresh.Revision, Values: map[string]json.RawMessage{privateField: json.RawMessage(`"hidden after preview"`)},
	})
	must(t, err)
	visible, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, fresh.ID)
	must(t, err)
	if _, exposed := visible.Values[privateField]; exposed || !reflect.DeepEqual(confirmation, preview(input, true)) {
		t.Fatal("an unreadable field edit changed the editor's confirmed transition preview")
	}
	input.PreviewHash = confirmation.PreviewHash
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "viewer")
	must(t, err)
	assertHTTPError(editorServer, "apply", input, key, http.StatusForbidden, "project_read_only")
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	app := issueViewFixtureApp(t, world, installStatusAutomationApp(t, world, owner, project), nil)
	_, err = world.WorkItems.PreviewRecordBatchTransition(ctx, workItemActorForAPITest(t, app), project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = world.WorkItems.ApplyRecordBatchTransition(ctx, workItemActorForAPITest(t, app), project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	// A different actor cannot reuse the confirmation, even when the same rows are visible.
	assertHTTPError(ownerServer, "apply", input, key, http.StatusConflict, "invalid_record_batch_preview")
	for _, mutate := range []func(*workitemdata.RecordBatchTransitionItem){
		func(row *workitemdata.RecordBatchTransitionItem) { row.Values = nil },
		func(row *workitemdata.RecordBatchTransitionItem) { row.AssigneeIDs = nil },
		func(row *workitemdata.RecordBatchTransitionItem) { row.AssigneeIDs = []string{} },
	} {
		changed := input
		changed.Items = slices.Clone(input.Items)
		mutate(&changed.Items[1])
		assertHTTPError(editorServer, "apply", changed, key, http.StatusConflict, "invalid_record_batch_preview")
	}
	deniedEdit := input
	deniedEdit.PreviewHash = ""
	deniedEdit.Items = slices.Clone(input.Items[1:])
	deniedEdit.Items[0].Values = map[string]json.RawMessage{privateField: json.RawMessage("null")}
	if result := preview(deniedEdit, false); result.Items[0].Code != "field_write_forbidden" {
		t.Fatalf("hidden edit: %+v", result)
	}
	deniedEdit.Items[0].Values = map[string]json.RawMessage{"evidence": json.RawMessage("null")}
	assertHTTPError(editorServer, "preview", deniedEdit, "", http.StatusBadRequest, "duplicate_transition_field")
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
	fresh, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, fresh.ID, workitemtx.UpdateRecordTxInput{Revision: fresh.Revision, Title: &updatedTitle})
	must(t, err)
	fresh, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, fresh.ID, workitemtx.UpdateRecordTxInput{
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
	for _, original := range []workitemmodel.Record{old, fresh} {
		row, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, original.ID)
		must(t, err)
		if row.Revision != original.Revision || row.Status != original.Status || row.ArchivedAt != nil || row.Values["evidence"] != nil || string(row.Values["priority"]) != `"urgent"` || !slices.Equal(row.AssigneeIDs, original.AssigneeIDs) {
			t.Fatalf("batch left a partial transition after later write failed: %+v", row)
		}
	}

	var receipt workitembiz.WorkItemBatchResult
	send(editorServer, "apply", input, key, http.StatusOK, &receipt)
	if receipt.ConfigRevision != config.Revision || len(receipt.Items) != 2 || receipt.Items[0].ID != orderedIDs[0] || receipt.Items[1].ID != orderedIDs[1] {
		t.Fatalf("unexpected batch transition receipt: %+v", receipt)
	}
	oldCurrent, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, old.ID)
	must(t, err)
	current, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, fresh.ID)
	must(t, err)
	if string(oldCurrent.Values["priority"]) != `"normal"` || !slices.Equal(oldCurrent.AssigneeIDs, []string{editor.MemberID, other.MemberID}) {
		t.Fatalf("combined edit lost: %+v", oldCurrent)
	}
	if oldCurrent.ArchivedAt != nil || current.ArchivedAt != nil ||
		oldCurrent.Revision != old.Revision+1 || current.Revision != fresh.Revision+1 {
		t.Fatalf("ordinary batch transitions did not revise both active items: old=%+v current=%+v", oldCurrent, current)
	}
	for _, item := range receipt.Items {
		if !item.Revision.Valid() || (item.ID == fresh.ID && item.Revision != currentWorkItemRevision(t, world, editor, project.ID, fresh.ID)) {
			t.Fatalf("transition receipt did not return the caller's current revision: %+v", item)
		}
	}
	for _, result := range []struct {
		row      workitemmodel.Record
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
	var replay workitembiz.WorkItemBatchResult
	send(editorServer, "apply", input, key, http.StatusOK, &replay)
	if !reflect.DeepEqual(replay, receipt) || counts() != after || after[2] != beforeFailure[2]+1 {
		t.Fatalf("retry emitted extra events or did not return the original receipt: receipt=%+v replay=%+v", receipt, replay)
	}
	// The receipt is visible only while the submitted fields are still writable.
	for i, binding := range definition.Types[0].FieldBindings {
		if binding.FieldID == "priority" {
			definition.Types[0].FieldBindings[i].WriteGroupIDs = []string{privateReaders.ID}
		}
	}
	config = publish()
	assertHTTPError(editorServer, "apply", input, key, http.StatusForbidden, "field_write_forbidden")
	for i, binding := range definition.Types[0].FieldBindings {
		if binding.FieldID == "priority" {
			definition.Types[0].FieldBindings[i].WriteGroupIDs = nil
		}
	}
	definition.Types[0].ActionPolicy.Update = &configmodel.WorkItemActionRule{Creator: true}
	config = publish()
	assertHTTPError(editorServer, "apply", input, key, http.StatusForbidden, "record_action_forbidden")
	check := workitembiz.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision, Items: []workitemdata.RecordBatchTransitionItem{item(missingValue, target, "answer")}}
	preview(check, true)
	check.Items[0].AssigneeIDs = []string{}
	if got := preview(check, false); got.Items[0].Code != "record_action_forbidden" {
		t.Fatalf("transition without Update: %+v", got)
	}
}
