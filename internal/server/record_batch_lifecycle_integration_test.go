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

func TestRecordBatchLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "批量归档与恢复的工序依赖", TemplateID: "software"})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "admin")
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, editor.TenantID, editor.MemberID))
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	parent, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "母工作项"}, "")
	must(t, err)
	pack, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, owner), project.ID, parent.ID, "requirement_delivery", planningbiz.ApplyTaskTemplateInput{})
	must(t, err)
	if len(pack.Items) != 2 || !slices.Equal(pack.Items[1].PredecessorIDs, []string{pack.Items[0].ID}) {
		t.Fatalf("fixture did not create dependent work items: %+v", pack.Items)
	}
	move := func(item workitemmodel.Record, status string) workitemmodel.Record {
		t.Helper()
		result, err := updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &status})
		must(t, err)
		return result
	}
	predecessor := move(move(pack.Items[0], "in_progress"), "done")
	successor := move(pack.Items[1], "in_progress")
	predecessor = move(predecessor, "in_progress")
	application := issueViewFixtureApp(t, world, installStatusAutomationApp(t, world, owner, project), nil)
	conditions := func(action string, records ...workitemmodel.Record) workitembiz.RecordBatchLifecycleInput {
		t.Helper()
		input := workitembiz.RecordBatchLifecycleInput{Action: action, ExpectedConfigRevision: config.Revision}
		for _, item := range records {
			input.Items = append(input.Items, workitemdata.WorkItemBatchItem{ID: item.ID, Revision: lifecycleFixtureRevision(t, world, editor, project.ID, item.ID)})
		}
		return input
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
	preview := func(input workitembiz.RecordBatchLifecycleInput, ordered ...string) workitembiz.RecordBatchLifecyclePreview {
		t.Helper()
		before := counts()
		result, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, input)
		must(t, err)
		if !result.CanApply || len(result.PreviewHash) != 64 || result.Action != input.Action || result.ConfigRevision != input.ExpectedConfigRevision ||
			len(result.Items) != len(input.Items) || !slices.Equal(result.ExecutionOrder, ordered) || before != counts() {
			t.Fatalf("unexpected or mutating preview: %+v", result)
		}
		for _, item := range result.Items {
			if !item.Allowed || item.WillChange != slices.Contains(ordered, item.ID) || item.Code != "" {
				t.Fatalf("preview incorrectly classified a selected row: %+v", item)
			}
		}
		return result
	}
	archive := conditions("archive", parent, predecessor, successor)
	archivalOrder := []string{successor.ID, predecessor.ID, parent.ID}
	confirmation := preview(archive, archivalOrder...)
	archive.PreviewHash = confirmation.PreviewHash
	archive.IdempotencyKey = "archive-plan"
	_, err = world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, application), project.ID, archive)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, application), project.ID, archive)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, owner), project.ID, archive)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	ownerArchive := archive
	ownerArchive.Items = slices.Clone(archive.Items)
	for index, item := range ownerArchive.Items {
		ownerArchive.Items[index].Revision = lifecycleFixtureRevision(t, world, owner, project.ID, item.ID)
	}
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, owner), project.ID, ownerArchive)
	requireDomainError(t, err, http.StatusConflict, "invalid_record_batch_lifecycle_preview")
	wrong := archive
	wrong.PreviewHash = strings.Repeat("0", 64)
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, wrong)
	requireDomainError(t, err, http.StatusConflict, "invalid_record_batch_lifecycle_preview")

	config.Modules = append(config.Modules, configmodel.Module{ID: "archive-test", TypeID: "task", Name: "归档测试"})
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, owner), project.ID, projectContent(config))
	must(t, err)
	_, err = world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, archive)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, archive)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	archive = conditions("archive", parent, predecessor, successor)
	archive.PreviewHash = preview(archive, archivalOrder...).PreviewHash
	title := "预检后的变更"
	successor, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, successor.ID, workitemtx.UpdateRecordTxInput{Revision: successor.Revision, Title: &title})
	must(t, err)
	stale, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, archive)
	must(t, err)
	if stale.CanApply || stale.PreviewHash != "" || !slices.ContainsFunc(stale.Items, func(item workitemdata.RecordBatchLifecyclePreviewItem) bool {
		return item.ID == successor.ID && !item.Allowed && item.Code == "stale_revision"
	}) {
		t.Fatalf("stale selected row was not identified by preview: %+v", stale)
	}
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, archive)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	archive = conditions("archive", parent, predecessor, successor)
	archive.PreviewHash = preview(archive, archivalOrder...).PreviewHash
	archive.IdempotencyKey = "archive-plan"

	beforeFailure := counts()
	// The predecessor is the second archive command after dependency ordering.
	_, err = db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE event_outbox ADD CONSTRAINT test_fail_batch_archive_second
		CHECK (event_type <> 'work_item.archived' OR (payload #>> '{resource,id}') <> '%s') NOT VALID`, predecessor.ID))
	must(t, err)
	_, fault := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, archive)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_fail_batch_archive_second`)
	must(t, err)
	if fault == nil || counts() != beforeFailure {
		t.Fatalf("second archive outbox failure committed an event or receipt: error=%v before=%v after=%v", fault, beforeFailure, counts())
	}
	for _, item := range []workitemmodel.Record{parent, predecessor, successor} {
		actual, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID)
		must(t, err)
		if actual.Revision != item.Revision || actual.ArchivedAt != nil || actual.Status != item.Status {
			t.Fatalf("one of the failed batch rows was partially committed: %+v", actual)
		}
	}
	archived, err := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, archive)
	must(t, err)
	if archived.Action != "archive" || archived.ConfigRevision != config.Revision {
		t.Fatalf("archive receipt missing project definition guard: %+v", archived)
	}
	assertBatchLifecycleRevisions(t, archived.Items, parent, predecessor, successor)
	assertEvents := func(eventType string, ordered ...string) {
		t.Helper()
		var ids string
		var attributed int
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE(string_agg(a.resource_id, ',' ORDER BY e.position),''),
			count(*) FILTER (WHERE a.actor_member_id=$4 AND e.customer_visible AND e.customer_payload #>> '{actor,kind}'='member')
			FROM event_outbox e JOIN audit_events a ON (a.tenant_id,a.project_id,a.id)=(e.tenant_id,e.project_id,e.event_id)
			WHERE (a.tenant_id,a.project_id,e.event_type)=($1,$2,$3)`, owner.TenantID, project.ID, eventType, editor.MemberID).
			Scan(&ids, &attributed))
		if ids != strings.Join(ordered, ",") || attributed != len(ordered) {
			t.Fatalf("unexpected lifecycle event order or member attribution for %s: ids=%s attributed=%d", eventType, ids, attributed)
		}
	}
	assertEvents("work_item.archived", archivalOrder...)
	beforeReplay := counts()
	replayed, err := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, archive)
	must(t, err)
	if !reflect.DeepEqual(archived, replayed) || beforeReplay != counts() {
		t.Fatalf("archive replay modified history: first=%+v replay=%+v", archived, replayed)
	}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, archive)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, archive)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "admin")
	must(t, err)

	page, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 3 {
		t.Fatalf("batch archive did not archive all selected rows: %+v", page)
	}
	lifecycleRows := make(map[string]workitemmodel.Record, len(page.Items))
	archivedRows := make([]workitemmodel.Record, 0, len(page.Items))
	for _, item := range page.Items {
		lifecycleRows[item.ID] = item.Record
		archivedRows = append(archivedRows, item.Record)
		if item.ArchivedAt == nil {
			t.Fatalf("archived list returned an active item: %+v", item)
		}
	}
	noOp := conditions("archive", archivedRows...)
	noOp.PreviewHash = preview(noOp).PreviewHash
	beforeNoOp := counts()
	unchanged, err := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, noOp)
	must(t, err)
	if beforeNoOp != counts() || !sameBatchLifecycleItems(unchanged.Items, noOp.Items) {
		t.Fatalf("no-op archive changed events or revisions: %+v", unchanged)
	}
	restore := conditions("restore", lifecycleRows[successor.ID], lifecycleRows[predecessor.ID], lifecycleRows[parent.ID])
	restoreOrder := []string{parent.ID, predecessor.ID, successor.ID}
	restore.PreviewHash = preview(restore, restoreOrder...).PreviewHash
	restore.IdempotencyKey = archive.IdempotencyKey
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, restore)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	restore.IdempotencyKey = "restore-plan"
	restored, err := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, restore)
	must(t, err)
	assertBatchLifecycleRevisions(t, restored.Items, archivedRows...)
	assertEvents("work_item.restored", restoreOrder...)
	for _, item := range []workitemmodel.Record{parent, predecessor, successor} {
		result, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID)
		must(t, err)
		if result.ArchivedAt != nil || result.Status != item.Status || !slices.Equal(result.PredecessorIDs, item.PredecessorIDs) || result.OwnerID != item.OwnerID {
			t.Fatalf("batch lifecycle changed work item status, ownership or dependencies: %+v", result)
		}
	}
}

func TestRecordBatchLifecyclePoliciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "批量生命周期的逐项权限")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), space.ID, editor.MemberID, "member")
	must(t, err)
	group, err := world.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), space.ID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "可以批量归档", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "parent", Key: "parent", Name: "母工作项"},
			{ID: "hidden", Key: "hidden", Name: "仅参与人子任务", IsTask: true, Visibility: "participants"},
			{ID: "restricted-child", Key: "restricted-child", Name: "仅创建人归档子任务", IsTask: true,
				ActionPolicy: &configmodel.WorkItemActionPolicy{Archive: &configmodel.WorkItemActionRule{Creator: true}}},
			{ID: "restricted-restore", Key: "restricted-restore", Name: "仅创建人恢复", ActionPolicy: &configmodel.WorkItemActionPolicy{
				Restore: &configmodel.WorkItemActionRule{Creator: true},
			}},
			{ID: "single-only", Key: "single-only", Name: "仅可单条归档", ActionPolicy: &configmodel.WorkItemActionPolicy{
				BatchUpdate: &configmodel.WorkItemActionRule{Creator: true},
			}},
			{ID: "group-restore", Key: "group-restore", Name: "按组批量恢复", ActionPolicy: &configmodel.WorkItemActionPolicy{
				BatchUpdate: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}},
				Restore:     &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}},
			}},
			{ID: "audience-anchor", Key: "audience-anchor", Name: "授予关联可见性的工作项"},
			{ID: "dependent-audience", Key: "dependent-audience", Name: "只经有效关联可见的工作项", VisibilityRules: []configmodel.WorkItemVisibilityRule{{
				ID: "related-only", Name: "仅关联项参与人可见", Match: "always",
				RelatedParticipants: []configmodel.WorkItemRelatedParticipant{{RelationID: "audience", Direction: "reverse"}},
			}}},
		},
		Relations: []configmodel.Relation{{ID: "audience", Name: "从属记录", ReverseName: "授权记录", SourceTypeID: "audience-anchor", TargetTypeID: "dependent-audience"}},
	}
	release := publishAPITestTemplate(t, world, owner, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "批量生命周期权限验收", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	create := func(typeID, title, ownerID string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title, OwnerID: ownerID}, "")
		must(t, err)
		return record
	}
	input := func(action string, workItems ...workitemmodel.Record) workitembiz.RecordBatchLifecycleInput {
		t.Helper()
		result := workitembiz.RecordBatchLifecycleInput{Action: action, ExpectedConfigRevision: config.Revision}
		for _, item := range workItems {
			result.Items = append(result.Items, workitemdata.WorkItemBatchItem{ID: item.ID, Revision: lifecycleFixtureRevision(t, world, editor, project.ID, item.ID)})
		}
		return result
	}
	assertBlocked := func(batch workitembiz.RecordBatchLifecycleInput, want map[string]string) {
		t.Helper()
		preview, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, batch)
		must(t, err)
		if preview.CanApply || preview.PreviewHash != "" || len(preview.ExecutionOrder) != 0 || len(preview.Items) != len(want) {
			t.Fatalf("unauthorized or blocked rows produced an executable plan: %+v", preview)
		}
		for _, item := range preview.Items {
			if item.Allowed || item.WillChange || want[item.ID] != item.Code {
				t.Fatalf("unexpected per-row policy or dependency result: %+v", item)
			}
		}
	}
	parent := create("parent", "有不可见子任务的父项", "")
	const actionDenied = "record_action_forbidden"
	assertBlocked(input("archive", parent), map[string]string{parent.ID: actionDenied})
	hidden := create("hidden", "隐藏的活动子任务", parent.ID)
	assertBlocked(input("archive", parent, hidden), map[string]string{parent.ID: actionDenied, hidden.ID: "record_not_found"})
	visibleParent := create("parent", "可见但受权限限制的子任务父项", "")
	restrictedChild := create("restricted-child", "编辑员可查看但不可归档", visibleParent.ID)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, restrictedChild.ID)
	must(t, err)
	assertBlocked(input("archive", visibleParent, restrictedChild), map[string]string{
		visibleParent.ID: actionDenied, restrictedChild.ID: "record_action_forbidden",
	})
	var archiveWrites int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,'work_item.archived')`,
		owner.TenantID, project.ID).Scan(&archiveWrites))
	if archiveWrites != 0 {
		t.Fatalf("a partially authorized batch archived a row: %d", archiveWrites)
	}

	row := create("restricted-restore", "可归档但不可恢复", "")
	assertBlocked(input("archive", row), map[string]string{row.ID: actionDenied})
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, row.ID, lifecycleFixtureRevision(t, world, owner, project.ID, row.ID), true)
	must(t, err)
	assertBlocked(input("restore", row), map[string]string{row.ID: "record_action_forbidden"})

	single := create("single-only", "批量规则独立于单条归档", "")
	assertBlocked(input("archive", single), map[string]string{single.ID: "record_action_forbidden"})
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), project.ID, single.ID, lifecycleFixtureRevision(t, world, editor, project.ID, single.ID), true)
	requireDomainError(t, err, http.StatusForbidden, actionDenied)

	groupRow := create("group-restore", "使用当前权限组恢复", "")
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, groupRow.ID, lifecycleFixtureRevision(t, world, owner, project.ID, groupRow.ID), true)
	must(t, err)
	groupBatch := input("restore", groupRow)
	groupPreview, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, groupBatch)
	must(t, err)
	if !groupPreview.CanApply || !slices.Equal(groupPreview.ExecutionOrder, []string{groupRow.ID}) {
		t.Fatalf("read-only preview could not evaluate group-based restore permissions: %+v", groupPreview)
	}
	groupBatch.PreviewHash = groupPreview.PreviewHash
	groupBatch.IdempotencyKey = "restore-by-group"
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, groupBatch)
	must(t, err)
	_, err = world.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), space.ID, group.ID, identitymodel.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, groupBatch)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")

	anchor, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "audience-anchor", Title: "编辑员参与的授权工作项", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	related := create("dependent-audience", "归档后随关联失去可见性的工作项", "")
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, related.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateLinkInput{RelationID: "audience", SourceID: anchor.ID, TargetID: related.ID})
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, related.ID)
	must(t, err)
	assertBlocked(input("archive", anchor, related), map[string]string{anchor.ID: actionDenied, related.ID: actionDenied})
	audienceBatch := workitembiz.RecordBatchLifecycleInput{Action: "archive", ExpectedConfigRevision: config.Revision}
	for _, row := range []workitemmodel.Record{anchor, related} {
		audienceBatch.Items = append(audienceBatch.Items, workitemdata.WorkItemBatchItem{
			ID: row.ID, Revision: lifecycleFixtureRevision(t, world, owner, project.ID, row.ID),
		})
	}
	audiencePreview, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, owner), project.ID, audienceBatch)
	must(t, err)
	if !audiencePreview.CanApply || len(audiencePreview.ExecutionOrder) != 2 {
		t.Fatalf("complete project authority should admit both items: %+v", audiencePreview)
	}
	audienceBatch.PreviewHash = audiencePreview.PreviewHash
	audienceResult, err := world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, owner), project.ID, audienceBatch)
	must(t, err)
	assertBatchLifecycleRevisions(t, audienceResult.Items, anchor, related)
	archiveIDs := func(actor testworld.Actor) map[string]bool {
		t.Helper()
		page, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		ids := make(map[string]bool, len(page.Items))
		for _, item := range page.Items {
			ids[item.ID] = true
		}
		return ids
	}
	editorArchive, ownerArchive := archiveIDs(editor), archiveIDs(owner)
	if !editorArchive[anchor.ID] || editorArchive[related.ID] || !ownerArchive[anchor.ID] || !ownerArchive[related.ID] {
		t.Fatalf("archive did not contract the former related audience: editor=%v owner=%v", editorArchive, ownerArchive)
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), project.ID, related.ID, lifecycleFixtureRevision(t, world, editor, project.ID, related.ID), false)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}

func assertBatchLifecycleRevisions(t *testing.T, actual []workitemdata.WorkItemBatchItem, previous ...workitemmodel.Record) {
	t.Helper()
	want := make(map[string]bool, len(previous))
	for _, row := range previous {
		want[row.ID] = true
	}
	for _, item := range actual {
		if !want[item.ID] || !item.Revision.Valid() {
			t.Fatalf("batch outcome contains an unexpected work item or revision: %+v", item)
		}
		delete(want, item.ID)
	}
	if len(want) != 0 {
		t.Fatalf("batch outcomes omitted one or more work items: %+v", want)
	}
}

func sameBatchLifecycleItems(first, second []workitemdata.WorkItemBatchItem) bool {
	if len(first) != len(second) {
		return false
	}
	want := make(map[workitemdata.WorkItemBatchItem]bool, len(second))
	for _, item := range second {
		want[item] = true
	}
	for _, item := range first {
		if !want[item] {
			return false
		}
		delete(want, item)
	}
	return true
}
