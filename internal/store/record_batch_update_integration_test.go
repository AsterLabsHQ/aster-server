package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordBatchUpdateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	ordinary := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	viewer := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{Name: "可批量编辑", MemberIDs: []string{editor.MemberID}})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "批量修改验收")
	must(t, err)
	definition := store.ProjectDefinition{Revision: 1,
		Fields: []store.ProjectField{{ID: "notes", Key: "notes", Name: "备注", Kind: "text"},
			{ID: "guarded", Key: "guarded", Name: "依赖关联授权", Kind: "boolean"}},
		Types: []store.ProjectWorkItemType{
			{ID: "story", Key: "story", Name: "需求", FieldBindings: []store.ProjectFieldBinding{{FieldID: "notes"}},
				ActionPolicy: &store.WorkItemActionPolicy{BatchUpdate: &store.WorkItemActionRule{GroupIDs: []string{group.ID}}}},
			{ID: "private", Key: "private", Name: "私有任务", Visibility: "participants"},
			{ID: "sensitive", Key: "sensitive", Name: "敏感任务",
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "notes", WriteGroupIDs: []string{group.ID}}}},
			{ID: "linked", Key: "linked", Name: "关联项", FieldBindings: []store.ProjectFieldBinding{{FieldID: "guarded"}},
				VisibilityRules: []store.WorkItemVisibilityRule{{ID: "peer-scope", Name: "关联参与人", Match: "all",
					Conditions:          []store.WorkItemVisibilityCondition{{FieldID: "guarded", Operator: "equals", Value: json.RawMessage(`true`)}},
					RelatedParticipants: []store.WorkItemRelatedParticipant{{RelationID: "anchor", Direction: "forward"}}}}},
		},
		Relations: []store.Relation{{ID: "anchor", Name: "权限来源", ReverseName: "授权对象", SourceTypeID: "linked", TargetTypeID: "linked"}},
	}
	release := publishDefinitionFixture(t, repo, owner, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "批量修改验收项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{editor, ordinary} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(kind, title string, values map[string]json.RawMessage, assignees []string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
			TypeID: kind, Title: title, Values: values, AssigneeIDs: assignees, Schedule: &store.Schedule{DueDate: "2030-01-02"},
		}, "")
		must(t, err)
		return item
	}
	notes := map[string]json.RawMessage{"notes": json.RawMessage(`"原值"`)}
	records := []store.Record{create("story", "需求甲", notes, []string{ordinary.MemberID}), create("story", "需求乙", notes, []string{editor.MemberID})}
	slices.SortFunc(records, func(a, b store.Record) int { return strings.Compare(a.ID, b.ID) })
	private := create("private", "仅对参与人可见", nil, []string{editor.MemberID})
	sensitive := create("sensitive", "字段权限", notes, nil)
	rows := func(records ...store.Record) []store.WorkItemBatchItem {
		result := make([]store.WorkItemBatchItem, 0, len(records))
		for _, item := range records {
			result = append(result, store.WorkItemBatchItem{ID: item.ID, Revision: currentWorkItemRevision(t, repo, editor, project.ID, item.ID)})
		}
		return result
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	expectBlocked := func(actor store.Principal, input workitemfixture.RecordBatchUpdateInput, code string) {
		t.Helper()
		preview, err := previewWorkItemBatchUpdate(repo, ctx, actor, project.ID, input)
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
	_, err = previewWorkItemBatchUpdate(repo, ctx, viewer, project.ID, restricted)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = updateRecordForTest(repo, ctx, ordinary, project.ID, records[0].ID, store.UpdateRecordInput{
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
	preview, err := previewWorkItemBatchUpdate(repo, ctx, editor, project.ID, clear)
	must(t, err)
	if !preview.CanApply || len(preview.PreviewHash) != 64 || len(preview.Items) != 2 || getAudit() != beforePreview {
		t.Fatalf("expected an authorized and read-only preview, got %+v", preview)
	}
	clear.PreviewHash, clear.IdempotencyKey = preview.PreviewHash, "confirmed-batch"
	changed := "预检后发生编辑"
	updated, err := updateRecordForTest(repo, ctx, owner, project.ID, records[1].ID, store.UpdateRecordInput{Revision: records[1].Revision, Title: &changed})
	must(t, err)
	beforeFailedWrite := getAudit()
	_, err = applyWorkItemBatchUpdate(repo, ctx, editor, project.ID, clear)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	first, err := readWorkItemRecord(repo, ctx, owner, project.ID, records[0].ID)
	must(t, err)
	if first.Revision != records[0].Revision || string(first.Values["notes"]) != `"原值"` || getAudit() != beforeFailedWrite {
		t.Fatal("a stale later row left partial writes or events")
	}
	clear.Items = rows(first, updated)
	preview, err = previewWorkItemBatchUpdate(repo, ctx, editor, project.ID, clear)
	must(t, err)
	clear.PreviewHash = preview.PreviewHash
	result, err := applyWorkItemBatchUpdate(repo, ctx, editor, project.ID, clear)
	must(t, err)
	if len(result.Items) != 2 || result.ConfigRevision != config.Revision {
		t.Fatalf("unexpected receipt: %+v", result)
	}
	for i, item := range result.Items {
		record, err := readWorkItemRecord(repo, ctx, editor, project.ID, item.ID)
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
	replayed, err := applyWorkItemBatchUpdate(repo, ctx, editor, project.ID, clear)
	must(t, err)
	if !reflect.DeepEqual(replayed, result) || getAudit() != afterWrite {
		t.Fatalf("idempotent retry changed the receipt or events: %+v", replayed)
	}

	linked := []store.Record{create("linked", "关联项一", nil, []string{editor.MemberID}), create("linked", "关联项二", nil, []string{editor.MemberID})}
	slices.SortFunc(linked, func(a, b store.Record) int { return strings.Compare(a.ID, b.ID) })
	dependent, err := updateRecordForTest(repo, ctx, owner, project.ID, linked[0].ID, store.UpdateRecordInput{
		Revision: linked[0].Revision, Values: map[string]json.RawMessage{"guarded": json.RawMessage(`true`)},
	})
	must(t, err)
	anchor := linked[1]
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(owner), project.ID, store.CreateLinkInput{RelationID: "anchor", SourceID: dependent.ID, TargetID: anchor.ID})
	must(t, err)
	linkedPatch := workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision, Items: rows(dependent, anchor),
		AssigneeIDs: []string{}, Schedule: &workitemfixture.Schedule{}}
	linkedPreview, err := previewWorkItemBatchUpdate(repo, ctx, editor, project.ID, linkedPatch)
	must(t, err)
	if !linkedPreview.CanApply {
		t.Fatalf("each item is writable under the original relationship graph: %+v", linkedPreview)
	}
	linkedPatch.PreviewHash = linkedPreview.PreviewHash
	beforeLinked := getAudit()
	_, err = applyWorkItemBatchUpdate(repo, ctx, editor, project.ID, linkedPatch)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	for _, item := range []store.Record{dependent, anchor} {
		record, err := readWorkItemRecord(repo, ctx, editor, project.ID, item.ID)
		must(t, err)
		if record.Revision != item.Revision || len(record.AssigneeIDs) != 1 || record.Schedule == nil || getAudit() != beforeLinked {
			t.Fatal("a later row revoked an earlier row's access without rolling back the batch")
		}
	}

	locked := []store.Record{create("linked", "待重新指派一", nil, []string{ordinary.MemberID}), create("linked", "待重新指派二", nil, []string{ordinary.MemberID})}
	slices.SortFunc(locked, func(a, b store.Record) int { return strings.Compare(a.ID, b.ID) })
	anchor, bridge := locked[0], create("linked", "替代权限来源", nil, []string{editor.MemberID})
	dependent, err = updateRecordForTest(repo, ctx, owner, project.ID, locked[1].ID, store.UpdateRecordInput{
		Revision: locked[1].Revision, Values: map[string]json.RawMessage{"guarded": json.RawMessage(`true`)},
	})
	must(t, err)
	for _, target := range []store.Record{anchor, bridge} {
		_, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(owner), project.ID, store.CreateLinkInput{RelationID: "anchor", SourceID: dependent.ID, TargetID: target.ID})
		must(t, err)
	}
	grantingPatch := workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision, Items: rows(anchor, dependent), AssigneeIDs: []string{editor.MemberID}}
	grantingPreview, err := previewWorkItemBatchUpdate(repo, ctx, editor, project.ID, grantingPatch)
	must(t, err)
	if !grantingPreview.CanApply {
		t.Fatalf("the alternate anchor should make both rows visible during preview: %+v", grantingPreview)
	}
	grantingPatch.PreviewHash = grantingPreview.PreviewHash
	must(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(owner), project.ID, store.Link{RelationID: "anchor", SourceID: dependent.ID, TargetID: bridge.ID}))
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, dependent.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	beforeGrant := getAudit()
	_, err = applyWorkItemBatchUpdate(repo, ctx, editor, project.ID, grantingPatch)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	untouched, err := readWorkItemRecord(repo, ctx, editor, project.ID, anchor.ID)
	must(t, err)
	if untouched.Revision != anchor.Revision || !slices.Equal(untouched.AssigneeIDs, anchor.AssigneeIDs) || getAudit() != beforeGrant {
		t.Fatal("batch wrote a row that could grant access to another initially inaccessible row")
	}
	_, err = updateRecordForTest(repo, ctx, editor, project.ID, anchor.ID, store.UpdateRecordInput{Revision: anchor.Revision, AssigneeIDs: grantingPatch.AssigneeIDs})
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, dependent.ID)
	must(t, err)
}
