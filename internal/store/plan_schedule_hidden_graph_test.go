package store_test

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/store"
)

func TestPlanScheduleHiddenLocalGraphDoesNotAffectEditorOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "Private schedule graph"})
	must(t, err)
	config := sampleProjectDefinition()
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "plan-task", Key: "plan-task", Name: "Public schedule task", IsTask: true},
		store.ProjectWorkItemType{ID: "private-plan-task", Key: "private-plan-task", Name: "Private schedule task", IsTask: true, Visibility: "participants"},
	)
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, config)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	const day = "2026-12-07"
	create := func(kind, ownerID, title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: kind, OwnerID: ownerID, Title: title,
			Schedule: &store.Schedule{StartDate: day, DueDate: day},
		}, "")
		must(t, err)
		return item
	}
	root := create("plan-task", "", "Visible plan")
	task := create("plan-task", root.ID, "Visible activity")
	request := store.RecordPlanScheduleInput{
		Direction: "forward", AnchorDate: day,
		FixedRowIDs: []string{"record:" + root.ID, "record:" + task.ID},
	}
	type outcome struct {
		status        int
		code, message string
		details       any
	}
	observation := func(err error) outcome {
		t.Helper()
		if err == nil {
			return outcome{status: http.StatusOK}
		}
		var result *store.Error
		if !errors.As(err, &result) {
			t.Fatalf("unexpected non-domain error: %v", err)
		}
		return outcome{status: result.Status, code: result.Code, message: result.Message, details: result.Details}
	}
	getPlan := func(actor store.Principal) store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, actor, project.ID, root.ID)
		must(t, err)
		return plan
	}
	apply := func(actor store.Principal, request store.RecordPlanScheduleInput, proof string) (store.RecordPlanScheduleApplyResult, outcome) {
		t.Helper()
		result, err := store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, actor, project.ID, root.ID, store.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: request, PreviewHash: proof,
		})
		return result, observation(err)
	}

	visibleBefore := getPlan(editor)
	if len(visibleBefore.Rows) != 2 {
		t.Fatalf("expected a visible root and child before the hidden change: %+v", visibleBefore.Rows)
	}
	previewBefore, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, editor, project.ID, root.ID, request)
	previewStatusBefore := observation(err)
	if previewStatusBefore.code != "record_plan_schedule_authority_required" || previewBefore.PreviewHash != "" {
		t.Fatalf("editor gained complete graph authority: %+v %+v", previewStatusBefore, previewBefore)
	}
	proof := strings.Repeat("0", 64)
	appliedBefore, applyStatusBefore := apply(editor, request, proof)
	if !reflect.DeepEqual(applyStatusBefore, previewStatusBefore) || appliedBefore.ChangedCount != 0 || appliedBefore.ApplicationID != "" {
		t.Fatalf("editor gained a complete write or received a distinct denial: %+v %+v", applyStatusBefore, appliedBefore)
	}
	discoverBefore, err := store.PlanningForTest(repo).DiscoverRecordPlanScheduleScope(ctx, editor, project.ID, root.ID)
	discoverStatusBefore := observation(err)
	if !reflect.DeepEqual(discoverStatusBefore, previewStatusBefore) || len(discoverBefore.Plans) != 0 {
		t.Fatalf("editor could still discover the full graph: %+v %+v", discoverStatusBefore, discoverBefore)
	}

	hidden := create("private-plan-task", root.ID, "Hidden activity")
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, hidden.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	visibleAfter := getPlan(editor)
	if !reflect.DeepEqual(visibleBefore, visibleAfter) {
		t.Fatalf("the editor's visible plan changed before schedule comparison: %+v / %+v", visibleBefore, visibleAfter)
	}
	if plan := getPlan(admin); !slices.ContainsFunc(plan.Rows, func(row store.RecordPlanRow) bool { return row.RecordID == hidden.ID }) {
		t.Fatalf("the administrator cannot see the new graph row: %+v", plan.Rows)
	}

	previewAfter, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, editor, project.ID, root.ID, request)
	previewStatusAfter := observation(err)
	if !reflect.DeepEqual(previewStatusBefore, previewStatusAfter) || !reflect.DeepEqual(previewBefore, previewAfter) {
		t.Errorf("a hidden child changed the identical preview: before=%+v %+v after=%+v %+v",
			previewStatusBefore, previewBefore, previewStatusAfter, previewAfter)
	}
	appliedAfter, applyStatusAfter := apply(editor, request, proof)
	if !reflect.DeepEqual(applyStatusBefore, applyStatusAfter) || !reflect.DeepEqual(appliedBefore, appliedAfter) {
		t.Errorf("a hidden child changed the identical apply: before=%+v %+v after=%+v %+v",
			applyStatusBefore, appliedBefore, applyStatusAfter, appliedAfter)
	}

	discoverAfter, err := store.PlanningForTest(repo).DiscoverRecordPlanScheduleScope(ctx, editor, project.ID, root.ID)
	if !reflect.DeepEqual(discoverStatusBefore, observation(err)) || !reflect.DeepEqual(discoverBefore, discoverAfter) {
		t.Fatalf("a hidden child changed the identical discovery: %+v", discoverAfter)
	}

	projectOnly := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, projectOnly.MemberID, "admin")
	must(t, err)
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, projectOnly, project.ID, root.ID, request)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	tenantOnly := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, tenantOnly.MemberID))
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, tenantOnly.MemberID, "editor")
	must(t, err)
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, tenantOnly, project.ID, root.ID, request)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")

	// The complete actor still has the existing single-activity scheduling path.
	drag := store.RecordPlanScheduleInput{
		Direction: "forward",
		Change: &store.RecordPlanScheduleChange{
			RowID: "record:" + task.ID, Schedule: &planningkit.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-08"},
			ExpectedRecordRevision: &task.Revision,
		},
	}
	adminPreview, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, root.ID, drag)
	must(t, err)
	result, status := apply(admin, drag, adminPreview.PreviewHash)
	if status.status != http.StatusOK || result.ChangedCount < 1 {
		t.Fatalf("administrator could not apply the date change: %+v %+v", status, result)
	}

	const unknownReceipt = "00000000-0000-7000-8000-000000000019"
	for _, id := range []string{result.ApplicationID, unknownReceipt} {
		_, err = store.PlanningForTest(repo).UndoRecordPlanSchedule(ctx, editor, project.ID, root.ID, id)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	}
	_, err = store.PlanningForTest(repo).UndoRecordPlanSchedule(ctx, admin, project.ID, root.ID, result.ApplicationID)
	must(t, err)

	// A member can still edit one authorized activity without running a complete calculation.
	live, err := readWorkItemRecord(repo, ctx, editor, project.ID, task.ID)
	must(t, err)
	updated, err := updateRecordForTest(repo, ctx, editor, project.ID, task.ID, store.UpdateRecordInput{
		Revision: live.Revision, Schedule: &store.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"},
	})
	must(t, err)
	if updated.Schedule == nil || updated.Schedule.StartDate != "2026-12-09" {
		t.Fatalf("the ordinary task date edit was lost: %+v", updated.Schedule)
	}
}
