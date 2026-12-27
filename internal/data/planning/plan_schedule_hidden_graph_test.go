package planning_test

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPlanScheduleHiddenLocalGraphDoesNotAffectEditorOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "Private schedule graph")
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "Private schedule graph", SpaceID: space.ID})
	must(t, err)
	config := projectfixture.SampleDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "plan-task", Key: "plan-task", Name: "Public schedule task", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-plan-task", Key: "private-plan-task", Name: "Private schedule task", IsTask: true, Visibility: "participants"},
	)
	_, err = adoptPlanDefinition(ctx, repo, admin, project.ID, 1, config)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	const day = "2026-12-07"
	create := func(kind, ownerID, title string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, OwnerID: ownerID, Title: title,
			Schedule: &workitemmodel.Schedule{StartDate: day, DueDate: day},
		}, "")
		must(t, err)
		return item
	}
	root := create("plan-task", "", "Visible plan")
	task := create("plan-task", root.ID, "Visible activity")
	request := planningmodel.RecordPlanScheduleInput{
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
		var result *errs.Error
		if !errors.As(err, &result) {
			t.Fatalf("unexpected non-domain error: %v", err)
		}
		return outcome{status: result.Status, code: result.Code, message: result.Message, details: result.Details}
	}
	getPlan := func(actor testworld.Actor) planningfixture.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return plan
	}
	apply := func(actor testworld.Actor, request planningmodel.RecordPlanScheduleInput, proof string) (planningmodel.RecordPlanScheduleApplyResult, outcome) {
		t.Helper()
		result, err := repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(actor), project.ID, root.ID, planningmodel.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: request, PreviewHash: proof,
		})
		return result, observation(err)
	}

	visibleBefore := getPlan(editor)
	if len(visibleBefore.Rows) != 2 {
		t.Fatalf("expected a visible root and child before the hidden change: %+v", visibleBefore.Rows)
	}
	previewBefore, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, request)
	previewStatusBefore := observation(err)
	if previewStatusBefore.code != "record_plan_schedule_authority_required" || previewBefore.PreviewHash != "" {
		t.Fatalf("editor gained complete graph authority: %+v %+v", previewStatusBefore, previewBefore)
	}
	proof := strings.Repeat("0", 64)
	appliedBefore, applyStatusBefore := apply(editor, request, proof)
	if !reflect.DeepEqual(applyStatusBefore, previewStatusBefore) || appliedBefore.ChangedCount != 0 || appliedBefore.ApplicationID != "" {
		t.Fatalf("editor gained a complete write or received a distinct denial: %+v %+v", applyStatusBefore, appliedBefore)
	}
	discoverBefore, err := repo.Planning.DiscoverRecordPlanScheduleScope(ctx, planningActor(editor), project.ID, root.ID)
	discoverStatusBefore := observation(err)
	if !reflect.DeepEqual(discoverStatusBefore, previewStatusBefore) || len(discoverBefore.Plans) != 0 {
		t.Fatalf("editor could still discover the full graph: %+v %+v", discoverStatusBefore, discoverBefore)
	}

	hidden := create("private-plan-task", root.ID, "Hidden activity")
	_, err = repo.WorkItems.Record(ctx, workItemActor(editor), project.ID, hidden.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	visibleAfter := getPlan(editor)
	if !reflect.DeepEqual(visibleBefore, visibleAfter) {
		t.Fatalf("the editor's visible plan changed before schedule comparison: %+v / %+v", visibleBefore, visibleAfter)
	}
	if plan := getPlan(admin); !slices.ContainsFunc(plan.Rows, func(row planningfixture.RecordPlanRow) bool { return row.RecordID == hidden.ID }) {
		t.Fatalf("the administrator cannot see the new graph row: %+v", plan.Rows)
	}

	previewAfter, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, request)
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

	discoverAfter, err := repo.Planning.DiscoverRecordPlanScheduleScope(ctx, planningActor(editor), project.ID, root.ID)
	if !reflect.DeepEqual(discoverStatusBefore, observation(err)) || !reflect.DeepEqual(discoverBefore, discoverAfter) {
		t.Fatalf("a hidden child changed the identical discovery: %+v", discoverAfter)
	}

	projectOnly := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, projectOnly.MemberID, "admin")
	must(t, err)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(projectOnly), project.ID, root.ID, request)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	tenantOnly := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, tenantOnly.MemberID))
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, tenantOnly.MemberID, "editor")
	must(t, err)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(tenantOnly), project.ID, root.ID, request)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")

	// The complete actor still has the existing single-activity scheduling path.
	drag := planningmodel.RecordPlanScheduleInput{
		Direction: "forward",
		Change: &planningmodel.RecordPlanScheduleChange{
			RowID: "record:" + task.ID, Schedule: &planningmodel.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-08"},
			ExpectedScheduleRevision: planScheduleProofFixture(t, repo, admin, project.ID, root.ID, "record:"+task.ID),
		},
	}
	adminPreview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, drag)
	must(t, err)
	result, status := apply(admin, drag, adminPreview.PreviewHash)
	if status.status != http.StatusOK || result.ChangedCount < 1 {
		t.Fatalf("administrator could not apply the date change: %+v %+v", status, result)
	}

	const unknownReceipt = "00000000-0000-7000-8000-000000000019"
	for _, id := range []string{result.ApplicationID, unknownReceipt} {
		_, err = repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, id)
		requireDomainError(t, err, http.StatusNotFound, "record_plan_schedule_application_not_found")
	}
	_, err = repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, result.ApplicationID)
	must(t, err)

	// An editor moves one activity with everything after it that they can see.
	// The hidden successor of the same activity stays and does not show.
	next := create("plan-task", root.ID, "Visible successor")
	link := func(target workitemmodel.Record) {
		t.Helper()
		_, err := repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, target.ID,
			planningmodel.UpdateRecordPlanTaskDependenciesInput{
				Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+target.ID),
				Set:      []planningmodel.TaskDependency{{PredecessorID: task.ID, Kind: "finish_to_start"}},
			})
		must(t, err)
	}
	dates := func() string {
		t.Helper()
		var parts []string
		for _, item := range []workitemmodel.Record{task, next, hidden} {
			current, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, item.ID)
			must(t, err)
			parts = append(parts, current.Schedule.StartDate+"/"+current.Schedule.DueDate)
		}
		return strings.Join(parts, " ")
	}
	link(next)
	drag.Change.ExpectedScheduleRevision = planScheduleProofFixture(t, repo, editor, project.ID, root.ID, "record:"+task.ID)
	visiblePreview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, drag)
	must(t, err)
	link(hidden)
	if proof := planScheduleProofFixture(t, repo, editor, project.ID, root.ID, "record:"+task.ID); proof != drag.Change.ExpectedScheduleRevision {
		t.Fatal("a hidden dependency changed the editor's schedule revision")
	}
	samePreview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, drag)
	must(t, err)
	if !reflect.DeepEqual(visiblePreview, samePreview) || len(visiblePreview.Items) != 2 {
		t.Fatalf("a hidden successor changed the editor's preview: %+v / %+v", visiblePreview, samePreview)
	}
	original := dates()
	moved, status := apply(editor, drag, visiblePreview.PreviewHash)
	if status.status != http.StatusOK || moved.ChangedCount != 2 || moved.ApplicationID == "" {
		t.Fatalf("the editor could not reschedule visible activities: %+v %+v", status, moved)
	}
	if got := dates(); got != "2026-12-08/2026-12-08 2026-12-09/2026-12-09 2026-12-07/2026-12-07" {
		t.Fatalf("dates after the editor's change: %s", got)
	}
	var denials []outcome
	for _, rowID := range []string{"record:" + hidden.ID, "record:" + unknownReceipt} {
		_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, planningmodel.RecordPlanScheduleInput{
			Direction: "forward", Change: &planningmodel.RecordPlanScheduleChange{RowID: rowID, Date: "2026-12-09"}})
		denials = append(denials, observation(err))
	}
	if denials[0].code != "record_action_forbidden" || !reflect.DeepEqual(denials[0], denials[1]) {
		t.Fatalf("a hidden activity differs from an unknown one: %+v", denials)
	}
	_, err = repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, moved.ApplicationID)
	requireDomainError(t, err, http.StatusNotFound, "record_plan_schedule_application_not_found")
	undone, err := repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, moved.ApplicationID)
	must(t, err)
	if undone.ChangedCount != 2 || dates() != original {
		t.Fatalf("the editor could not undo their change: %+v %s", undone, dates())
	}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(viewer), project.ID, root.ID, drag)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	if slices.ContainsFunc(getPlan(viewer).Rows, func(row planningfixture.RecordPlanRow) bool { return row.ScheduleRevision != "" }) {
		t.Fatal("a viewer received a schedule revision")
	}

	// A member can still edit one authorized activity without running a complete calculation.
	live, err := repo.WorkItems.Record(ctx, workItemActor(editor), project.ID, task.ID)
	must(t, err)
	updated, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, task.ID, workitemtx.UpdateRecordTxInput{
		Revision: live.Revision, Schedule: &workitemmodel.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"},
	})
	must(t, err)
	if updated.Schedule == nil || updated.Schedule.StartDate != "2026-12-09" {
		t.Fatalf("the ordinary task date edit was lost: %+v", updated.Schedule)
	}
}
