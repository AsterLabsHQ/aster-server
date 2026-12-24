package server_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

const (
	lifecycleBlockedCode    = "record_lifecycle_blocked"
	lifecycleBlockedMessage = "该事项仍被其他内容引用，请联系管理员处理"
)

func requireLifecycleBlocked(t *testing.T, err error) {
	t.Helper()
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Status != http.StatusConflict || domain.Code != lifecycleBlockedCode || domain.Message != lifecycleBlockedMessage {
		t.Fatalf("expected 409 %s (%s), got %v", lifecycleBlockedCode, lifecycleBlockedMessage, err)
	}
}

func TestWorkItemLifecycleTopologyNoninterferenceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	otherEditor := testworld.Actor{TenantID: owner.TenantID, MemberID: "fang"}
	projectAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	var projectAdminIsTenantAdmin bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins WHERE tenant_id = $1 AND member_id = $2)`,
		owner.TenantID, projectAdmin.MemberID).Scan(&projectAdminIsTenantAdmin))
	if projectAdminIsTenantAdmin {
		t.Fatal("fixture requires a direct project administrator without tenant administration")
	}

	spaceA, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "生命周期权限空间")
	must(t, err)
	spaceB, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "外部隔离空间")
	must(t, err)
	editorsRule := &configmodel.WorkItemActionRule{ProjectEditors: true}
	creatorRule := &configmodel.WorkItemActionRule{Creator: true}
	definition := projectfixture.SampleDefinition()
	definition.Revision = 1
	definition.Workflows[0].Statuses[1].ArchiveOnEnter = true
	// Type "bug" has no ActionPolicy: only direct project administrators may archive, unarchive, delete, or restore.
	definition.Types[0].ActionPolicy = nil
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{
			ID: "delegated", Key: "delegated", Name: "策略授权项",
			WorkflowIDs: []string{"regular"}, DefaultWorkflowID: "regular",
			ActionPolicy: &configmodel.WorkItemActionPolicy{
				Archive: editorsRule, Restore: editorsRule, Delete: editorsRule, Recover: editorsRule,
			},
		},
		configmodel.ProjectWorkItemType{
			ID: "partial-policy", Key: "partial-policy", Name: "部分策略项",
			WorkflowIDs: []string{"regular"}, DefaultWorkflowID: "regular",
			ActionPolicy: &configmodel.WorkItemActionPolicy{
				Archive: editorsRule, Restore: editorsRule, Delete: creatorRule, Recover: creatorRule,
			},
		},
		configmodel.ProjectWorkItemType{
			ID: "open-step", Key: "open-step", Name: "公开工序", IsTask: true,
			WorkflowIDs: []string{"regular"}, DefaultWorkflowID: "regular",
			ActionPolicy: &configmodel.WorkItemActionPolicy{
				Archive: editorsRule, Restore: editorsRule, Delete: editorsRule, Recover: editorsRule,
			},
		},
		configmodel.ProjectWorkItemType{
			ID: "private-step", Key: "private-step", Name: "私密工序", IsTask: true, Visibility: "participants",
		},
		configmodel.ProjectWorkItemType{
			ID: "private-parent", Key: "private-parent", Name: "私密母项", Visibility: "participants",
		},
	)
	releaseA := publishAPITestTemplate(t, world, owner, spaceA.ID, definition)
	projectA, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "项目A", SpaceID: spaceA.ID}, releaseA)
	must(t, err)
	releaseB := publishAPITestTemplate(t, world, owner, spaceB.ID, definition)
	projectB, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "外部项目B", SpaceID: spaceB.ID}, releaseB)
	must(t, err)
	for _, member := range []struct {
		actor testworld.Actor
		role  string
	}{{projectAdmin, "admin"}, {editor, "editor"}, {otherEditor, "editor"}, {viewer, "viewer"}} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), projectA.ID, member.actor.MemberID, member.role)
		must(t, err)
	}
	configA, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), projectA.ID)
	must(t, err)

	// 1. Direct project administrator without tenant admin can archive, unarchive, delete, restore, and archive on enter.
	adminItem, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "无策略默认管理员项"}, "")
	must(t, err)
	// Editor without type policy is denied archive, unarchive, delete, restore, and archive-on-enter.
	editorRev := lifecycleFixtureRevision(t, world, editor, projectA.ID, adminItem.ID)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), projectA.ID, adminItem.ID, editorRev, true)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), projectA.ID, adminItem.ID, editorRev, false)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), projectA.ID, adminItem.ID, editorRev),
		http.StatusForbidden, "record_action_forbidden")
	closed := "closed"
	_, err = world.WorkItems.UpdateWorkItem(ctx, workItemActorForAPITest(t, editor), projectA.ID, adminItem.ID, workitembiz.UpdateWorkItemInput{
		Revision: editorRev, Status: &closed,
	})
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")

	archivedByAdmin, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, projectAdmin), projectA.ID, adminItem.ID,
		lifecycleFixtureRevision(t, world, projectAdmin, projectA.ID, adminItem.ID), true)
	must(t, err)
	if archivedByAdmin.ArchivedAt == nil {
		t.Fatalf("project admin without tenant admin could not archive: %+v", archivedByAdmin)
	}
	unarchivedByAdmin, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, projectAdmin), projectA.ID, adminItem.ID,
		lifecycleFixtureRevision(t, world, projectAdmin, projectA.ID, adminItem.ID), false)
	must(t, err)
	if unarchivedByAdmin.ArchivedAt != nil {
		t.Fatalf("project admin without tenant admin could not unarchive: %+v", unarchivedByAdmin)
	}
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, projectAdmin), projectA.ID, adminItem.ID,
		lifecycleFixtureRevision(t, world, projectAdmin, projectA.ID, adminItem.ID)))
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), projectA.ID, adminItem.ID,
		recycleFixtureRevision(t, world, projectAdmin, projectA.ID, adminItem.ID))
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	recoveredByAdmin, err := world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, projectAdmin), projectA.ID, adminItem.ID,
		recycleFixtureRevision(t, world, projectAdmin, projectA.ID, adminItem.ID))
	must(t, err)
	if !recoveredByAdmin.Revision.Valid() {
		t.Fatalf("project admin without tenant admin could not restore from recycle bin: %+v", recoveredByAdmin)
	}
	// Archive on enter for project admin without tenant admin.
	entered, err := world.WorkItems.UpdateWorkItem(ctx, workItemActorForAPITest(t, projectAdmin), projectA.ID, adminItem.ID, workitembiz.UpdateWorkItemInput{
		Revision: lifecycleFixtureRevision(t, world, projectAdmin, projectA.ID, adminItem.ID), Status: &closed,
	})
	must(t, err)
	if entered.Status != closed || entered.ArchivedAt == nil {
		t.Fatalf("project admin without tenant admin could not archive on status entry: %+v", entered)
	}

	// 2. Type ActionPolicy is respected: creator-only allows creator editor and denies other editor.
	partialItem, err := createAPITestRecord(t, world.WorkItems, ctx, editor, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "partial-policy", Title: "策略测试项"}, "")
	must(t, err)
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, otherEditor), projectA.ID, partialItem.ID,
		lifecycleFixtureRevision(t, world, otherEditor, projectA.ID, partialItem.ID)), http.StatusForbidden, "record_action_forbidden")
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), projectA.ID, partialItem.ID,
		lifecycleFixtureRevision(t, world, editor, projectA.ID, partialItem.ID)))
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, otherEditor), projectA.ID, partialItem.ID,
		recycleFixtureRevision(t, world, editor, projectA.ID, partialItem.ID))
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), projectA.ID, partialItem.ID,
		recycleFixtureRevision(t, world, editor, projectA.ID, partialItem.ID))
	must(t, err)

	// 3. Capabilities per role on RecordDetailForm (omitted for apps and create form) and RecordCapabilities.
	application := issueViewFixtureApp(t, world, installStatusAutomationApp(t, world, owner, projectA), nil)
	assertDetailCaps := func(actor testworld.Actor, recordID string, want *workitemmodel.RecordLifecycleCapabilities) {
		t.Helper()
		form, err := world.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, actor), projectA.ID, recordID)
		must(t, err)
		if !reflect.DeepEqual(form.Capabilities, want) {
			t.Fatalf("detail form capabilities for %s on %s = %+v, want %+v", actor.MemberID, recordID, form.Capabilities, want)
		}
		raw, err := json.Marshal(form)
		must(t, err)
		if want == nil && strings.Contains(string(raw), `"capabilities"`) {
			t.Fatalf("expected capabilities to be omitted in JSON: %s", raw)
		}
		if want != nil && !strings.Contains(string(raw), `"capabilities"`) {
			t.Fatalf("expected capabilities in JSON: %s", raw)
		}
	}
	assertCreateFormOmitsCaps := func(actor testworld.Actor, typeID string) {
		t.Helper()
		form, err := world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, actor), projectA.ID, typeID)
		must(t, err)
		raw, err := json.Marshal(form)
		must(t, err)
		if form.Capabilities != nil || strings.Contains(string(raw), `"capabilities"`) {
			t.Fatalf("create form exposed capabilities: %s", raw)
		}
	}
	allTrue := &workitemmodel.RecordLifecycleCapabilities{CanArchive: true, CanUnarchive: true, CanDelete: true, CanRestore: true}
	allFalse := &workitemmodel.RecordLifecycleCapabilities{}
	archiveOnly := &workitemmodel.RecordLifecycleCapabilities{CanArchive: true, CanUnarchive: true}
	activeAdminItem, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "能力展示项"}, "")
	must(t, err)
	assertDetailCaps(projectAdmin, activeAdminItem.ID, allTrue)
	assertDetailCaps(editor, activeAdminItem.ID, allFalse)
	assertDetailCaps(viewer, activeAdminItem.ID, allFalse)
	assertDetailCaps(application, activeAdminItem.ID, nil)
	assertDetailCaps(editor, partialItem.ID, allTrue)
	assertDetailCaps(otherEditor, partialItem.ID, archiveOnly)
	assertDetailCaps(viewer, partialItem.ID, allFalse)
	assertCreateFormOmitsCaps(projectAdmin, "bug")
	assertCreateFormOmitsCaps(editor, "partial-policy")

	assertRecordCaps := func(actor testworld.Actor, recordID string, wantArchive, wantDelete bool) {
		t.Helper()
		caps, err := world.WorkItems.RecordCapabilities(ctx, workItemActorForAPITest(t, actor), projectA.ID, []string{recordID})
		must(t, err)
		if len(caps.Items) != 1 || slices.Contains(caps.Items[0].Actions, workitemmodel.RecordCapabilityArchive) != wantArchive ||
			slices.Contains(caps.Items[0].Actions, workitemmodel.RecordCapabilityDelete) != wantDelete {
			t.Fatalf("RecordCapabilities for %s on %s = %+v, want archive=%t delete=%t", actor.MemberID, recordID, caps.Items, wantArchive, wantDelete)
		}
	}
	assertRecordCaps(projectAdmin, activeAdminItem.ID, true, true)
	assertRecordCaps(editor, activeAdminItem.ID, false, false)
	assertRecordCaps(editor, partialItem.ID, true, true)
	assertRecordCaps(otherEditor, partialItem.ID, true, false)
	assertRecordCaps(viewer, partialItem.ID, false, false)

	// 4. Hidden vs visible blockers:
	// - hiddenSameProject: "delegated" item in projectA with a hidden "private-step" child.
	// - hiddenCrossProjectPlan: "open-step" task in projectA with a hidden cross_project_plan_dependencies to projectB.
	// - hiddenCrossSpaceLink: "delegated" item in projectA with a hidden cross_space_record_links to projectB.
	// - visibleBlockerItem: "delegated" item in projectA with a visible "open-step" child.
	hiddenSameProject, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "delegated", Title: "含隐藏子项"}, "")
	must(t, err)
	privateChild, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "private-step", OwnerID: hiddenSameProject.ID, Title: "仅管理员可见的子项"}, "")
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), projectA.ID, privateChild.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	planParentA, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "delegated", Title: "计划母项A"}, "")
	must(t, err)
	hiddenCrossProjectPlan, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "open-step", OwnerID: planParentA.ID, Title: "含跨项目计划依赖"}, "")
	must(t, err)
	planParentB, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectB.ID, workitemmodel.CreateWorkItemInput{TypeID: "delegated", Title: "外部母项B"}, "")
	must(t, err)
	peerTaskB, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectB.ID, workitemmodel.CreateWorkItemInput{TypeID: "open-step", OwnerID: planParentB.ID, Title: "外部前置工序B"}, "")
	must(t, err)
	_, err = world.Planning.UpdateCrossProjectPlanDependency(ctx, planningActorForAPITest(t, owner), projectA.ID, planParentA.ID, planningmodel.UpdateCrossProjectPlanDependencyInput{
		TargetID: "record:" + hiddenCrossProjectPlan.ID,
		Revision: notificationPlanActivityRevision(t, world, owner, projectA.ID, planParentA.ID, "record:"+hiddenCrossProjectPlan.ID),
		Kind:     "finish_to_finish",
		Predecessor: planningmodel.CrossProjectPlanEndpoint{
			ProjectID: projectB.ID, RootRecordID: planParentB.ID, ActivityID: "record:" + peerTaskB.ID,
		},
	})
	must(t, err)

	hiddenCrossSpaceLink, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "delegated", Title: "含跨空间关联"}, "")
	must(t, err)
	peerLinkB, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectB.ID, workitemmodel.CreateWorkItemInput{TypeID: "delegated", Title: "外部关联项B"}, "")
	must(t, err)
	relation, err := world.CrossSpace.CreateCrossSpaceRelation(ctx, notificationCrossSpaceActor(owner), spaceA.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "跨空间下游", ReverseName: "跨空间上游",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: spaceA.ID, ProjectID: projectA.ID, TypeID: "delegated", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: spaceB.ID, ProjectID: projectB.ID, TypeID: "delegated", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = world.CrossSpace.AcceptCrossSpaceRelation(ctx, notificationCrossSpaceActor(owner), spaceB.ID, relation.ID, relation.Revision)
	must(t, err)
	_, err = world.CrossSpace.CreateCrossSpaceRecordLink(ctx, notificationCrossSpaceActor(owner), projectA.ID, hiddenCrossSpaceLink.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: projectB.ID, TargetRecordID: peerLinkB.ID,
	})
	must(t, err)

	visibleBlockerItem, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "delegated", Title: "含可见子项"}, "")
	must(t, err)
	_, err = createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "open-step", OwnerID: visibleBlockerItem.ID, Title: "可见子工序"}, "")
	must(t, err)

	// Capture Project B state to confirm no denied operation modifies Project B.
	projectBCounts := func() [5]int {
		t.Helper()
		var out [5]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE tenant_id = $1 AND project_id = $2 AND deleted_at IS NULL AND archived_at IS NULL),
			(SELECT count(*) FROM cross_project_plan_dependencies WHERE tenant_id = $1),
			(SELECT count(*) FROM cross_space_record_links WHERE tenant_id = $1),
			(SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2)`,
			owner.TenantID, projectB.ID).Scan(&out[0], &out[1], &out[2], &out[3], &out[4]))
		return out
	}
	beforeB := projectBCounts()

	// Visible blockers keep their specific codes and messages.
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), projectA.ID, visibleBlockerItem.ID,
		lifecycleFixtureRevision(t, world, editor, projectA.ID, visibleBlockerItem.ID), true)
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), projectA.ID, visibleBlockerItem.ID,
		lifecycleFixtureRevision(t, world, editor, projectA.ID, visibleBlockerItem.ID)), http.StatusConflict, "record_delete_blocked")
	// Project admin sees the same-project private child as a visible blocker.
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, projectAdmin), projectA.ID, hiddenSameProject.ID,
		lifecycleFixtureRevision(t, world, projectAdmin, projectA.ID, hiddenSameProject.ID), true)
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, projectAdmin), projectA.ID, hiddenSameProject.ID,
		lifecycleFixtureRevision(t, world, projectAdmin, projectA.ID, hiddenSameProject.ID)), http.StatusConflict, "record_delete_blocked")
	// Owner (admin in both projects) sees the cross-project plan dependency as a visible blocker.
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), projectA.ID, hiddenCrossProjectPlan.ID,
		lifecycleFixtureRevision(t, world, owner, projectA.ID, hiddenCrossProjectPlan.ID), true)
	requireDomainError(t, err, http.StatusConflict, "record_has_plan_activity_dependencies")

	// Capabilities remain policy-only even when a hidden blocker exists.
	assertDetailCaps(projectAdmin, hiddenCrossProjectPlan.ID, allTrue)
	assertDetailCaps(editor, hiddenSameProject.ID, allTrue)

	// Helper capturing normalized responses across archive, archive-on-enter, targets, batch previews, and background batches.
	type archiveSurface struct {
		directErr         string
		archiveOnEnterErr string
		target            workitembiz.RecordTransitionTarget
		batchTransition   workitemmodel.RecordBatchUpdatePreviewItem
		batchLifecycle    workitemmodel.RecordBatchLifecyclePreviewItem
		batchJobRejection workitembiz.RecordBatchRejection
	}
	observeArchive := func(actor testworld.Actor, recordID string) archiveSurface {
		t.Helper()
		rev := lifecycleFixtureRevision(t, world, actor, projectA.ID, recordID)
		_, directErr := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), projectA.ID, recordID, rev, true)
		requireLifecycleBlocked(t, directErr)

		_, enterErr := world.WorkItems.UpdateWorkItem(ctx, workItemActorForAPITest(t, actor), projectA.ID, recordID, workitembiz.UpdateWorkItemInput{
			Revision: rev, Status: &closed,
		})
		requireLifecycleBlocked(t, enterErr)

		targets, err := world.WorkItems.RecordTransitionTargets(ctx, workItemActorForAPITest(t, actor), projectA.ID, []string{recordID})
		must(t, err)
		if len(targets.Items) != 1 || len(targets.Items[0].Targets) != 1 {
			t.Fatalf("unexpected transition targets: %+v", targets)
		}
		target := targets.Items[0].Targets[0]
		if target.Allowed || !target.WillArchive || target.Code != lifecycleBlockedCode || target.Message != lifecycleBlockedMessage {
			t.Fatalf("transition target leaked hidden blocker: %+v", target)
		}

		btPreview, err := world.WorkItems.PreviewRecordBatchTransition(ctx, workItemActorForAPITest(t, actor), projectA.ID, workitembiz.RecordBatchTransitionInput{
			ExpectedConfigRevision: configA.Revision,
			Items:                  []workitemdata.RecordBatchTransitionItem{{ID: recordID, Revision: rev, Status: closed}},
		})
		must(t, err)
		if btPreview.CanApply || btPreview.PreviewHash != "" || len(btPreview.Items) != 1 ||
			btPreview.Items[0].Allowed || btPreview.Items[0].WillArchive ||
			btPreview.Items[0].Code != lifecycleBlockedCode || btPreview.Items[0].Message != lifecycleBlockedMessage {
			t.Fatalf("batch transition preview leaked hidden blocker: %+v", btPreview)
		}
		btItem := btPreview.Items[0]
		btItem.ID = ""

		blPreview, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, actor), projectA.ID, workitembiz.RecordBatchLifecycleInput{
			Action: "archive", ExpectedConfigRevision: configA.Revision,
			Items: []workitemdata.WorkItemBatchItem{{ID: recordID, Revision: rev}},
		})
		must(t, err)
		if blPreview.CanApply || blPreview.PreviewHash != "" || len(blPreview.ExecutionOrder) != 0 || len(blPreview.Items) != 1 ||
			blPreview.Items[0].Allowed || blPreview.Items[0].WillChange ||
			blPreview.Items[0].Code != lifecycleBlockedCode || blPreview.Items[0].Message != lifecycleBlockedMessage {
			t.Fatalf("batch archive preview leaked hidden blocker: %+v", blPreview)
		}
		blItem := blPreview.Items[0]
		blItem.ID = ""

		batch, err := world.WorkItems.CreateRecordBatch(ctx, workItemActorForAPITest(t, actor), projectA.ID, workitembiz.RecordBatchInput{
			Action: workitemmodel.RecordBatchArchive, ExpectedConfigRevision: configA.Revision,
			Items: []workitemmodel.WorkItemBatchItem{{ID: recordID, Revision: rev}},
		})
		must(t, err)
		worked, err := world.WorkItems.RunNextRecordBatch(ctx)
		must(t, err)
		if !worked {
			t.Fatal("expected queued archive batch to run")
		}
		rejList, err := world.WorkItems.RecordBatchRejections(ctx, workItemActorForAPITest(t, actor), projectA.ID, batch.ID)
		must(t, err)
		if len(rejList.Items) != 1 || rejList.Items[0].Code != lifecycleBlockedCode || rejList.Items[0].Message != lifecycleBlockedMessage {
			t.Fatalf("background archive batch leaked hidden blocker: %+v", rejList)
		}
		rej := rejList.Items[0]
		rej.ID = ""

		return archiveSurface{
			directErr:         directErr.Error(),
			archiveOnEnterErr: enterErr.Error(),
			target:            target,
			batchTransition:   btItem,
			batchLifecycle:    blItem,
			batchJobRejection: rej,
		}
	}

	// Editor sees identical responses for hidden same-project child vs hidden cross-project plan dependency.
	editorHiddenChildArchive := observeArchive(editor, hiddenSameProject.ID)
	editorHiddenCrossPlanArchive := observeArchive(editor, hiddenCrossProjectPlan.ID)
	if !reflect.DeepEqual(editorHiddenChildArchive, editorHiddenCrossPlanArchive) {
		t.Fatalf("different hidden blockers produced distinguishable archive responses:\nchild=%+v\ncrossPlan=%+v",
			editorHiddenChildArchive, editorHiddenCrossPlanArchive)
	}
	// Direct project admin (not in project B) sees the same general error for hidden cross-project plan dependency.
	adminHiddenCrossPlanArchive := observeArchive(projectAdmin, hiddenCrossProjectPlan.ID)
	if !reflect.DeepEqual(adminHiddenCrossPlanArchive, editorHiddenCrossPlanArchive) {
		t.Fatalf("project admin and editor received different hidden archive responses:\nadmin=%+v\neditor=%+v",
			adminHiddenCrossPlanArchive, editorHiddenCrossPlanArchive)
	}

	type deleteSurface struct {
		directErr         string
		batchLifecycle    workitemmodel.RecordBatchLifecyclePreviewItem
		batchJobRejection workitembiz.RecordBatchRejection
	}
	observeDelete := func(actor testworld.Actor, recordID string) deleteSurface {
		t.Helper()
		rev := lifecycleFixtureRevision(t, world, actor, projectA.ID, recordID)
		directErr := world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, actor), projectA.ID, recordID, rev)
		requireLifecycleBlocked(t, directErr)

		blPreview, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, actor), projectA.ID, workitembiz.RecordBatchLifecycleInput{
			Action: "delete", ExpectedConfigRevision: configA.Revision,
			Items: []workitemdata.WorkItemBatchItem{{ID: recordID, Revision: rev}},
		})
		must(t, err)
		if blPreview.CanApply || blPreview.PreviewHash != "" || len(blPreview.ExecutionOrder) != 0 || len(blPreview.Items) != 1 ||
			blPreview.Items[0].Allowed || blPreview.Items[0].WillChange ||
			blPreview.Items[0].Code != lifecycleBlockedCode || blPreview.Items[0].Message != lifecycleBlockedMessage {
			t.Fatalf("batch delete preview leaked hidden blocker: %+v", blPreview)
		}
		blItem := blPreview.Items[0]
		blItem.ID = ""

		batch, err := world.WorkItems.CreateRecordBatch(ctx, workItemActorForAPITest(t, actor), projectA.ID, workitembiz.RecordBatchInput{
			Action: workitemmodel.RecordBatchDelete, ExpectedConfigRevision: configA.Revision,
			Items: []workitemmodel.WorkItemBatchItem{{ID: recordID, Revision: rev}},
		})
		must(t, err)
		worked, err := world.WorkItems.RunNextRecordBatch(ctx)
		must(t, err)
		if !worked {
			t.Fatal("expected queued delete batch to run")
		}
		rejList, err := world.WorkItems.RecordBatchRejections(ctx, workItemActorForAPITest(t, actor), projectA.ID, batch.ID)
		must(t, err)
		if len(rejList.Items) != 1 || rejList.Items[0].Code != lifecycleBlockedCode || rejList.Items[0].Message != lifecycleBlockedMessage {
			t.Fatalf("background delete batch leaked hidden blocker: %+v", rejList)
		}
		rej := rejList.Items[0]
		rej.ID = ""

		return deleteSurface{
			directErr:         directErr.Error(),
			batchLifecycle:    blItem,
			batchJobRejection: rej,
		}
	}

	// Editor: hidden same-project child vs hidden cross-project plan dependency vs hidden cross-space link.
	editorDelChild := observeDelete(editor, hiddenSameProject.ID)
	editorDelCrossPlan := observeDelete(editor, hiddenCrossProjectPlan.ID)
	editorDelCrossSpace := observeDelete(editor, hiddenCrossSpaceLink.ID)
	if !reflect.DeepEqual(editorDelChild, editorDelCrossPlan) || !reflect.DeepEqual(editorDelChild, editorDelCrossSpace) {
		t.Fatalf("different hidden blockers produced distinguishable delete responses:\nchild=%+v\ncrossPlan=%+v\ncrossSpace=%+v",
			editorDelChild, editorDelCrossPlan, editorDelCrossSpace)
	}
	// Project admin (not in project B): hidden cross-project plan dependency vs hidden cross-space link.
	adminDelCrossPlan := observeDelete(projectAdmin, hiddenCrossProjectPlan.ID)
	adminDelCrossSpace := observeDelete(projectAdmin, hiddenCrossSpaceLink.ID)
	if !reflect.DeepEqual(adminDelCrossPlan, adminDelCrossSpace) {
		t.Fatalf("project admin received distinguishable cross-project delete responses:\ncrossPlan=%+v\ncrossSpace=%+v",
			adminDelCrossPlan, adminDelCrossSpace)
	}

	// Confirm Project B was not modified by any denied operation.
	if afterB := projectBCounts(); afterB != beforeB {
		t.Fatalf("denied lifecycle operations altered another project: before=%v after=%v", beforeB, afterB)
	}

	// Hidden blocker on unarchive and restore gives the same general error for editor,
	// while project admin sees the specific owner blocker.
	hiddenOwner, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "private-parent", Title: "隐藏所属项"}, "")
	must(t, err)
	taskUnderHidden, err := createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "open-step", OwnerID: hiddenOwner.ID, Title: "隐藏母项下的公开工序"}, "")
	must(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), projectA.ID, taskUnderHidden.ID,
		lifecycleFixtureRevision(t, world, owner, projectA.ID, taskUnderHidden.ID), true)
	must(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), projectA.ID, hiddenOwner.ID,
		lifecycleFixtureRevision(t, world, owner, projectA.ID, hiddenOwner.ID), true)
	must(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), projectA.ID, taskUnderHidden.ID,
		lifecycleFixtureRevision(t, world, editor, projectA.ID, taskUnderHidden.ID), false)
	requireLifecycleBlocked(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, projectAdmin), projectA.ID, taskUnderHidden.ID,
		lifecycleFixtureRevision(t, world, projectAdmin, projectA.ID, taskUnderHidden.ID), false)
	requireDomainError(t, err, http.StatusConflict, "record_owner_archived")

	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, owner), projectA.ID, taskUnderHidden.ID,
		lifecycleFixtureRevision(t, world, owner, projectA.ID, taskUnderHidden.ID)))
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, owner), projectA.ID, hiddenOwner.ID,
		lifecycleFixtureRevision(t, world, owner, projectA.ID, hiddenOwner.ID)))
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), projectA.ID, taskUnderHidden.ID,
		recycleFixtureRevision(t, world, editor, projectA.ID, taskUnderHidden.ID))
	requireLifecycleBlocked(t, err)
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, projectAdmin), projectA.ID, taskUnderHidden.ID,
		recycleFixtureRevision(t, world, projectAdmin, projectA.ID, taskUnderHidden.ID))
	requireDomainError(t, err, http.StatusConflict, "record_restore_blocked")

	// Adding a hidden blocker alongside a visible blocker preserves the visible blocker error.
	_, err = createAPITestRecord(t, world.WorkItems, ctx, owner, projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "private-step", OwnerID: visibleBlockerItem.ID, Title: "叠加隐藏子项"}, "")
	must(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), projectA.ID, visibleBlockerItem.ID,
		lifecycleFixtureRevision(t, world, editor, projectA.ID, visibleBlockerItem.ID), true)
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), projectA.ID, visibleBlockerItem.ID,
		lifecycleFixtureRevision(t, world, editor, projectA.ID, visibleBlockerItem.ID)), http.StatusConflict, "record_delete_blocked")

	// After removing the hidden child, the authorized editor can archive, unarchive, delete, restore, and batch-transition-archive.
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, owner), projectA.ID, privateChild.ID,
		lifecycleFixtureRevision(t, world, owner, projectA.ID, privateChild.ID)))
	archivedByEditor, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), projectA.ID, hiddenSameProject.ID,
		lifecycleFixtureRevision(t, world, editor, projectA.ID, hiddenSameProject.ID), true)
	must(t, err)
	if archivedByEditor.ArchivedAt == nil {
		t.Fatalf("policy-authorized editor could not archive after blocker removal: %+v", archivedByEditor)
	}
	restoredByEditor, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), projectA.ID, hiddenSameProject.ID,
		lifecycleFixtureRevision(t, world, editor, projectA.ID, hiddenSameProject.ID), false)
	must(t, err)
	if restoredByEditor.ArchivedAt != nil {
		t.Fatalf("policy-authorized editor could not unarchive: %+v", restoredByEditor)
	}

	transition := workitembiz.RecordBatchTransitionInput{
		ExpectedConfigRevision: configA.Revision,
		Items: []workitemdata.RecordBatchTransitionItem{{
			ID: hiddenSameProject.ID, Revision: lifecycleFixtureRevision(t, world, editor, projectA.ID, hiddenSameProject.ID), Status: closed,
		}},
	}
	prepared, err := world.WorkItems.PreviewRecordBatchTransition(ctx, workItemActorForAPITest(t, editor), projectA.ID, transition)
	must(t, err)
	if !prepared.CanApply || len(prepared.Items) != 1 || !prepared.Items[0].WillArchive {
		t.Fatalf("policy-authorized editor could not preview automatic archive transition: %+v", prepared)
	}
	transition.PreviewHash = prepared.PreviewHash
	transition.IdempotencyKey = "policy-status-archive"
	outcome, err := world.WorkItems.ApplyRecordBatchTransition(ctx, workItemActorForAPITest(t, editor), projectA.ID, transition)
	must(t, err)
	replayed, err := world.WorkItems.ApplyRecordBatchTransition(ctx, workItemActorForAPITest(t, editor), projectA.ID, transition)
	must(t, err)
	if !reflect.DeepEqual(outcome, replayed) {
		t.Fatalf("idempotent replay of automatic archive transition diverged: first=%+v replay=%+v", outcome, replayed)
	}
	archive, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, editor), projectA.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(archive.Items, func(row workitemmodel.Record) bool {
		return row.ID == hiddenSameProject.ID && row.Status == closed && len(outcome.Items) == 1 && outcome.Items[0].Revision == row.WorkItemRevision
	}) {
		t.Fatalf("authorized batch transition did not archive the item: outcome=%+v archived=%+v", outcome, archive)
	}
}
