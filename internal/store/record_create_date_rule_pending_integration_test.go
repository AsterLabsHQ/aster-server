package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestCreateWorkItemDateDefaultsRespectSourceVisibilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	creator := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	privateSource, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "上游数据读权限", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨项目日期可见性")
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{Name: "发布与交付", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	draft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(admin), template.ID)
	must(t, err)
	definition := nodeFlowConfiguration()
	const windowWorkflow = "release-window-flow"
	definition.Types = append(definition.Types,
		store.ProjectWorkItemType{ID: "source-task", Key: "source-task", Name: "上游交付", IsTask: true},
		store.ProjectWorkItemType{ID: "restricted-task", Key: "restricted-task", Name: "受限交付", IsTask: true, ReadGroupIDs: []string{privateSource.ID}},
		store.ProjectWorkItemType{ID: "release-window", Key: "release-window", Name: "发布窗口", RoleIDs: []string{"lead"},
			WorkflowIDs: []string{windowWorkflow}, DefaultWorkflowID: windowWorkflow},
	)
	definition.Workflows = append(definition.Workflows, store.ProjectWorkflow{
		ID: windowWorkflow, Key: windowWorkflow, Name: "发布窗口流程", InitialStatusID: "draft", Statuses: definition.Workflows[0].Statuses,
		NodeFlow: &store.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "building", CompletedStatusID: "released",
			Nodes: []store.ProjectWorkflowNode{
				{ID: "prepare", Name: "准备", Completion: "any", RoleIDs: []string{"lead"}},
				{ID: "release", Name: "发布里程碑", Completion: "any", RoleIDs: []string{"lead"}, Milestone: true},
			},
			Edges: []store.ProjectNodeEdge{{From: "prepare", To: "release"}},
		},
	})
	workflow := &definition.Workflows[0]
	workflow.NodeFlow.CrossProjectDateRulePresets = []store.ProjectCrossProjectDateRulePreset{
		{ID: "arrival", PeerKey: "prerequisite", NodeID: "intake", Direction: "peer_to_local", SourceDate: "finish", TargetDate: "start"},
		{ID: "start-ship", PeerKey: "release-window", NodeID: "ship", Direction: "peer_to_local", SourceDate: "finish", TargetDate: "start"},
	}
	draft, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, Definition: &definition,
	})
	must(t, err)
	release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	projectInput := store.CreateProjectInput{Name: "上游项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision}
	upstreamProject, err := createProjectInOwnSpace(repo, ctx, admin, projectInput)
	must(t, err)
	upstream, err := createRecordForTest(repo, ctx, admin, upstreamProject.ID, store.CreateRecordInput{
		TypeID: "restricted-task", Title: "预备交付", Schedule: &store.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"},
	}, "")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), upstreamProject.ID, creator.MemberID, "viewer")
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, creator, upstreamProject.ID, upstream.ID)
	requireStatus(t, err, http.StatusNotFound)
	projectInput.Name = "可读发布窗口"
	windowProject, err := createProjectInOwnSpace(repo, ctx, admin, projectInput)
	must(t, err)
	window, err := createWorkItemRecord(repo, ctx, admin, windowProject.ID, store.CreateRecordInput{TypeID: "release-window", Title: "发布窗口"}, "")
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, windowProject.ID, window.ID, store.UpdateRecordPlanInput{
		RecordRevision: window.WorkItemRevision, SettingsRevision: planSettingsRevisionFixture(t, repo, admin, windowProject.ID, window.ID),
		RecordPlanSettings: store.RecordPlanSettings{
			NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "release", Schedule: store.Schedule{DueDate: "2026-12-04"}}},
		},
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), windowProject.ID, creator.MemberID, "viewer")
	must(t, err)
	projectInput.Name = "工作项创建项目"
	projectInput.CrossProjectDateRuleBindings = []store.ProjectCrossProjectDateRuleBinding{
		{WorkflowID: workflow.ID, Key: "prerequisite", CrossProjectPlanEndpoint: store.CrossProjectPlanEndpoint{
			ProjectID: upstreamProject.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID,
		}},
		{WorkflowID: workflow.ID, Key: "release-window", CrossProjectPlanEndpoint: store.CrossProjectPlanEndpoint{
			ProjectID: windowProject.ID, RootRecordID: window.ID, ActivityID: "node:" + window.ID + ":release",
		}},
	}
	preview, err := previewProjectInOwnSpace(repo, ctx, admin, projectInput)
	must(t, err)
	if !preview.CanCreate || preview.PreviewHash == "" {
		t.Fatalf("project preflight did not validate the date defaults: %+v", preview)
	}
	projectInput.PreviewHash = preview.PreviewHash
	project, err := createProjectInOwnSpace(repo, ctx, admin, projectInput)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, creator.MemberID, "editor")
	must(t, err)
	input := store.CreateRecordInput{TypeID: "delivery", Title: "交付工作项"}
	read := func(actor store.Principal, recordID string) store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, actor, project.ID, recordID)
		must(t, err)
		return plan
	}
	nodeSchedule := func(plan store.RecordPlan, nodeID string) *store.Schedule {
		t.Helper()
		for _, row := range plan.Rows {
			if row.NodeID == nodeID {
				if row.Schedule == nil {
					return nil
				}
				return &store.Schedule{StartDate: row.Schedule.StartDate, DueDate: row.Schedule.DueDate, EstimateMinutes: row.Schedule.EstimateMinutes}
			}
		}
		t.Fatalf("missing %s activity", nodeID)
		return nil
	}
	create := func(createCtx context.Context, key string) (store.Record, *store.Schedule) {
		t.Helper()
		record, err := createWorkItemRecord(repo, createCtx, creator, project.ID, input, key)
		must(t, err)
		plan := read(creator, record.ID)
		if plan.PendingCrossProjectDateRules != nil {
			t.Fatal("creator-facade read disclosed an administrator-only pending entry")
		}
		if !record.WorkItemRevision.Valid() {
			t.Fatal("create did not return a visible work-item revision")
		}
		return record, nodeSchedule(plan, "ship")
	}
	assertInvalidCreate := func() store.Error {
		t.Helper()
		_, err := createWorkItemRecord(repo, ctx, creator, project.ID, store.CreateRecordInput{TypeID: "delivery"}, "invalid-date-default")
		var failure *store.Error
		if !errors.As(err, &failure) || failure.Status != http.StatusBadRequest {
			t.Fatalf("invalid visible input did not produce a client error: %v", err)
		}
		return *failure
	}
	peerLock, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer peerLock.Rollback()
	var lockedSourceID string
	must(t, peerLock.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
		admin.TenantID, upstreamProject.ID).Scan(&lockedSourceID))
	createCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	first, firstSchedule := create(createCtx, "hidden-date-before")
	must(t, peerLock.Rollback())
	firstError := assertInvalidCreate()
	_, err = updateRecordForTest(repo, ctx, admin, upstreamProject.ID, upstream.ID, store.UpdateRecordInput{
		Revision: upstream.Revision, Schedule: &store.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-08"},
	})
	must(t, err)
	second, secondSchedule := create(ctx, "hidden-date-after")
	if got := assertInvalidCreate(); !reflect.DeepEqual(got, firstError) {
		t.Fatalf("hidden source date changed create error: %+v and %+v", firstError, got)
	}
	serialize := func(record store.Record) string {
		t.Helper()
		record.ID, record.DisplayCode = "", ""
		body, err := json.Marshal(record)
		must(t, err)
		return string(body)
	}
	if firstSchedule != nil || secondSchedule != nil || serialize(first) != serialize(second) {
		t.Fatalf("hidden source date changed create result or schedule: %s / %s, %+v / %+v", serialize(first), serialize(second), firstSchedule, secondSchedule)
	}
	for _, record := range []store.Record{first, second} {
		pending := read(admin, record.ID).PendingCrossProjectDateRules
		if pending == nil || pending.NeedsReview || !pending.Revision.Valid() {
			t.Fatalf("administrator did not receive a current pending entry: %+v", pending)
		}
	}
	pending := read(admin, second.ID).PendingCrossProjectDateRules
	err = store.PlanningForTest(repo).ApplyRecordPlanPendingDateRules(ctx, admin, project.ID, first.ID, pending.Revision)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_pending_date_rules_revision")
	err = store.PlanningForTest(repo).ApplyRecordPlanPendingDateRules(ctx, creator, project.ID, second.ID, pending.Revision)
	requireStatus(t, err, http.StatusForbidden)
	localAdmin := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, localAdmin.MemberID))
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, localAdmin.MemberID, "admin")
	must(t, err)
	for _, sourceID := range []string{upstreamProject.ID, windowProject.ID} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), sourceID, localAdmin.MemberID, "editor")
		must(t, err)
	}
	localPending := read(localAdmin, second.ID).PendingCrossProjectDateRules
	if localPending == nil {
		t.Fatal("direct project administrator could not inspect the pending entry")
	}
	err = store.PlanningForTest(repo).ApplyRecordPlanPendingDateRules(ctx, localAdmin, project.ID, second.ID, localPending.Revision)
	requireStatus(t, err, http.StatusForbidden)
	if current := read(admin, second.ID); current.PendingCrossProjectDateRules == nil || nodeSchedule(current, "intake") != nil {
		t.Fatal("incomplete administrator authority changed the planned dates or cleared the pending entry")
	}
	privateSource, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, privateSource.ID, store.UpdateTenantPermissionGroupInput{
		Revision: privateSource.Revision, Name: privateSource.Name, Active: true, MemberIDs: []string{admin.MemberID, creator.MemberID},
	})
	must(t, err)
	sharedSource, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer sharedSource.Rollback()
	must(t, sharedSource.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR SHARE`,
		admin.TenantID, upstreamProject.ID).Scan(&lockedSourceID))
	sharedCreateCtx, stopSharedCreate := context.WithTimeout(ctx, 5*time.Second)
	defer stopSharedCreate()
	visible, schedule := create(sharedCreateCtx, "readable-date-default")
	must(t, sharedSource.Rollback())
	positivePlan := read(admin, visible.ID)
	intermediary := nodeSchedule(positivePlan, "build")
	if schedule == nil || schedule.StartDate != "2026-12-11" || intermediary == nil || intermediary.StartDate != "2026-12-10" || positivePlan.PendingCrossProjectDateRules != nil {
		t.Fatalf("readable source did not schedule the pinned dependency chain during creation: %+v", schedule)
	}
	raceCtx, stopRace := context.WithTimeout(ctx, 12*time.Second)
	defer stopRace()
	lock, err := db.BeginTx(raceCtx, nil)
	must(t, err)
	defer lock.Rollback()
	var blocker int
	must(t, lock.QueryRowContext(raceCtx, `SELECT pg_backend_pid() FROM projects
		WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, admin.TenantID, upstreamProject.ID).Scan(&blocker))
	created := make(chan store.Record, 1)
	createDone := make(chan error, 1)
	go func() {
		item, err := createWorkItemRecord(repo, raceCtx, creator, project.ID, input, "source-revoked-after-preflight")
		created <- item
		createDone <- err
	}()
	waitForBlockedDraftOperation(t, raceCtx, db, blocker, "WITH accessible_projects", createDone)
	privateSource, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(raceCtx, identitySubjectForTest(admin), admin.RequestID, privateSource.ID, store.UpdateTenantPermissionGroupInput{
		Revision: privateSource.Revision, Name: privateSource.Name, Active: true, MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	must(t, lock.Commit())
	must(t, <-createDone)
	createdAfterRevocation := <-created
	if current := read(admin, createdAfterRevocation.ID); current.PendingCrossProjectDateRules == nil || nodeSchedule(current, "ship") != nil ||
		serialize(createdAfterRevocation) != serialize(second) {
		t.Fatal("revocation after source discovery changed creation or supplied dates from the revoked source")
	}
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, privateSource.ID, store.UpdateTenantPermissionGroupInput{
		Revision: privateSource.Revision, Name: privateSource.Name, Active: true, MemberIDs: []string{admin.MemberID, creator.MemberID},
	})
	must(t, err)
	projectInput.Name = "上游的受限项目"
	projectInput.CrossProjectDateRuleBindings = nil
	projectInput.PreviewHash = ""
	privateProject, err := createProjectInOwnSpace(repo, ctx, admin, projectInput)
	must(t, err)
	privateTask, err := createWorkItemRecord(repo, ctx, admin, privateProject.ID, store.CreateRecordInput{TypeID: "source-task", Title: "受限前置工作"}, "")
	must(t, err)
	upstreamActivityID := "record:" + upstream.ID
	zero := 0
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDateRule(ctx, admin, upstreamProject.ID, upstream.ID, store.UpdateCrossProjectPlanDateRuleInput{
		TargetID: upstreamActivityID, Revision: planActivityRevisionFixture(t, repo, admin, upstreamProject.ID, upstream.ID, upstreamActivityID),
		Source: store.CrossProjectPlanEndpoint{
			ProjectID: privateProject.ID, RootRecordID: privateTask.ID, ActivityID: "record:" + privateTask.ID,
		},
		SourceDate: "finish", TargetDate: "start", OffsetWorkdays: &zero,
		Plans: []store.CrossProjectPlanReference{
			{ProjectID: privateProject.ID, RecordID: privateTask.ID}, {ProjectID: upstreamProject.ID, RecordID: upstream.ID},
			{ProjectID: project.ID, RecordID: visible.ID}, {ProjectID: windowProject.ID, RecordID: window.ID},
		},
	})
	must(t, err)
	withHiddenEdge, sameSchedule := create(ctx, "readable-date-with-hidden-unrelated-edge")
	if !reflect.DeepEqual(sameSchedule, schedule) || serialize(withHiddenEdge) != serialize(visible) {
		t.Fatalf("an unselected hidden dependency affected the pinned calculation: %+v and %+v", schedule, sameSchedule)
	}
	history, err := readWorkItemRecordHistory(repo, ctx, creator, upstreamProject.ID, upstream.ID, store.RecordPageQuery{Limit: 5})
	must(t, err)
	for _, entry := range history.Items {
		if entry.Type == "work_item.cross_project_plan_date_rule_updated" {
			t.Fatal("ordinary history included an internal date-rule audit event")
		}
	}
	replayed, err := createWorkItemRecord(repo, ctx, creator, project.ID, input, "hidden-date-after")
	must(t, err)
	if replayed.ID != second.ID || !reflect.DeepEqual(nodeSchedule(read(creator, second.ID), "ship"), secondSchedule) {
		t.Fatalf("create replay recalculated pending dates: %+v", replayed)
	}
	for _, sourceID := range []string{upstreamProject.ID, windowProject.ID} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), sourceID, localAdmin.MemberID, "admin")
		must(t, err)
	}
	applyWithIncompleteScope := func() store.Error {
		t.Helper()
		err := store.PlanningForTest(repo).ApplyRecordPlanPendingDateRules(ctx, localAdmin, project.ID, second.ID, localPending.Revision)
		var failure *store.Error
		if !errors.As(err, &failure) || failure.Status != http.StatusConflict || failure.Code != "record_plan_schedule_incomplete_scope" {
			t.Fatalf("a partial administrator did not receive the generic scope error: %v", err)
		}
		if current := read(admin, second.ID); !reflect.DeepEqual(current.PendingCrossProjectDateRules, pending) || nodeSchedule(current, "ship") != nil {
			t.Fatal("denied application changed the pending entry or the plan")
		}
		return *failure
	}
	activePeerError := applyWithIncompleteScope()
	archivedPeer, err := setWorkItemArchived(repo, ctx, admin, privateProject.ID, privateTask.ID,
		planRootRevisionFixture(t, repo, admin, privateProject.ID, privateTask.ID), true)
	must(t, err)
	if archivedPeerError := applyWithIncompleteScope(); !reflect.DeepEqual(archivedPeerError, activePeerError) {
		t.Fatalf("hidden peer lifecycle changed the administrator's error: %+v and %+v", activePeerError, archivedPeerError)
	}
	_, err = setWorkItemArchived(repo, ctx, admin, privateProject.ID, privateTask.ID, archivedPeer.WorkItemRevision, false)
	must(t, err)
	must(t, store.PlanningForTest(repo).ApplyRecordPlanPendingDateRules(ctx, admin, project.ID, second.ID, pending.Revision))
	updated := read(admin, second.ID)
	if current := nodeSchedule(updated, "ship"); updated.PendingCrossProjectDateRules != nil || current == nil || current.StartDate != schedule.StartDate {
		t.Fatalf("manual application did not apply dates and clear the pending entry: %+v", updated)
	}
	if current := nodeSchedule(updated, "build"); !reflect.DeepEqual(current, intermediary) {
		t.Fatalf("manual application did not initialize the same pinned intermediary: %+v", current)
	}
	must(t, store.PlanningForTest(repo).ApplyRecordPlanPendingDateRules(ctx, admin, project.ID, second.ID, pending.Revision))
}
