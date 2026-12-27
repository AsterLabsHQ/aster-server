package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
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
	rows := func(records ...workitemmodel.Record) []workitemmodel.RecordBatchUpdateItem {
		result := make([]workitemmodel.RecordBatchUpdateItem, 0, len(records))
		for _, item := range records {
			result = append(result, workitemmodel.RecordBatchUpdateItem{ID: item.ID, Revision: currentWorkItemRevision(t, world, editor, project.ID, item.ID)})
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
		Items: rows(records...), Values: map[string]workitemmodel.RecordBatchFieldChange{"notes": {Set: json.RawMessage(`null`)}},
		AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Set: []string{}}, Schedule: &workitemfixture.Schedule{}}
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
	privatePatch := workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision, Items: rows(private), AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Set: []string{}}}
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
		AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Set: []string{}}, Schedule: &workitemfixture.Schedule{}}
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
	grantingPatch := workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision, Items: rows(anchor, dependent), AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Set: []string{editor.MemberID}}}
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
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, anchor.ID, workitemtx.UpdateRecordTxInput{Revision: anchor.Revision, AssigneeIDs: grantingPatch.AssigneeIDs.Set})
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, dependent.ID)
	must(t, err)
}

// Rows of one batch take different values, as in a paste from a spreadsheet.
func TestRecordBatchRowUpdatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &pgfixture.QueryTrace{}
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	group, err := world.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, owner), owner.RequestID, identitymodel.CreateTenantPermissionGroupInput{Name: "可修改受控字段", MemberIDs: []string{owner.MemberID}})
	must(t, err)
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "表格粘贴验收")
	must(t, err)
	release := publishAPITestTemplate(t, world, owner, space.ID, configmodel.ProjectDefinition{Revision: 1,
		Fields: []configmodel.ProjectField{{ID: "notes", Key: "notes", Name: "备注", Kind: "text"}, {ID: "points", Key: "points", Name: "点数", Kind: "number"},
			{ID: "level", Key: "level", Name: "级别", Kind: "select", Options: []configmodel.Option{{ID: "high", Label: "高"}, {ID: "low", Label: "低"}}},
			{ID: "reviewer", Key: "reviewer", Name: "评审人", Kind: "member"}, {ID: "guarded", Key: "guarded", Name: "受控", Kind: "text"}},
		Types: []configmodel.ProjectWorkItemType{{ID: "story", Key: "story", Name: "需求", FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "notes"}, {FieldID: "points"}, {FieldID: "level"}, {FieldID: "reviewer"}, {FieldID: "guarded", WriteGroupIDs: []string{group.ID}}}},
			{ID: "sealed", Key: "sealed", Name: "已封存", ActionPolicy: &configmodel.WorkItemActionPolicy{BatchUpdate: &configmodel.WorkItemActionRule{Creator: true}}}},
	})
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "表格粘贴验收项目", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	first, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "story", Title: "原标题",
		Values: map[string]json.RawMessage{"notes": json.RawMessage(`"原值"`)}, AssigneeIDs: []string{editor.MemberID}}, "")
	must(t, err)
	const rowCount = 500
	_, err = db.ExecContext(ctx, `INSERT INTO records
		(tenant_id,project_id,id,type_id,title,status,attributes,config_revision,flow_key,created_by_member_id)
		SELECT r.tenant_id,r.project_id,('019232bc-0080-7000-8002-' || lpad(to_hex(ordinal),12,'0'))::uuid,
			r.type_id,r.title,r.status,r.attributes,r.config_revision,r.flow_key,r.created_by_member_id
		FROM records r CROSS JOIN generate_series(1,$4::int) AS fixture(ordinal)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, owner.TenantID, project.ID, first.ID, rowCount-1)
	must(t, err)
	// The bulk fixture changes cardinalities before autovacuum can see them.
	_, err = db.ExecContext(ctx, `ANALYZE records, record_field_clocks, field_defs, entity_types, project_record_flows, record_assignees`)
	must(t, err)
	ids := []string{first.ID}
	for i := 1; i < rowCount; i++ {
		ids = append(ids, fmt.Sprintf("019232bc-0080-7000-8002-%012x", i))
	}
	row := func(index int) workitemmodel.RecordBatchUpdateItem {
		return workitemmodel.RecordBatchUpdateItem{ID: ids[index], Revision: currentWorkItemRevision(t, world, editor, project.ID, ids[index])}
	}
	preview := func(items ...workitemmodel.RecordBatchUpdateItem) workitembiz.RecordBatchUpdatePreview {
		t.Helper()
		result, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID,
			workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision, Items: items})
		must(t, err)
		return result
	}

	kept, emptied := row(0), row(0)
	kept.Values = map[string]workitemmodel.RecordBatchFieldChange{"points": {Set: json.RawMessage(`1`)}}
	emptied.Values, emptied.AssigneeIDs = kept.Values, &workitemmodel.RecordBatchAssigneeChange{Set: []string{}}
	if a, b := preview(kept), preview(emptied); !a.CanApply || !b.CanApply || a.PreviewHash == b.PreviewHash {
		t.Fatalf("clearing the assignees hashed like keeping them: %+v %+v", a, b)
	}
	crowded := row(1)
	crowded.Values = make(map[string]workitemmodel.RecordBatchFieldChange)
	for i := range 81 {
		crowded.Values[fmt.Sprintf("unknown-%d", i)] = workitemmodel.RecordBatchFieldChange{Set: json.RawMessage(`1`)}
	}
	for name, input := range map[string]workitemfixture.RecordBatchUpdateInput{
		"a row without changes":  {Items: []workitemmodel.RecordBatchUpdateItem{kept, row(1)}},
		"shared and row changes": {Items: []workitemmodel.RecordBatchUpdateItem{kept}, Schedule: &workitemfixture.Schedule{}},
		"too many rows":          {Items: make([]workitemmodel.RecordBatchUpdateItem, rowCount+1)},
		"too many cells":         {Items: []workitemmodel.RecordBatchUpdateItem{crowded}},
	} {
		input.ExpectedConfigRevision = config.Revision
		if _, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, input); err == nil {
			t.Fatalf("the batch accepted %s", name)
		}
	}

	blank, tooEarly := " ", row(2)
	cells, valid := row(1), row(3)
	cells.Title, cells.AssigneeIDs = &blank, &workitemmodel.RecordBatchAssigneeChange{Set: []string{"not-a-member"}}
	cells.Values = map[string]workitemmodel.RecordBatchFieldChange{"notes": {Set: json.RawMessage(`"可写"`)}, "level": {Set: json.RawMessage(`"unknown"`)}, "points": {Set: json.RawMessage(`"3"`)},
		"reviewer": {Set: json.RawMessage(`"not-a-member"`)}, "guarded": {Set: json.RawMessage(`"越权"`)}, "missing": {Set: json.RawMessage(`1`)}}
	tooEarly.Values, tooEarly.Schedule = kept.Values, &workitemfixture.Schedule{StartDate: "2030-02-01", DueDate: "2030-01-01"}
	valid.Values = kept.Values
	rejected := preview(cells, tooEarly, valid)
	if rejected.CanApply || rejected.PreviewHash != "" || len(rejected.Items) != 3 || !rejected.Items[2].Allowed || rejected.Items[2].FieldErrors != nil {
		t.Fatalf("expected two rejected rows: %+v", rejected)
	}
	codes := make(map[string]string)
	for _, item := range rejected.Items[:2] {
		for _, cell := range item.FieldErrors {
			codes[cell.FieldID+cell.Property] = cell.Code
		}
	}
	if want := map[string]string{"title": "invalid_title", "assignees": "invalid_assignee", "schedule": "invalid_schedule_range", "level": "invalid_field_option",
		"points": "invalid_field_value", "reviewer": "invalid_member_reference", "guarded": "field_write_forbidden", "missing": "unknown_field"}; !reflect.DeepEqual(codes, want) {
		t.Fatalf("cell errors = %v, want %v", codes, want)
	}
	stale := kept
	stale.Revision = workitemmodel.WorkItemRevision(strings.Repeat("0", 64))
	staleCell, staleSchedule := stale, stale
	staleCell.Values, staleSchedule.Schedule = map[string]workitemmodel.RecordBatchFieldChange{"points": {Set: json.RawMessage(`"3"`)}}, tooEarly.Schedule
	for _, item := range []workitemmodel.RecordBatchUpdateItem{stale, staleCell, staleSchedule} {
		if result := preview(item); result.CanApply || result.Items[0].Code != "stale_revision" || result.Items[0].FieldErrors != nil {
			t.Fatalf("a stale row must be rejected as a whole: %+v", result)
		}
	}
	sealed, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "sealed", Title: "不可批量修改"}, "")
	must(t, err)
	if result := preview(workitemmodel.RecordBatchUpdateItem{ID: sealed.ID, Revision: currentWorkItemRevision(t, world, editor, project.ID, sealed.ID),
		Values: map[string]workitemmodel.RecordBatchFieldChange{"missing": {Set: json.RawMessage(`1`)}}, Schedule: tooEarly.Schedule}); result.Items[0].Code != "record_action_forbidden" || result.Items[0].FieldErrors != nil {
		t.Fatalf("invalid input explained the cells of a row that the caller may not change: %+v", result)
	}

	input := workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision, IdempotencyKey: "paste"}
	for i := range ids {
		item, title := row(i), fmt.Sprintf("粘贴行 %d", i)
		item.Title = &title
		item.Values = map[string]workitemmodel.RecordBatchFieldChange{"notes": {Set: json.RawMessage(fmt.Sprintf(`"备注 %d"`, i))}, "points": {Set: json.RawMessage(fmt.Sprint(i))},
			"level": {Set: json.RawMessage(`"high"`)}, "reviewer": {Set: json.RawMessage(`"` + editor.MemberID + `"`)}}
		item.Schedule = &workitemfixture.Schedule{DueDate: "2030-01-02"}
		input.Items = append(input.Items, item)
	}
	measure := func(operation string, limit int, run func() error) {
		t.Helper()
		started := time.Now()
		statements, err := trace.Capture(run)
		elapsed := time.Since(started)
		must(t, err)
		perRow := make(map[string]int)
		for _, statement := range statements {
			perRow[strings.Join(strings.Fields(statement.SQL), " ")]++
		}
		t.Logf("%s: %d statements for %d rows in %s", operation, len(statements), rowCount, elapsed.Round(time.Millisecond))
		for text, count := range perRow {
			if count >= rowCount/2 {
				t.Logf("%s: %.1f per row: %.150s", operation, float64(count)/rowCount, text)
			}
		}
		if operation == "preview" && len(statements) > 20 {
			t.Errorf("expected set-based preview of 500 rows, got %d statements", len(statements))
		}
		if len(statements) > limit*rowCount {
			t.Errorf("%s ran %d statements, want at most %d per row", operation, len(statements), limit)
		}
		if operation == "apply" {
			// Each row changes its title and one indexed field.
			for fragment, want := range map[string]int{
				"DELETE FROM automation_record_date_values":                                 1,
				"INSERT INTO automation_record_date_values":                                 1,
				"SELECT type_id,id,kind FROM field_defs":                                    1,
				"SELECT wanted.ord,p.space_id,k.id":                                         1,
				"SELECT project_id,id::text,type_id,revision,deleted_at,recovered_revision": 0,
				"INSERT INTO search_documents":                                              (2*rowCount + 255) / 256,
			} {
				got := 0
				for statement, count := range perRow {
					if strings.Contains(statement, fragment) {
						got += count
					}
				}
				if got != want {
					t.Errorf("%q ran %d times, want %d", fragment, got, want)
				}
			}
		}
	}
	measure("preview", 5, func() error {
		result, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, input)
		if err == nil && !result.CanApply {
			t.Fatalf("the paste was rejected: %+v", result.Items[0])
		}
		input.PreviewHash = result.PreviewHash
		return err
	})
	var applied workitemmodel.WorkItemBatchResult
	measure("apply", 21, func() (err error) {
		applied, err = world.WorkItems.ApplyRecordBatchUpdate(ctx, workItemActorForAPITest(t, editor), project.ID, input)
		return err
	})
	if len(applied.Items) != rowCount {
		t.Fatalf("applied %d rows", len(applied.Items))
	}
	var written int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records r
		JOIN search_documents t ON (t.tenant_id,t.project_id,t.object_kind,t.object_id,t.fragment_kind,t.fragment_id)
			=(r.tenant_id,r.project_id,'work_item',r.id::text,'title','')
		JOIN search_documents n ON (n.tenant_id,n.project_id,n.object_kind,n.object_id,n.fragment_kind,n.fragment_id)
			=(r.tenant_id,r.project_id,'work_item',r.id::text,'description','notes')
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.planned_due_date='2030-01-02'
		AND r.title='粘贴行 '||(r.attributes->>'points') AND r.attributes->>'notes'='备注 '||(r.attributes->>'points')
		AND r.attributes->>'level'='high' AND r.attributes->>'reviewer'=$3
		AND t.content=r.title AND n.content=r.attributes->>'notes'`, owner.TenantID, project.ID, editor.MemberID).Scan(&written))
	if written != rowCount {
		t.Fatalf("%d rows hold their own values and search text, want %d", written, rowCount)
	}
	var published int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND event_type='work_item.updated'
		AND customer_payload#>'{data,fieldIds}'=payload#>'{data,fieldIds}'
        AND customer_payload->>'event_id'=event_id AND NOT (customer_payload->'resource' ? 'revision')`, owner.TenantID, project.ID).Scan(&published))
	if published != rowCount {
		t.Fatalf("%d customer events name the changed fields, want %d", published, rowCount)
	}
}

func TestRecordProducerSnapshotsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor := definitionActorForAPITest(t, admin)
	space, err := world.Definition.CreateSpace(ctx, actor, "Record event producers")
	must(t, err)
	line := "shipping"
	_, err = world.Definition.ReplaceSpaceBusinessLines(ctx, actor, space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []definitionmodel.BusinessLineDefinition{{ID: line, RoutingKey: line, Name: "Shipping", Active: true}},
	})
	must(t, err)
	config := projectfixture.SampleDefinition()
	config.Types[0].BusinessLineForm = &configmodel.ProjectBusinessLineForm{CreateMode: "optional"}
	release := publishAPITestTemplate(t, world, admin, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "Record events", SpaceID: space.ID}, release)
	must(t, err)
	item, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "New issue"}, "")
	must(t, err)
	title, status := "Updated issue", "closed"
	for _, patch := range []workitemtx.UpdateRecordTxInput{
		{Title: &title, Values: map[string]json.RawMessage{"priority": json.RawMessage(`"normal"`)}},
		{AssigneeIDs: []string{admin.MemberID}},
		{RoleAssignments: map[string][]string{"qa": {admin.MemberID}}},
		{BusinessLineID: &line},
		{Status: &status},
	} {
		patch.Revision = item.Revision
		item, err = updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, item.ID, patch)
		must(t, err)
	}
	for name, want := range map[string]string{
		"work_item.created":               `{"typeId":"bug","workflowId":"regular"}`,
		"work_item.updated":               `{"titleChanged":true,"fieldIds":["priority"]}`,
		"work_item.assignees_changed":     `{}`,
		"work_item.roles_changed":         `{"roleIds":["qa"]}`,
		"work_item.business_line_changed": `{"previousBusinessLineId":null,"businessLineId":"shipping"}`,
		"work_item.status_changed":        `{"previousStatus":"open","status":"closed"}`,
	} {
		var total, matching int
		must(t, db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE customer_visible
            AND customer_payload->>'type'=$4 AND customer_payload->'data'=$5::jsonb
            AND customer_payload->'resource'=jsonb_build_object('type','work_item','id',$3::text))
            FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,$4) AND payload #>> '{resource,id}'=$3`,
			admin.TenantID, project.ID, item.ID, name, want).Scan(&total, &matching))
		if total != 1 || matching != 1 {
			t.Errorf("%s produced %d events, %d with exact public data %s", name, total, matching, want)
		}
	}
}

func TestRecordBatchListAndSprintHTTPOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	owner := definitionActorForAPITest(t, admin)
	space, err := world.Definition.CreateSpace(ctx, owner, "分派验收")
	must(t, err)
	one := 1
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: "分派范围", SpaceID: space.ID},
		configmodel.ProjectDefinition{Revision: 1,
			Fields: []configmodel.ProjectField{{ID: "labels", Key: "labels", Name: "标签", Kind: "tags"}},
			Types: []configmodel.ProjectWorkItemType{
				{ID: "story", Key: "story", Name: "需求", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "labels"}}},
				{ID: "iteration", Key: "iteration", Name: "迭代", Visibility: "participants", WorkflowIDs: []string{"sprint-flow"}, DefaultWorkflowID: "sprint-flow", Sprint: &configmodel.SprintSettings{ItemRelationIDs: []string{"stories"}}}},
			Workflows: []configmodel.ProjectWorkflow{{ID: "sprint-flow", Key: "sprint-flow", Name: "迭代流程", InitialStatusID: "open",
				Statuses:    []configmodel.WorkflowStatus{{ID: "open", Name: "计划", Category: "todo"}, {ID: "active", Name: "进行", Category: "in_progress"}, {ID: "closed", Name: "结束", Category: "done"}},
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "active"}, {From: "active", To: "closed"}}}},
			Relations: []configmodel.Relation{{ID: "stories", Name: "迭代需求", ReverseName: "所属迭代", SourceTypeID: "iteration", TargetTypeID: "story", TargetMax: &one}},
		})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, owner, project.ID, editor.MemberID, "editor")
	must(t, err)
	cfg, err := world.Definition.Config(ctx, owner, project.ID)
	must(t, err)
	makeItem := func(kind, title string) workitemmodel.Record {
		t.Helper()
		rec, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return rec
	}
	story := makeItem("story", "需求")
	hidden := makeItem("iteration", "私有迭代")
	member := memberTestHandler(t, world, editor, api.Config{})
	root := "/open/v1/projects/" + project.ID
	read := func() workitembiz.WorkItemSnapshot {
		t.Helper()
		resp := httptest.NewRecorder()
		member.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, root+"/records/"+story.ID, nil))
		var result struct {
			workitembiz.WorkItemSnapshot
			Attachments []workitemmodel.RecordAttachment `json:"attachments"`
		}
		must(t, json.Unmarshal(resp.Body.Bytes(), &result))
		if resp.Code != http.StatusOK || result.Attachments == nil || len(result.Attachments) != 0 || result.SprintID != "" || strings.Contains(resp.Body.String(), hidden.ID) {
			t.Fatalf("unexpected visible item: %s", resp.Body)
		}
		return result.WorkItemSnapshot
	}
	post := func(path string, body any, key string, status int, reply any) string {
		t.Helper()
		raw, err := json.Marshal(body)
		must(t, err)
		req := httptest.NewRequest(http.MethodPost, root+path, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp := httptest.NewRecorder()
		member.ServeHTTP(resp, req)
		if resp.Code != status || strings.Contains(resp.Body.String(), hidden.ID) {
			t.Fatalf("%s returned %d: %s", path, resp.Code, resp.Body)
		}
		if reply != nil {
			must(t, json.Unmarshal(resp.Body.Bytes(), reply))
		}
		return resp.Body.String()
	}
	initial := read()
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateLinkInput{RelationID: "stories", SourceID: hidden.ID, TargetID: story.ID})
	must(t, err)
	if read().Revision != initial.Revision {
		t.Fatal("hidden sprint changed the editor's scoped revision")
	}
	const path = "/records/batch-update:"
	input := workitembiz.RecordBatchUpdateInput{ExpectedConfigRevision: cfg.Revision, Items: []workitembiz.RecordBatchUpdateItem{{ID: story.ID, Revision: initial.Revision}},
		Values:      map[string]workitembiz.RecordBatchFieldChange{"labels": {Add: []string{"Alpha", "alpha"}, Remove: []string{"absent"}}},
		AssigneeIDs: &workitembiz.RecordBatchAssigneeChange{Add: []string{editor.MemberID}}, SprintID: workitembiz.RecordBatchSprint{Clear: true}}
	var refused workitembiz.RecordBatchUpdatePreview
	post(path+"preview", input, "", http.StatusOK, &refused)
	if refused.CanApply || refused.PreviewHash != "" || len(refused.Items) != 1 || refused.Items[0].Code != "sprint_target_unavailable" {
		t.Fatalf("cleared a hidden sprint: %+v", refused)
	}
	input.SprintID = workitembiz.RecordBatchSprint{}
	var allowed workitembiz.RecordBatchUpdatePreview
	post(path+"preview", input, "", http.StatusOK, &allowed)
	if !allowed.CanApply || allowed.PreviewHash == "" {
		t.Fatalf("unexpected rejection: %+v", allowed)
	}
	input.PreviewHash = allowed.PreviewHash
	mismatch := input
	mismatch.AssigneeIDs = &workitembiz.RecordBatchAssigneeChange{Set: []string{editor.MemberID}}
	if body := post(path+"apply", mismatch, "tags", http.StatusConflict, nil); !strings.Contains(body, "invalid_record_batch_preview") {
		t.Fatal(body)
	}
	var receipt, again workitembiz.WorkItemBatchResult
	post(path+"apply", input, "tags", http.StatusOK, &receipt)
	post(path+"apply", input, "tags", http.StatusOK, &again)
	after := read()
	var labels []string
	must(t, json.Unmarshal(after.Values["labels"], &labels))
	if !reflect.DeepEqual(receipt, again) || len(receipt.Items) != 1 || receipt.Items[0].Revision != after.Revision || !slices.Equal(labels, []string{"Alpha", "alpha"}) || !slices.Equal(after.AssigneeIDs, []string{editor.MemberID}) {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	job := workitembiz.RecordBatchInput{Action: workitemmodel.RecordBatchUpdate, ExpectedConfigRevision: cfg.Revision, Items: []workitemmodel.WorkItemBatchItem{{ID: story.ID, Revision: after.Revision}},
		RecordBatchChanges: workitembiz.RecordBatchChanges{AssigneeIDs: &workitembiz.RecordBatchAssigneeChange{Set: []string{}}, Values: map[string]workitembiz.RecordBatchFieldChange{"labels": {Remove: []string{"Alpha"}}}}}
	bad := job
	bad.Action = workitemmodel.RecordBatchArchive
	if body := post("/record-batches", bad, "", http.StatusBadRequest, nil); !strings.Contains(body, "invalid_record_batch") {
		t.Fatal(body)
	}
	post("/record-batches", job, "", http.StatusAccepted, nil)
	_, err = world.WorkItems.RunNextRecordBatch(ctx)
	must(t, err)
	after = read()
	must(t, json.Unmarshal(after.Values["labels"], &labels))
	if len(after.AssigneeIDs) != 0 || !slices.Equal(labels, []string{"alpha"}) {
		t.Fatal("worker lost list operations")
	}
	actual, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, story.ID)
	must(t, err)
	if actual.SprintID != hidden.ID {
		t.Fatal("omitting sprintId changed the hidden membership")
	}
}
