package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPermissionGroupHistoricalAuditOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.OpenWithTracer(t, ctx, permissionGroupHistoricalPageTracer{}))
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reviewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "审计历史权限核查")
	must(t, err)
	for _, member := range []testworld.Actor{reviewer, editor} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), space.ID, member.MemberID, "member")
		must(t, err)
	}
	group, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), space.ID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "审核权限", MemberIDs: []string{reviewer.MemberID},
	})
	must(t, err)

	definition := projectfixture.RecordFlowDefinition()
	definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: "phase_two", Key: "phase_two", Name: "第二阶段", Kind: "text"})
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "phase_two"})
	for i := range definition.Types[0].FieldBindings {
		binding := &definition.Types[0].FieldBindings[i]
		switch binding.FieldID {
		case "proof", "handoff", "phase", "phase_two":
			binding.ReadGroupIDs = []string{group.ID}
		case "memo":
			binding.WriteGroupIDs = []string{group.ID}
		}
	}
	definition.Forms[0].Fields = append(definition.Forms[0].Fields, configmodel.ProjectFormField{FieldID: "memo"})
	first := publishAPITestTemplate(t, repo, owner, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, owner, configmodel.CreateProjectInput{Name: "可迁移审计项目", SpaceID: space.ID}, first)
	must(t, err)
	for _, member := range []testworld.Actor{reviewer, editor} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	start, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	const privateValue = "historical-audit-answer-marker"
	const privateTitle = "historical-audit-title-marker"
	value := json.RawMessage(`"` + privateValue + `"`)
	create := func(values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "issue", Title: privateTitle, WorkflowID: "hotfix", Values: values,
			RoleAssignments: map[string][]string{"qa": {reviewer.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	active := create(map[string]json.RawMessage{"phase": value, "phase_two": value})
	archived := create(map[string]json.RawMessage{"phase": value, "phase_two": value})
	adopt := func(previous int64, update func(*configmodel.ProjectDefinition)) configmodel.ProjectConfig {
		t.Helper()
		return reviseHistoricalPermissionProject(t, repo, owner, project.ID, previous, update)
	}
	second := adopt(start.Revision, func(draft *configmodel.ProjectDefinition) {
		for i := range draft.Fields {
			if draft.Fields[i].ID == "handoff" || draft.Fields[i].ID == "proof" {
				draft.Fields[i].Kind = "number"
			}
		}
		for i := range draft.Types[0].FieldBindings {
			binding := &draft.Types[0].FieldBindings[i]
			if binding.FieldID == "proof" || binding.FieldID == "handoff" {
				binding.ReadGroupIDs = nil
			}
		}
		draft.Forms[0].Fields = []configmodel.ProjectFormField{{FieldID: "proof", Required: true}, {FieldID: "handoff", Required: true}}
	})
	approved := "approved"
	finish := func(record workitemmodel.Record, answers map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		result, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, reviewer), project.ID, record.ID, workitemtx.UpdateRecordTxInput{
			Revision: record.Revision, Status: &approved, TransitionValues: answers,
		})
		must(t, err)
		return result
	}
	finishOld := func(record workitemmodel.Record) workitemmodel.Record {
		t.Helper()
		cleared, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, reviewer), project.ID, record.ID, workitemtx.UpdateRecordTxInput{
			Revision: record.Revision, Values: map[string]json.RawMessage{
				"phase": json.RawMessage("null"), "phase_two": json.RawMessage("null"), "handoff": json.RawMessage("12"),
			},
		})
		must(t, err)
		result := finish(cleared, map[string]json.RawMessage{"proof": value, "handoff": value, "memo": value})
		if result.Values["phase"] != nil || result.Values["phase_two"] != nil || string(result.Values["handoff"]) != "12" {
			t.Fatalf("fixture must retain old phases and incompatible answer only in history: %+v", result)
		}
		return result
	}
	active, archived = finishOld(active), finishOld(archived)
	newer := create(nil)
	migrate := func(record workitemmodel.Record, configRevision int64) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: configRevision, Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{
			RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, record.ID), TargetWorkflowID: "hotfix",
		}}}
		preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input)
		must(t, err)
		_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input, preview.PreviewHash)
		must(t, err)
		result, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, record.ID)
		must(t, err)
		return result
	}
	active, archived = migrate(active, second.Revision), migrate(archived, second.Revision)
	current := adopt(second.Revision, func(draft *configmodel.ProjectDefinition) {
		draft.Types[0].FieldBindings = slices.DeleteFunc(draft.Types[0].FieldBindings, func(binding configmodel.ProjectFieldBinding) bool {
			return binding.FieldID == "phase" || binding.FieldID == "phase_two"
		})
		for i := range draft.Types[0].FieldBindings {
			if draft.Types[0].FieldBindings[i].FieldID == "proof" {
				draft.Types[0].FieldBindings[i].ReadGroupIDs = []string{group.ID}
			}
		}
		for i := range draft.Fields {
			if draft.Fields[i].ID == "proof" {
				draft.Fields[i].Kind = "boolean"
			}
		}
		draft.Forms[0].ID, draft.Forms[0].Key, draft.Forms[0].Name = "latest-review", "latest-review", "当前审批表单"
		draft.Forms[0].Fields = append(draft.Forms[0].Fields, configmodel.ProjectFormField{FieldID: "memo"})
		draft.Workflows[1].Transitions[0].FormID = "latest-review"
	})
	newer = finish(newer, map[string]json.RawMessage{"proof": json.RawMessage("18"), "handoff": json.RawMessage("22")})
	active, archived, newer = migrate(active, current.Revision), migrate(archived, current.Revision), migrate(newer, current.Revision)
	untouched := create(nil)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, archived.ID), true)
	must(t, err)
	for _, member := range []testworld.Actor{reviewer, editor} {
		history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, member), project.ID, active.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		var seesAnswer bool
		for _, entry := range history.Items {
			if entry.Type == "work_item.status_changed" {
				seesAnswer = seesAnswer || slices.ContainsFunc(entry.Changes, func(change workitemmodel.RecordHistoryChange) bool {
					return change.FieldID == "handoff" && string(change.After) == string(value)
				})
			}
		}
		if seesAnswer != (member == reviewer) {
			t.Fatalf("runtime history did not enforce permissions on the original pinned answer for %s", member.MemberID)
		}
	}

	list := func(ctx context.Context, includeAudit bool, limit int, cursor string) definitionfixture.PermissionGroupHistoricalUsagePage {
		t.Helper()
		page, err := repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, owner), space.ID, group.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{
			ProjectID: project.ID, IncludeAudit: includeAudit, Limit: limit, Cursor: cursor,
		})
		must(t, err)
		return page
	}
	defaultPage := list(ctx, false, 0, "")
	if len(defaultPage.Items) != 2 || slices.ContainsFunc(defaultPage.Items, func(ref definitionfixture.PermissionGroupHistoricalReference) bool {
		return ref.Kind != "pinned_form" || ref.ActiveRecordCount != 3 || ref.ArchivedRecordCount != 1
	}) {
		t.Fatalf("default mode included audit rows or lost current pins: %+v", defaultPage.Items)
	}
	withAudit := list(ctx, true, 0, "")
	type referenceKey struct {
		kind, field, form string
		revision          int64
	}
	type expectedReference struct {
		permission       string
		active, archived int64
	}
	expected := map[referenceKey]expectedReference{
		{"audit_pinned_form", "proof", "qa-form", start.Revision}:         {"field_read", 1, 1},
		{"audit_pinned_form", "handoff", "qa-form", start.Revision}:       {"field_read", 1, 1},
		{"audit_pinned_form", "proof", "latest-review", current.Revision}: {"field_read", 2, 1},
		{"audit_retired_field", "phase", "", second.Revision}:             {"field_read", 1, 1},
		{"audit_retired_field", "phase_two", "", second.Revision}:         {"field_read", 1, 1},
		{"pinned_form", "proof", "latest-review", current.Revision}:       {"field_read", 3, 1},
		{"pinned_form", "memo", "latest-review", current.Revision}:        {"field_write", 3, 1},
	}
	if len(withAudit.Items) != len(expected) {
		t.Fatalf("unexpected audit reference set: %+v", withAudit.Items)
	}
	for _, ref := range withAudit.Items {
		key := referenceKey{ref.Kind, ref.FieldID, ref.FormID, ref.ConfigRevision}
		want, exists := expected[key]
		if !exists || ref.TypeID != "issue" || ref.Permission != want.permission || ref.ActiveRecordCount != want.active ||
			ref.ArchivedRecordCount != want.archived || ref.ActivePinnedFormRecordCount != 0 || ref.ArchivedPinnedFormRecordCount != 0 {
			t.Fatalf("wrong historical guard or count: %+v", ref)
		}
		delete(expected, key)
	}
	if !reflect.DeepEqual(defaultPage.Items, withAudit.Items[len(withAudit.Items)-len(defaultPage.Items):]) {
		t.Fatalf("including audit changed the ordinary reference rows: default=%+v audit=%+v", defaultPage.Items, withAudit.Items)
	}
	var accumulated []definitionfixture.PermissionGroupHistoricalReference
	var cursor, previousKind string
	continuedKinds := map[string]bool{}
	for i := 0; i < len(withAudit.Items); i++ {
		var statements []string
		traceCtx := context.WithValue(ctx, permissionGroupHistoricalPageTraceKey{}, &statements)
		page := list(traceCtx, true, 1, cursor)
		if len(page.Items) != 1 {
			t.Fatalf("one-reference page after %q returned %+v", previousKind, page.Items)
		}
		sql := strings.Join(statements, "\n")
		wantAuditForms := previousKind == "" || previousKind == "audit_pinned_form"
		wantAuditHistory := wantAuditForms || previousKind == "audit_retired_field"
		if !strings.Contains(sql, "current_form_pins") || strings.Contains(sql, "audit_form_events") != wantAuditForms ||
			strings.Contains(sql, "audit_work_item_events") != wantAuditHistory {
			t.Fatalf("history page after %q used the wrong SQL branches (want form=%t history=%t)", previousKind, wantAuditForms, wantAuditHistory)
		}
		continuedKinds[previousKind] = true
		accumulated = append(accumulated, page.Items...)
		cursor = page.NextCursor
		previousKind = page.Items[0].Kind
		if cursor == "" {
			break
		}
	}
	if cursor != "" || !reflect.DeepEqual(accumulated, withAudit.Items) || !continuedKinds["audit_retired_field"] || !continuedKinds["pinned_form"] {
		t.Fatalf("audit cursor lost or duplicated references: %+v", accumulated)
	}
	for _, includeAudit := range []bool{true, false} {
		cursorFromOtherMode := list(ctx, !includeAudit, 1, "").NextCursor
		if cursorFromOtherMode == "" {
			t.Fatal("expected a continuation from the other audit mode")
		}
		_, err = repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, owner), space.ID, group.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{
			ProjectID: project.ID, IncludeAudit: includeAudit, Cursor: cursorFromOtherMode,
		})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	}

	server := memberTestHandler(t, repo, owner, api.Config{})
	path := "/open/v1/spaces/" + space.ID + "/permission-groups/" + group.ID + "/historical-usage?includeAudit=true&projectId=" + project.ID
	request := httptest.NewRequest(http.MethodGet, path, nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("audit report failed over private HTTP: %d %s", response.Code, response.Body)
	}
	var result definitionfixture.PermissionGroupHistoricalUsagePage
	must(t, json.Unmarshal(response.Body.Bytes(), &result))
	if !reflect.DeepEqual(result, withAudit) || slices.ContainsFunc([]string{privateValue, privateTitle, active.ID, archived.ID, newer.ID, untouched.ID}, func(secret string) bool {
		return strings.Contains(response.Body.String(), secret)
	}) {
		t.Fatal("audit report lost aggregate rows or exposed work item data")
	}
}

type permissionGroupHistoricalPageTraceKey struct{}

type permissionGroupHistoricalPageTracer struct{}

func (permissionGroupHistoricalPageTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if statements, ok := ctx.Value(permissionGroupHistoricalPageTraceKey{}).(*[]string); ok {
		*statements = append(*statements, query.SQL)
	}
	return ctx
}

func (permissionGroupHistoricalPageTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestPermissionGroupHistoricalNodeAuditOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "节点审计历史权限核查")
	must(t, err)
	group, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), space.ID, identityfixture.CreateTenantPermissionGroupInput{Name: "节点审核组"})
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types[0].FieldBindings[1].ReadGroupIDs = []string{group.ID}
	nodeFlow := definition.Workflows[0].NodeFlow
	nodeFlow.Nodes, nodeFlow.Edges = nodeFlow.Nodes[:1], nil
	definition.Forms = definition.Forms[:1]
	definition.Forms[0].Fields = []configmodel.ProjectFormField{{FieldID: "evidence", Required: true}}
	first := publishAPITestTemplate(t, repo, owner, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, owner, configmodel.CreateProjectInput{Name: "节点表单历史项目", SpaceID: space.ID}, first)
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "旧验证节点", RoleAssignments: map[string][]string{"lead": {owner.MemberID}},
	}, "")
	must(t, err)

	reviseHistoricalPermissionProject(t, repo, owner, project.ID, config.Revision, func(draft *configmodel.ProjectDefinition) {
		draft.Types[0].FieldBindings[1].ReadGroupIDs = nil
		for i := range draft.Fields {
			if draft.Fields[i].ID == "evidence" {
				draft.Fields[i].Kind = "number"
			}
		}
	})
	const answer = `"node-only audit evidence"`
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, record.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: reviewNodeFixture(t, repo, owner, project.ID, record.ID, "intake").ActionRevision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"evidence": json.RawMessage(answer)},
	})
	must(t, err)
	history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, owner), project.ID, record.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(history.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
		return entry.Type == "work_item.node_completed" && slices.ContainsFunc(entry.Changes, func(change workitemmodel.RecordHistoryChange) bool {
			return change.FieldID == "evidence" && string(change.After) == answer
		})
	}) {
		t.Fatal("node fixture did not record a private node form answer")
	}
	page, err := repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, owner), space.ID, group.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{
		ProjectID: project.ID, IncludeAudit: true,
	})
	must(t, err)
	if len(page.Items) != 2 || page.Items[0].Kind != "audit_pinned_form" || page.Items[1].Kind != "pinned_form" ||
		!slices.ContainsFunc(page.Items, func(ref definitionfixture.PermissionGroupHistoricalReference) bool {
			return ref.Kind == "audit_pinned_form" && ref.ConfigRevision == config.Revision && ref.TypeID == "delivery" &&
				ref.WorkflowID == "delivery-flow" && ref.FormID == "routing-form" && ref.FieldID == "evidence" &&
				ref.Permission == "field_read" && ref.ActiveRecordCount == 1 && ref.ArchivedRecordCount == 0
		}) {
		t.Fatalf("node-only audit reference did not use its current pin: %+v", page.Items)
	}
}

func reviseHistoricalPermissionProject(t *testing.T, world *projectfixture.World, owner testworld.Actor, projectID string, previous int64, edit func(*configmodel.ProjectDefinition)) configmodel.ProjectConfig {
	t.Helper()
	ctx := t.Context()
	actor := definitionActorForAPITest(t, owner)
	current, err := world.Definition.ProjectDefinitionDraft(ctx, actor, projectID)
	must(t, err)
	edit(&current.Configuration)
	current.Configuration.Revision = 0
	draft, err := world.Definition.SaveProjectDefinitionDraft(ctx, actor, projectID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: previous, Configuration: current.Configuration,
	})
	must(t, err)
	config, err := world.Definition.PublishProjectDefinitionDraft(ctx, actor, projectID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	return config
}
