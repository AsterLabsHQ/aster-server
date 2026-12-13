package server_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordBatchRecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: "批量工作项回收站依赖", TemplateID: "software"})
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	parent, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "母工作项"}, "")
	must(t, err)
	pack, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, admin), project.ID, parent.ID, "requirement_delivery", planningbiz.ApplyTaskTemplateInput{})
	must(t, err)
	if len(pack.Items) != 2 || !slices.Equal(pack.Items[1].PredecessorIDs, []string{pack.Items[0].ID}) {
		t.Fatalf("fixture failed to create sibling dependency: %+v", pack.Items)
	}
	predecessor, successor := pack.Items[0], pack.Items[1]
	successor, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, successor.ID, lifecycleFixtureRevision(t, world, admin, project.ID, successor.ID), true)
	must(t, err)
	app := testworld.Actor{TenantID: admin.TenantID, AppID: "batch-recycle-app", InstallationID: "batch-recycle-install"}

	counts := func() [4]int {
		t.Helper()
		return actionPolicyCounts(t, db, admin.TenantID, project.ID)
	}
	ready := func(input workitembiz.RecordBatchLifecycleInput, order ...string) workitembiz.RecordBatchLifecycleInput {
		t.Helper()
		before := counts()
		plan, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, admin), project.ID, input)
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
	assertState := func(deleted bool, records ...workitemmodel.Record) {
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
	assertFaultRollback := func(input workitembiz.RecordBatchLifecycleInput, eventType, faultID string, deleted bool, records ...workitemmodel.Record) {
		t.Helper()
		const constraint = "test_fail_second_recycle_row"
		before := counts()
		_, err := db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE event_outbox ADD CONSTRAINT %s
			CHECK (event_type <> '%s' OR payload #>> '{resource,id}' <> '%s') NOT VALID`, constraint, eventType, faultID))
		must(t, err)
		_, failure := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, admin), project.ID, input)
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

	for _, missing := range []workitemmodel.Record{parent, predecessor} {
		assertBatchRecycleBlock(t, world, admin, project.ID, batchRecycleInput(t, world, admin, project.ID, "delete", config.Revision, missing), missing.ID, "record_delete_blocked")
	}
	input := ready(batchRecycleInput(t, world, admin, project.ID, "delete", config.Revision, parent, predecessor, successor), successor.ID, predecessor.ID, parent.ID)
	input.IdempotencyKey = "recycle-batch-delete"
	assertState(false, parent, predecessor, successor)
	_, err = world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, app), project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, app), project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	tampered := input
	tampered.PreviewHash = strings.Repeat("0", 64)
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, admin), project.ID, tampered)
	requireDomainError(t, err, http.StatusConflict, "invalid_record_batch_lifecycle_preview")
	config.Modules = append(config.Modules, configmodel.Module{ID: "batch-recycle-test", TypeID: "task", Name: "回收测试"})
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, admin), project.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	input = ready(batchRecycleInput(t, world, admin, project.ID, "delete", config.Revision, parent, predecessor, successor), successor.ID, predecessor.ID, parent.ID)
	title := "预检后更新的母工作项"
	parent, err = updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, parent.ID, workitemtx.UpdateRecordTxInput{Revision: parent.Revision, Title: &title})
	must(t, err)
	assertBatchRecycleBlock(t, world, admin, project.ID, input, parent.ID, "stale_revision")
	beforeFailure := counts()
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, admin), project.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	assertState(false, parent, predecessor, successor)
	if counts() != beforeFailure {
		t.Fatal("stale third entry wrote batch side effects")
	}
	input = ready(batchRecycleInput(t, world, admin, project.ID, "delete", config.Revision, parent, predecessor, successor), successor.ID, predecessor.ID, parent.ID)
	input.IdempotencyKey = "recycle-batch-delete"
	assertFaultRollback(input, "work_item.deleted", predecessor.ID, false, parent, predecessor, successor)
	removed, err := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, admin), project.ID, input)
	must(t, err)
	assertBatchLifecycleRevisions(t, removed.Items, parent, predecessor, successor)
	assertEvents("work_item.deleted", "deletedAt", successor.ID, predecessor.ID, parent.ID)
	beforeReplay := counts()
	replay, err := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, admin), project.ID, input)
	must(t, err)
	if counts() != beforeReplay || !reflect.DeepEqual(removed, replay) {
		t.Fatalf("immutable delete replay changed stored state or receipt: %+v", replay)
	}
	for _, item := range []*workitemmodel.Record{&parent, &predecessor, &successor} {
		item.Revision++
		_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	assertState(true, parent, predecessor, successor)
	assertBatchRecycleBlock(t, world, admin, project.ID, batchRecycleInput(t, world, admin, project.ID, "delete", config.Revision, successor), successor.ID, "record_not_found")
	assertBatchRecycleBlock(t, world, admin, project.ID, batchRecycleInput(t, world, admin, project.ID, "recover", config.Revision, successor), successor.ID, "record_restore_blocked")
	input = ready(batchRecycleInput(t, world, admin, project.ID, "recover", config.Revision, successor, predecessor, parent), parent.ID, predecessor.ID, successor.ID)
	input.IdempotencyKey = "recycle-batch-delete"
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, admin), project.ID, input)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	input.IdempotencyKey = "recycle-batch-recover"
	assertFaultRollback(input, "work_item.recovered", predecessor.ID, true, parent, predecessor, successor)
	recovered, err := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, admin), project.ID, input)
	must(t, err)
	assertBatchLifecycleRevisions(t, recovered.Items, parent, predecessor, successor)
	assertEvents("work_item.recovered", "previousDeletedAt", parent.ID, predecessor.ID, successor.ID)
	beforeReplay = counts()
	replay, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, admin), project.ID, input)
	must(t, err)
	if counts() != beforeReplay || !reflect.DeepEqual(recovered, replay) {
		t.Fatalf("immutable recovery replay changed stored state or receipt: %+v", replay)
	}
	archived, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(archived.Items) != 1 || archived.Items[0].ID != successor.ID || archived.Items[0].ArchivedAt == nil ||
		!archived.Items[0].ArchivedAt.Equal(*successor.ArchivedAt) {
		t.Fatalf("recovery lost the original archived row: %+v", archived.Items)
	}
	for _, item := range []*workitemmodel.Record{&parent, &predecessor, &successor} {
		item.Revision++
		live := archived.Items[0]
		if item.ArchivedAt == nil {
			live, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
			must(t, err)
		}
		if live.Status != item.Status || live.OwnerID != item.OwnerID || !slices.Equal(live.PredecessorIDs, item.PredecessorIDs) {
			t.Fatalf("recovery changed status, owner or predecessor: %+v", live)
		}
	}
	assertState(false, parent, predecessor, successor)
	assertBatchRecycleBlock(t, world, admin, project.ID, batchRecycleInput(t, world, admin, project.ID, "recover", config.Revision, successor), successor.ID, "record_not_found")

	t.Run("an owner returns to its archive before an active child can recover", func(t *testing.T) {
		ctx := t.Context()
		owner, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "被归档的所属工作项"}, "")
		must(t, err)
		child, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "原本活跃的子任务", OwnerID: owner.ID}, "")
		must(t, err)
		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, child.ID, lifecycleFixtureRevision(t, world, admin, project.ID, child.ID)))
		child.Revision++
		owner, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, owner.ID, lifecycleFixtureRevision(t, world, admin, project.ID, owner.ID), true)
		must(t, err)
		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, owner.ID, lifecycleFixtureRevision(t, world, admin, project.ID, owner.ID)))
		owner.Revision++
		before := counts()
		assertBatchRecycleBlock(t, world, admin, project.ID, batchRecycleInput(t, world, admin, project.ID, "recover", config.Revision, child, owner), child.ID, "record_owner_archived")
		assertState(true, child, owner)
		if counts() != before {
			t.Fatal("blocked recovery preview updated an archived owner")
		}
	})
}

func batchRecycleInput(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, action string, configRevision int64, records ...workitemmodel.Record) workitembiz.RecordBatchLifecycleInput {
	input := workitembiz.RecordBatchLifecycleInput{Action: action, ExpectedConfigRevision: configRevision}
	for _, item := range records {
		revision := unmatchedWorkItemRevision
		if action == "recover" {
			revision = recycleFixtureRevision(t, world, actor, projectID, item.ID)
		} else {
			revision = lifecycleFixtureRevision(t, world, actor, projectID, item.ID)
		}
		input.Items = append(input.Items, workitemdata.WorkItemBatchItem{ID: item.ID, Revision: revision})
	}
	return input
}

func assertBatchRecycleBlock(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID string,
	input workitembiz.RecordBatchLifecycleInput, recordID, code string,
) workitembiz.RecordBatchLifecyclePreview {
	t.Helper()
	preview, err := world.WorkItems.PreviewRecordBatchLifecycle(t.Context(), workItemActorForAPITest(t, actor), projectID, input)
	must(t, err)
	if preview.CanApply || preview.PreviewHash != "" || len(preview.ExecutionOrder) != 0 || !slices.ContainsFunc(preview.Items, func(item workitemdata.RecordBatchLifecyclePreviewItem) bool {
		return item.ID == recordID && !item.Allowed && !item.WillChange && item.Code == code
	}) {
		t.Fatalf("expected %s on %s, got %+v", code, recordID, preview)
	}
	return preview
}

func TestRecordBatchRecyclePermissionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "批量回收授权空间")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, editor.MemberID, "member")
	must(t, err)
	makeGroup := func(name string) identitymodel.TenantPermissionGroup {
		t.Helper()
		group, err := world.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, identitymodel.CreateTenantPermissionGroupInput{Name: name, MemberIDs: []string{editor.MemberID}})
		must(t, err)
		return group
	}
	readGroup, recycleGroup, batchGroup := makeGroup("工作项可读"), makeGroup("单项删除和恢复"), makeGroup("允许批量")
	editors := &configmodel.WorkItemActionRule{ProjectEditors: true}
	release := publishAPITestTemplate(t, world, admin, space.ID, configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "parent", Key: "parent", Name: "可批量回收的母工作项", ActionPolicy: &configmodel.WorkItemActionPolicy{Delete: editors, Recover: editors}},
			{ID: "hidden", Key: "hidden", Name: "编辑者不可读的子任务", IsTask: true, Visibility: "participants",
				ActionPolicy: &configmodel.WorkItemActionPolicy{Delete: editors, Recover: editors}},
			{ID: "single-only", Key: "single-only", Name: "授权单项操作但不允许批量", IsTask: true,
				ActionPolicy: &configmodel.WorkItemActionPolicy{Delete: editors, Recover: editors, BatchUpdate: &configmodel.WorkItemActionRule{}}},
			{ID: "batch-only", Key: "batch-only", Name: "允许批量但没有删除或恢复许可",
				ActionPolicy: &configmodel.WorkItemActionPolicy{Delete: &configmodel.WorkItemActionRule{}, Recover: &configmodel.WorkItemActionRule{}, BatchUpdate: editors}},
			{ID: "grouped", Key: "grouped", Name: "按不同权限组授权", ReadGroupIDs: []string{readGroup.ID},
				ActionPolicy: &configmodel.WorkItemActionPolicy{
					Delete:      &configmodel.WorkItemActionRule{GroupIDs: []string{recycleGroup.ID}},
					Recover:     &configmodel.WorkItemActionRule{GroupIDs: []string{recycleGroup.ID}},
					BatchUpdate: &configmodel.WorkItemActionRule{GroupIDs: []string{batchGroup.ID}},
				}},
		},
	})
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "回收操作和批量权限相互独立", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	create := func(kind, title, ownerID string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, OwnerID: ownerID}, "")
		must(t, err)
		return item
	}
	previewWithPolicy := func(input workitembiz.RecordBatchLifecycleInput, recordID, code string) {
		t.Helper()
		assertBatchRecycleBlock(t, world, editor, project.ID, input, recordID, code)
	}
	hiddenParent := create("parent", "存在不可见子任务", "")
	singleParent := create("parent", "存在只允许单项操作的子任务", "")
	hiddenChild := create("hidden", "不可见的子任务", hiddenParent.ID)
	singleChild := create("single-only", "只能单独处理的子任务", singleParent.ID)
	for _, child := range []struct {
		owner workitemmodel.Record
		item  workitemmodel.Record
		code  string
	}{{hiddenParent, hiddenChild, "record_not_found"}, {singleParent, singleChild, "record_action_forbidden"}} {
		input := batchRecycleInput(t, world, editor, project.ID, "delete", config.Revision, child.owner, child.item)
		previewWithPolicy(input, child.item.ID, child.code)
		previewWithPolicy(input, child.owner.ID, "record_lifecycle_topology_authority_required")
	}
	batchOnly := create("batch-only", "只给批量操作的工作项", "")
	previewWithPolicy(batchRecycleInput(t, world, editor, project.ID, "delete", config.Revision, batchOnly), batchOnly.ID, "record_action_forbidden")
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, batchOnly.ID, lifecycleFixtureRevision(t, world, admin, project.ID, batchOnly.ID)))
	batchOnly.Revision++
	previewWithPolicy(batchRecycleInput(t, world, editor, project.ID, "recover", config.Revision, batchOnly), batchOnly.ID, "record_not_found")
	// Independent single-record permissions alone cannot authorize batch recovery.
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, singleChild.ID, lifecycleFixtureRevision(t, world, admin, project.ID, singleChild.ID)))
	singleChild.Revision++
	previewWithPolicy(batchRecycleInput(t, world, editor, project.ID, "recover", config.Revision, singleChild), singleChild.ID, "record_not_found")

	grouped := create("grouped", "授权会撤回的工作项", "")
	setGroup := func(group *identitymodel.TenantPermissionGroup, active bool) {
		t.Helper()
		members := []string{}
		if active {
			members = append(members, editor.MemberID)
		}
		newGroup, err := world.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, group.ID, identitymodel.UpdateTenantPermissionGroupInput{
			Name: group.Name, Active: true, Revision: group.Revision, MemberIDs: members,
		})
		must(t, err)
		*group = newGroup
	}
	prepare := func(op string, record workitemmodel.Record) workitembiz.RecordBatchLifecycleInput {
		t.Helper()
		input := batchRecycleInput(t, world, editor, project.ID, op, config.Revision, record)
		preview, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, input)
		must(t, err)
		if !preview.CanApply || len(preview.PreviewHash) != 64 {
			t.Fatalf("all three active grants should authorize %s: %+v", op, preview)
		}
		input.PreviewHash, input.IdempotencyKey = preview.PreviewHash, "grouped-batch-"+op
		return input
	}
	deletion := batchRecycleInput(t, world, editor, project.ID, "delete", config.Revision, grouped)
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
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, grouped.ID,
		lifecycleFixtureRevision(t, world, admin, project.ID, grouped.ID)))
	recovery := prepare("recover", grouped)
	setGroup(&readGroup, false)
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, recovery)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, grouped.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	setGroup(&readGroup, true)
	back, err := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, recovery)
	must(t, err)
	assertBatchLifecycleRevisions(t, back.Items, grouped)
	setGroup(&recycleGroup, false)
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, recovery)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	setGroup(&recycleGroup, true)
	replayed, err := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, recovery)
	must(t, err)
	if !reflect.DeepEqual(replayed, back) {
		t.Fatalf("current group grants should permit replaying the original receipt: %+v", replayed)
	}
}
