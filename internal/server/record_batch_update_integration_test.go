package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordBatchUpdateOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &pgfixture.QueryTrace{}
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	ordinary := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	group, err := world.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, owner), owner.RequestID, identitymodel.CreateTenantPermissionGroupInput{Name: "可批量编辑", MemberIDs: []string{editor.MemberID}})
	must(t, err)
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "批量修改验收")
	must(t, err)
	definition := configmodel.ProjectDefinition{Revision: 1,
		Fields: []configmodel.ProjectField{{ID: "notes", Key: "notes", Name: "备注", Kind: "text"},
			{ID: "guarded", Key: "guarded", Name: "依赖关联授权", Kind: "boolean"}},
		Types: []configmodel.ProjectWorkItemType{
			{ID: "story", Key: "story", Name: "需求", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "notes"}},
				ActionPolicy: &configmodel.WorkItemActionPolicy{BatchUpdate: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}},
			{ID: "private", Key: "private", Name: "私有任务", Visibility: "participants"},
			{ID: "sensitive", Key: "sensitive", Name: "敏感任务",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "notes", WriteGroupIDs: []string{group.ID}}}},
			{ID: "linked", Key: "linked", Name: "关联项", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "guarded"}},
				VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "peer-scope", Name: "关联参与人", Match: "all",
					Conditions:          []configmodel.WorkItemVisibilityCondition{{FieldID: "guarded", Operator: "equals", Value: json.RawMessage(`true`)}},
					RelatedParticipants: []configmodel.WorkItemRelatedParticipant{{RelationID: "anchor", Direction: "forward"}}}}},
		},
		Relations: []configmodel.Relation{{ID: "anchor", Name: "权限来源", ReverseName: "授权对象", SourceTypeID: "linked", TargetTypeID: "linked"}},
	}
	release := publishAPITestTemplate(t, world, owner, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "批量修改验收项目", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range []testworld.Actor{editor, ordinary} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(kind, title string, values map[string]json.RawMessage, assignees []string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: title, Values: values, AssigneeIDs: assignees, Schedule: &workitemmodel.Schedule{DueDate: "2030-01-02"},
		}, "")
		must(t, err)
		return item
	}
	notes := map[string]json.RawMessage{"notes": json.RawMessage(`"原值"`)}
	records := []workitemmodel.Record{create("story", "需求甲", notes, []string{ordinary.MemberID}), create("story", "需求乙", notes, []string{editor.MemberID})}
	slices.SortFunc(records, func(a, b workitemmodel.Record) int { return strings.Compare(a.ID, b.ID) })
	private := create("private", "仅对参与人可见", nil, []string{editor.MemberID})
	sensitive := create("sensitive", "字段权限", notes, nil)
	rows := func(records ...workitemmodel.Record) []workitemdata.WorkItemBatchItem {
		result := make([]workitemdata.WorkItemBatchItem, 0, len(records))
		for _, item := range records {
			result = append(result, workitemdata.WorkItemBatchItem{ID: item.ID, Revision: currentWorkItemRevision(t, world, editor, project.ID, item.ID)})
		}
		return result
	}
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	expectBlocked := func(actor testworld.Actor, input workitemfixture.RecordBatchUpdateInput, code string) {
		t.Helper()
		preview, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActorForAPITest(t, actor), project.ID, input)
		must(t, err)
		if preview.CanApply || preview.PreviewHash != "" || len(preview.Items) != 1 || preview.Items[0].Allowed || preview.Items[0].Code != code {
			t.Fatalf("expected %s, got %+v", code, preview)
		}
	}
	clear := workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision,
		Items: rows(records...), Values: map[string]json.RawMessage{"notes": json.RawMessage(`null`)},
		AssigneeIDs: []string{}, Schedule: &workitemfixture.Schedule{}}
	restricted := clear
	restricted.Items = rows(records[0])
	expectBlocked(ordinary, restricted, "record_action_forbidden")
	_, err = world.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActorForAPITest(t, viewer), project.ID, restricted)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, ordinary, project.ID, records[0].ID, workitemtx.UpdateRecordTxInput{
		Revision: records[0].Revision, Values: notes,
	})
	must(t, err)
	restricted.Items = rows(sensitive)
	expectBlocked(ordinary, restricted, "field_write_forbidden")
	privatePatch := workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision, Items: rows(private), AssigneeIDs: []string{}}
	expectBlocked(ordinary, privatePatch, "record_not_found")
	expectBlocked(editor, privatePatch, "record_visibility_rule_forbidden")
	getAudit := func() (result [2]int) {
		t.Helper()
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2)`, owner.TenantID, project.ID).Scan(&result[0], &result[1]))
		return
	}
	beforePreview := getAudit()
	var preview workitembiz.RecordBatchUpdatePreview
	checkDefinitionReads := func(operation string, run func() error) {
		t.Helper()
		statements, err := trace.Capture(run)
		must(t, err)
		loads := 0
		for _, statement := range statements {
			if strings.HasPrefix(statement.SQL, "SELECT definition FROM project_config_revisions") {
				loads++
			}
		}
		if loads != 1 {
			t.Fatalf("%s loaded the published definition %d times, want 1", operation, loads)
		}
	}
	checkDefinitionReads("preview", func() error {
		var err error
		preview, err = world.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, clear)
		return err
	})
	if !preview.CanApply || len(preview.PreviewHash) != 64 || len(preview.Items) != 2 || getAudit() != beforePreview {
		t.Fatalf("expected an authorized and read-only preview, got %+v", preview)
	}
	clear.PreviewHash, clear.IdempotencyKey = preview.PreviewHash, "confirmed-batch"
	changed := "预检后发生编辑"
	updated, err := updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, records[1].ID, workitemtx.UpdateRecordTxInput{Revision: records[1].Revision, Title: &changed})
	must(t, err)
	beforeFailedWrite := getAudit()
	_, err = world.WorkItems.ApplyRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, clear)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	first, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, records[0].ID)
	must(t, err)
	if first.Revision != records[0].Revision || string(first.Values["notes"]) != `"原值"` || getAudit() != beforeFailedWrite {
		t.Fatal("a stale later row left partial writes or events")
	}
	clear.Items = rows(first, updated)
	preview, err = world.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, clear)
	must(t, err)
	clear.PreviewHash = preview.PreviewHash
	var result workitemmodel.WorkItemBatchResult
	checkDefinitionReads("apply", func() error {
		var err error
		result, err = world.WorkItems.ApplyRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, clear)
		return err
	})
	if len(result.Items) != 2 || result.ConfigRevision != config.Revision {
		t.Fatalf("unexpected receipt: %+v", result)
	}
	for i, item := range result.Items {
		record, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID)
		must(t, err)
		if item.Revision == clear.Items[i].Revision || record.WorkItemRevision != item.Revision || record.Values["notes"] != nil ||
			len(record.AssigneeIDs) != 0 || record.Schedule != nil {
			t.Fatalf("batch did not clear each selected value: %+v", record)
		}
	}
	afterWrite := getAudit()
	if afterWrite[0]-beforeFailedWrite[0] != 6 || afterWrite[1]-beforeFailedWrite[1] != 6 {
		t.Fatalf("expected ordinary field, assignment, and schedule events for both rows: %v -> %v", beforeFailedWrite, afterWrite)
	}
	replayed, err := world.WorkItems.ApplyRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, clear)
	must(t, err)
	if !reflect.DeepEqual(replayed, result) || getAudit() != afterWrite {
		t.Fatalf("idempotent retry changed the receipt or events: %+v", replayed)
	}

	linked := []workitemmodel.Record{create("linked", "关联项一", nil, []string{editor.MemberID}), create("linked", "关联项二", nil, []string{editor.MemberID})}
	slices.SortFunc(linked, func(a, b workitemmodel.Record) int { return strings.Compare(a.ID, b.ID) })
	dependent, err := updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, linked[0].ID, workitemtx.UpdateRecordTxInput{
		Revision: linked[0].Revision, Values: map[string]json.RawMessage{"guarded": json.RawMessage(`true`)},
	})
	must(t, err)
	anchor := linked[1]
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateLinkInput{RelationID: "anchor", SourceID: dependent.ID, TargetID: anchor.ID})
	must(t, err)
	linkedPatch := workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision, Items: rows(dependent, anchor),
		AssigneeIDs: []string{}, Schedule: &workitemfixture.Schedule{}}
	linkedPreview, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, linkedPatch)
	must(t, err)
	if !linkedPreview.CanApply {
		t.Fatalf("each item is writable under the original relationship graph: %+v", linkedPreview)
	}
	linkedPatch.PreviewHash = linkedPreview.PreviewHash
	beforeLinked := getAudit()
	_, err = world.WorkItems.ApplyRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, linkedPatch)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	for _, item := range []workitemmodel.Record{dependent, anchor} {
		record, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID)
		must(t, err)
		if record.Revision != item.Revision || len(record.AssigneeIDs) != 1 || record.Schedule == nil || getAudit() != beforeLinked {
			t.Fatal("a later row revoked an earlier row's access without rolling back the batch")
		}
	}

	locked := []workitemmodel.Record{create("linked", "待重新指派一", nil, []string{ordinary.MemberID}), create("linked", "待重新指派二", nil, []string{ordinary.MemberID})}
	slices.SortFunc(locked, func(a, b workitemmodel.Record) int { return strings.Compare(a.ID, b.ID) })
	anchor, bridge := locked[0], create("linked", "替代权限来源", nil, []string{editor.MemberID})
	dependent, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, locked[1].ID, workitemtx.UpdateRecordTxInput{
		Revision: locked[1].Revision, Values: map[string]json.RawMessage{"guarded": json.RawMessage(`true`)},
	})
	must(t, err)
	for _, target := range []workitemmodel.Record{anchor, bridge} {
		_, err := world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateLinkInput{RelationID: "anchor", SourceID: dependent.ID, TargetID: target.ID})
		must(t, err)
	}
	grantingPatch := workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision, Items: rows(anchor, dependent), AssigneeIDs: []string{editor.MemberID}}
	grantingPreview, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, grantingPatch)
	must(t, err)
	if !grantingPreview.CanApply {
		t.Fatalf("the alternate anchor should make both rows visible during preview: %+v", grantingPreview)
	}
	grantingPatch.PreviewHash = grantingPreview.PreviewHash
	must(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.Link{RelationID: "anchor", SourceID: dependent.ID, TargetID: bridge.ID}))
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, dependent.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	beforeGrant := getAudit()
	_, err = world.WorkItems.ApplyRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, grantingPatch)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	untouched, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID)
	must(t, err)
	if untouched.Revision != anchor.Revision || !slices.Equal(untouched.AssigneeIDs, anchor.AssigneeIDs) || getAudit() != beforeGrant {
		t.Fatal("batch wrote a row that could grant access to another initially inaccessible row")
	}
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, anchor.ID, workitemtx.UpdateRecordTxInput{Revision: anchor.Revision, AssigneeIDs: grantingPatch.AssigneeIDs})
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, dependent.ID)
	must(t, err)
}
