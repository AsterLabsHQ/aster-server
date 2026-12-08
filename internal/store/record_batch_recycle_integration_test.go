package store_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordBatchRecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "批量工作项回收站依赖", TemplateID: "software"})
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "母工作项"}, "")
	must(t, err)
	pack, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, "requirement_delivery", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(pack.Items) != 2 || !slices.Equal(pack.Items[1].PredecessorIDs, []string{pack.Items[0].ID}) {
		t.Fatalf("fixture failed to create sibling dependency: %+v", pack.Items)
	}
	predecessor, successor := pack.Items[0], pack.Items[1]
	successor, err = setWorkItemArchived(repo, ctx, admin, project.ID, successor.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, successor.ID), true)
	must(t, err)
	app := store.Principal{TenantID: admin.TenantID, AppID: "batch-recycle-app", InstallationID: "batch-recycle-install"}

	counts := func() [4]int {
		t.Helper()
		return actionPolicyCounts(t, db, admin.TenantID, project.ID)
	}
	ready := func(input store.RecordBatchLifecycleInput, order ...string) store.RecordBatchLifecycleInput {
		t.Helper()
		before := counts()
		plan, err := previewWorkItemBatchLifecycle(repo, ctx, admin, project.ID, input)
		must(t, err)
		if !plan.CanApply || len(plan.PreviewHash) != 64 || plan.Action != input.Action || plan.ConfigRevision != input.ExpectedConfigRevision ||
			len(plan.Items) != len(input.Items) || !slices.Equal(plan.ExecutionOrder, order) || counts() != before {
			t.Fatalf("unexpected or mutating recycle preview: %+v", plan)
		}
		for _, item := range plan.Items {
			if !item.Allowed || !item.WillChange || item.Code != "" {
				t.Fatalf("eligible row incorrectly classified: %+v", item)
			}
		}
		input.PreviewHash = plan.PreviewHash
		return input
	}
	assertState := func(deleted bool, records ...store.Record) {
		t.Helper()
		for _, item := range records {
			var revision int64
			var marked, archived bool
			must(t, db.QueryRowContext(ctx, `SELECT revision,deleted_at IS NOT NULL,archived_at IS NOT NULL
				FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, item.ID).Scan(&revision, &marked, &archived))
			if revision != item.Revision || marked != deleted || archived != (item.ArchivedAt != nil) {
				t.Fatalf("wrong row lifecycle state for %s: revision=%d deleted=%t archived=%t", item.ID, revision, marked, archived)
			}
		}
	}
	assertFaultRollback := func(input store.RecordBatchLifecycleInput, eventType, faultID string, deleted bool, records ...store.Record) {
		t.Helper()
		const constraint = "test_fail_second_recycle_row"
		before := counts()
		_, err := db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE event_outbox ADD CONSTRAINT %s
			CHECK (event_type <> '%s' OR payload #>> '{resource,id}' <> '%s') NOT VALID`, constraint, eventType, faultID))
		must(t, err)
		_, failure := applyWorkItemBatchLifecycle(repo, ctx, admin, project.ID, input)
		_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT `+constraint)
		must(t, err)
		if failure == nil || !strings.Contains(failure.Error(), constraint) || before != counts() {
			t.Fatalf("outbox rejection did not roll back the full %s batch: %v", input.Action, failure)
		}
		assertState(deleted, records...)
	}
	assertEvents := func(eventType, dateField string, ordered ...string) {
		t.Helper()
		var ids string
		var projected int
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE(string_agg(a.resource_id, ',' ORDER BY o.position), ''),
			count(*) FILTER (WHERE a.actor_member_id=$4 AND o.customer_visible
				AND o.customer_payload #>> '{resource,revision}'=a.resource_revision::text
				AND o.customer_payload->'data'=a.details AND (o.customer_payload->'data') ? $5)
			FROM audit_events a JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
			WHERE (a.tenant_id,a.project_id,o.event_type)=($1,$2,$3)`, admin.TenantID, project.ID, eventType, admin.MemberID, dateField).
			Scan(&ids, &projected))
		if ids != strings.Join(ordered, ",") || projected != len(ordered) {
			t.Fatalf("events had the wrong order, revision, actor or customer metadata: %s %s (%d)", eventType, ids, projected)
		}
	}

	for _, missing := range []store.Record{parent, predecessor} {
		assertBatchRecycleBlock(t, repo, admin, project.ID, batchRecycleInput(t, repo, admin, project.ID, "delete", config.Revision, missing), missing.ID, "record_delete_blocked")
	}
	input := ready(batchRecycleInput(t, repo, admin, project.ID, "delete", config.Revision, parent, predecessor, successor), successor.ID, predecessor.ID, parent.ID)
	input.IdempotencyKey = "recycle-batch-delete"
	assertState(false, parent, predecessor, successor)
	_, err = previewWorkItemBatchLifecycle(repo, ctx, app, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = applyWorkItemBatchLifecycle(repo, ctx, app, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	tampered := input
	tampered.PreviewHash = strings.Repeat("0", 64)
	_, err = applyWorkItemBatchLifecycle(repo, ctx, admin, project.ID, tampered)
	requireDomainError(t, err, http.StatusConflict, "invalid_record_batch_lifecycle_preview")
	config.Modules = append(config.Modules, store.Module{ID: "batch-recycle-test", TypeID: "task", Name: "回收测试"})
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	_, err = applyWorkItemBatchLifecycle(repo, ctx, admin, project.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	input = ready(batchRecycleInput(t, repo, admin, project.ID, "delete", config.Revision, parent, predecessor, successor), successor.ID, predecessor.ID, parent.ID)
	title := "预检后更新的母工作项"
	parent, err = updateRecordForTest(repo, ctx, admin, project.ID, parent.ID, store.UpdateRecordInput{Revision: parent.Revision, Title: &title})
	must(t, err)
	assertBatchRecycleBlock(t, repo, admin, project.ID, input, parent.ID, "stale_revision")
	beforeFailure := counts()
	_, err = applyWorkItemBatchLifecycle(repo, ctx, admin, project.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	assertState(false, parent, predecessor, successor)
	if counts() != beforeFailure {
		t.Fatal("stale third entry wrote batch side effects")
	}
	input = ready(batchRecycleInput(t, repo, admin, project.ID, "delete", config.Revision, parent, predecessor, successor), successor.ID, predecessor.ID, parent.ID)
	input.IdempotencyKey = "recycle-batch-delete"
	assertFaultRollback(input, "work_item.deleted", predecessor.ID, false, parent, predecessor, successor)
	removed, err := applyWorkItemBatchLifecycle(repo, ctx, admin, project.ID, input)
	must(t, err)
	assertBatchLifecycleRevisions(t, removed.Items, parent, predecessor, successor)
	assertEvents("work_item.deleted", "deletedAt", successor.ID, predecessor.ID, parent.ID)
	beforeReplay := counts()
	replay, err := applyWorkItemBatchLifecycle(repo, ctx, admin, project.ID, input)
	must(t, err)
	if counts() != beforeReplay || !reflect.DeepEqual(removed, replay) {
		t.Fatalf("immutable delete replay changed stored state or receipt: %+v", replay)
	}
	for _, item := range []*store.Record{&parent, &predecessor, &successor} {
		item.Revision++
		_, err = readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	assertState(true, parent, predecessor, successor)
	assertBatchRecycleBlock(t, repo, admin, project.ID, batchRecycleInput(t, repo, admin, project.ID, "delete", config.Revision, successor), successor.ID, "record_not_found")
	assertBatchRecycleBlock(t, repo, admin, project.ID, batchRecycleInput(t, repo, admin, project.ID, "recover", config.Revision, successor), successor.ID, "record_restore_blocked")
	input = ready(batchRecycleInput(t, repo, admin, project.ID, "recover", config.Revision, successor, predecessor, parent), parent.ID, predecessor.ID, successor.ID)
	input.IdempotencyKey = "recycle-batch-delete"
	_, err = applyWorkItemBatchLifecycle(repo, ctx, admin, project.ID, input)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	input.IdempotencyKey = "recycle-batch-recover"
	assertFaultRollback(input, "work_item.recovered", predecessor.ID, true, parent, predecessor, successor)
	recovered, err := applyWorkItemBatchLifecycle(repo, ctx, admin, project.ID, input)
	must(t, err)
	assertBatchLifecycleRevisions(t, recovered.Items, parent, predecessor, successor)
	assertEvents("work_item.recovered", "previousDeletedAt", parent.ID, predecessor.ID, successor.ID)
	beforeReplay = counts()
	replay, err = applyWorkItemBatchLifecycle(repo, ctx, admin, project.ID, input)
	must(t, err)
	if counts() != beforeReplay || !reflect.DeepEqual(recovered, replay) {
		t.Fatalf("immutable recovery replay changed stored state or receipt: %+v", replay)
	}
	archived, err := readWorkItemArchivedRecords(repo, ctx, admin, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(archived.Items) != 1 || archived.Items[0].ID != successor.ID || archived.Items[0].ArchivedAt == nil ||
		!archived.Items[0].ArchivedAt.Equal(*successor.ArchivedAt) {
		t.Fatalf("recovery lost the original archived row: %+v", archived.Items)
	}
	for _, item := range []*store.Record{&parent, &predecessor, &successor} {
		item.Revision++
		live := archived.Items[0]
		if item.ArchivedAt == nil {
			live, err = readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
			must(t, err)
		}
		if live.Status != item.Status || live.OwnerID != item.OwnerID || !slices.Equal(live.PredecessorIDs, item.PredecessorIDs) {
			t.Fatalf("recovery changed status, owner or predecessor: %+v", live)
		}
	}
	assertState(false, parent, predecessor, successor)
	assertBatchRecycleBlock(t, repo, admin, project.ID, batchRecycleInput(t, repo, admin, project.ID, "recover", config.Revision, successor), successor.ID, "record_not_found")

	t.Run("an owner returns to its archive before an active child can recover", func(t *testing.T) {
		ctx := t.Context()
		owner, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "被归档的所属工作项"}, "")
		must(t, err)
		child, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "task", Title: "原本活跃的子任务", OwnerID: owner.ID}, "")
		must(t, err)
		must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, child.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, child.ID)))
		child.Revision++
		owner, err = setWorkItemArchived(repo, ctx, admin, project.ID, owner.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, owner.ID), true)
		must(t, err)
		must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, owner.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, owner.ID)))
		owner.Revision++
		before := counts()
		assertBatchRecycleBlock(t, repo, admin, project.ID, batchRecycleInput(t, repo, admin, project.ID, "recover", config.Revision, child, owner), child.ID, "record_owner_archived")
		assertState(true, child, owner)
		if counts() != before {
			t.Fatal("blocked recovery preview updated an archived owner")
		}
	})
}

func batchRecycleInput(t *testing.T, repo *store.Store, actor store.Principal, projectID, action string, configRevision int64, records ...store.Record) store.RecordBatchLifecycleInput {
	input := store.RecordBatchLifecycleInput{Action: action, ExpectedConfigRevision: configRevision}
	for _, item := range records {
		revision := unmatchedWorkItemRevision
		if action == "recover" {
			revision = recycleFixtureRevision(t, repo, actor, projectID, item.ID)
		} else {
			revision = lifecycleFixtureRevision(t, repo, actor, projectID, item.ID)
		}
		input.Items = append(input.Items, store.WorkItemBatchItem{ID: item.ID, Revision: revision})
	}
	return input
}

func assertBatchRecycleBlock(t *testing.T, repo *store.Store, actor store.Principal, projectID string,
	input store.RecordBatchLifecycleInput, recordID, code string,
) store.RecordBatchLifecyclePreview {
	t.Helper()
	preview, err := previewWorkItemBatchLifecycle(repo, t.Context(), actor, projectID, input)
	must(t, err)
	if preview.CanApply || preview.PreviewHash != "" || len(preview.ExecutionOrder) != 0 || !slices.ContainsFunc(preview.Items, func(item store.RecordBatchLifecyclePreviewItem) bool {
		return item.ID == recordID && !item.Allowed && !item.WillChange && item.Code == code
	}) {
		t.Fatalf("expected %s on %s, got %+v", code, recordID, preview)
	}
	return preview
}

func TestRecordBatchRecyclePermissionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "批量回收授权空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, editor.MemberID, "member")
	must(t, err)
	makeGroup := func(name string) store.TenantPermissionGroup {
		t.Helper()
		group, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, store.CreateTenantPermissionGroupInput{Name: name, MemberIDs: []string{editor.MemberID}})
		must(t, err)
		return group
	}
	readGroup, recycleGroup, batchGroup := makeGroup("工作项可读"), makeGroup("单项删除和恢复"), makeGroup("允许批量")
	editors := &store.WorkItemActionRule{ProjectEditors: true}
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "parent", Key: "parent", Name: "可批量回收的母工作项", ActionPolicy: &store.WorkItemActionPolicy{Delete: editors, Recover: editors}},
			{ID: "hidden", Key: "hidden", Name: "编辑者不可读的子任务", IsTask: true, Visibility: "participants",
				ActionPolicy: &store.WorkItemActionPolicy{Delete: editors, Recover: editors}},
			{ID: "single-only", Key: "single-only", Name: "授权单项操作但不允许批量", IsTask: true,
				ActionPolicy: &store.WorkItemActionPolicy{Delete: editors, Recover: editors, BatchUpdate: &store.WorkItemActionRule{}}},
			{ID: "batch-only", Key: "batch-only", Name: "允许批量但没有删除或恢复许可",
				ActionPolicy: &store.WorkItemActionPolicy{Delete: &store.WorkItemActionRule{}, Recover: &store.WorkItemActionRule{}, BatchUpdate: editors}},
			{ID: "grouped", Key: "grouped", Name: "按不同权限组授权", ReadGroupIDs: []string{readGroup.ID},
				ActionPolicy: &store.WorkItemActionPolicy{
					Delete:      &store.WorkItemActionRule{GroupIDs: []string{recycleGroup.ID}},
					Recover:     &store.WorkItemActionRule{GroupIDs: []string{recycleGroup.ID}},
					BatchUpdate: &store.WorkItemActionRule{GroupIDs: []string{batchGroup.ID}},
				}},
		},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "回收操作和批量权限相互独立", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	create := func(kind, title, ownerID string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: kind, Title: title, OwnerID: ownerID}, "")
		must(t, err)
		return item
	}
	previewWithPolicy := func(input store.RecordBatchLifecycleInput, recordID, code string) {
		t.Helper()
		assertBatchRecycleBlock(t, repo, editor, project.ID, input, recordID, code)
	}
	hiddenParent := create("parent", "存在不可见子任务", "")
	singleParent := create("parent", "存在只允许单项操作的子任务", "")
	hiddenChild := create("hidden", "不可见的子任务", hiddenParent.ID)
	singleChild := create("single-only", "只能单独处理的子任务", singleParent.ID)
	for _, child := range []struct {
		owner store.Record
		item  store.Record
		code  string
	}{{hiddenParent, hiddenChild, "record_not_found"}, {singleParent, singleChild, "record_action_forbidden"}} {
		input := batchRecycleInput(t, repo, editor, project.ID, "delete", config.Revision, child.owner, child.item)
		previewWithPolicy(input, child.item.ID, child.code)
		previewWithPolicy(input, child.owner.ID, "record_lifecycle_topology_authority_required")
	}
	batchOnly := create("batch-only", "只给批量操作的工作项", "")
	previewWithPolicy(batchRecycleInput(t, repo, editor, project.ID, "delete", config.Revision, batchOnly), batchOnly.ID, "record_action_forbidden")
	must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, batchOnly.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, batchOnly.ID)))
	batchOnly.Revision++
	previewWithPolicy(batchRecycleInput(t, repo, editor, project.ID, "recover", config.Revision, batchOnly), batchOnly.ID, "record_not_found")
	// Independent single-record permissions alone cannot authorize batch recovery.
	must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, singleChild.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, singleChild.ID)))
	singleChild.Revision++
	previewWithPolicy(batchRecycleInput(t, repo, editor, project.ID, "recover", config.Revision, singleChild), singleChild.ID, "record_not_found")

	grouped := create("grouped", "授权会撤回的工作项", "")
	setGroup := func(group *store.TenantPermissionGroup, active bool) {
		t.Helper()
		members := []string{}
		if active {
			members = append(members, editor.MemberID)
		}
		newGroup, err := definitionServiceForTest(repo).UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, group.ID, store.UpdateTenantPermissionGroupInput{
			Name: group.Name, Active: true, Revision: group.Revision, MemberIDs: members,
		})
		must(t, err)
		*group = newGroup
	}
	prepare := func(op string, record store.Record) store.RecordBatchLifecycleInput {
		t.Helper()
		input := batchRecycleInput(t, repo, editor, project.ID, op, config.Revision, record)
		preview, err := previewWorkItemBatchLifecycle(repo, ctx, editor, project.ID, input)
		must(t, err)
		if !preview.CanApply || len(preview.PreviewHash) != 64 {
			t.Fatalf("all three active grants should authorize %s: %+v", op, preview)
		}
		input.PreviewHash, input.IdempotencyKey = preview.PreviewHash, "grouped-batch-"+op
		return input
	}
	deletion := batchRecycleInput(t, repo, editor, project.ID, "delete", config.Revision, grouped)
	previewWithPolicy(deletion, grouped.ID, "record_lifecycle_topology_authority_required")
	setGroup(&recycleGroup, false)
	previewWithPolicy(deletion, grouped.ID, "record_action_forbidden")
	setGroup(&recycleGroup, true)
	setGroup(&batchGroup, false)
	previewWithPolicy(deletion, grouped.ID, "record_action_forbidden")
	setGroup(&batchGroup, true)
	setGroup(&readGroup, false)
	previewWithPolicy(deletion, grouped.ID, "record_not_found")
	setGroup(&readGroup, true)
	must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, grouped.ID,
		lifecycleFixtureRevision(t, repo, admin, project.ID, grouped.ID)))
	recovery := prepare("recover", grouped)
	setGroup(&readGroup, false)
	_, err = applyWorkItemBatchLifecycle(repo, ctx, editor, project.ID, recovery)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = readWorkItemRecord(repo, ctx, admin, project.ID, grouped.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	setGroup(&readGroup, true)
	back, err := applyWorkItemBatchLifecycle(repo, ctx, editor, project.ID, recovery)
	must(t, err)
	assertBatchLifecycleRevisions(t, back.Items, grouped)
	setGroup(&recycleGroup, false)
	_, err = applyWorkItemBatchLifecycle(repo, ctx, editor, project.ID, recovery)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	setGroup(&recycleGroup, true)
	replayed, err := applyWorkItemBatchLifecycle(repo, ctx, editor, project.ID, recovery)
	must(t, err)
	if !reflect.DeepEqual(replayed, back) {
		t.Fatalf("current group grants should permit replaying the original receipt: %+v", replayed)
	}
}
