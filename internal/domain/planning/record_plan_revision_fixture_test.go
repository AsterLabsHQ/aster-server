package planning_test

import (
	"errors"
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

const unauthorizedPlanRevisionFixture = "1111111111111111111111111111111111111111111111111111111111111111"

func planRootRevisionFixture(t *testing.T, repo *projectfixture.World, actor testworld.Actor, projectID, rootID string) planningcontract.WorkItemRevision {
	t.Helper()
	record, err := repo.WorkItems.Record(t.Context(), workItemActor(actor), projectID, rootID)
	if err == nil {
		return planningcontract.WorkItemRevision(record.WorkItemRevision)
	}
	var failure *errs.Error
	if errors.As(err, &failure) && (failure.Status == http.StatusForbidden || failure.Status == http.StatusNotFound) {
		return unauthorizedPlanRevisionFixture
	}
	t.Fatal(err)
	return ""
}

func assertUnchangedActivityWithFreshProof(t *testing.T, before, after planning.RecordPlanRow) {
	t.Helper()
	if !before.ScheduleRevision.Valid() || !after.ScheduleRevision.Valid() || before.ScheduleRevision == after.ScheduleRevision {
		t.Fatalf("schedule revision did not follow changed plan inputs for %s", before.ID)
	}
	after.ScheduleRevision = before.ScheduleRevision
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("unrelated row changed: %+v -> %+v", before, after)
	}
}

func planScheduleProofFixture(t *testing.T, repo *projectfixture.World, actor testworld.Actor, projectID, rootID, activityID string) planningcontract.ScheduleRevision {
	t.Helper()
	plan, err := repo.Planning.RecordPlan(t.Context(), planningActor(actor), projectID, rootID)
	must(t, err)
	for _, row := range plan.Rows {
		if row.ID == activityID && row.ScheduleRevision.Valid() {
			return row.ScheduleRevision
		}
	}
	t.Fatalf("plan omitted schedule revision for %s", activityID)
	return ""
}

func planActivityRevisionFixture(t *testing.T, repo *projectfixture.World, actor testworld.Actor, projectID, rootID, activityID string) planning.PlanActivityRevision {
	t.Helper()
	proof, err := repo.Planning.RecordPlanActivityRevision(t.Context(), planningActor(actor), projectID, rootID, activityID)
	if err == nil {
		return proof.Revision
	}
	var failure *errs.Error
	if errors.As(err, &failure) && (failure.Status == http.StatusForbidden || failure.Status == http.StatusNotFound) {
		return unauthorizedPlanRevisionFixture
	}
	t.Fatal(err)
	return ""
}

func planSettingsRevisionValueFixture(plan planning.RecordPlan) planning.PlanSettingsRevision {
	if plan.Settings.FullRevision == nil {
		return unauthorizedPlanRevisionFixture
	}
	return *plan.Settings.FullRevision
}

func planSettingsRevisionFixture(t *testing.T, repo *projectfixture.World, actor testworld.Actor, projectID, rootID string) planning.PlanSettingsRevision {
	t.Helper()
	plan, err := repo.Planning.RecordPlan(t.Context(), planningActor(actor), projectID, rootID)
	if err == nil {
		return planSettingsRevisionValueFixture(plan)
	}
	var failure *errs.Error
	if errors.As(err, &failure) && (failure.Status == http.StatusForbidden || failure.Status == http.StatusNotFound) {
		return unauthorizedPlanRevisionFixture
	}
	t.Fatal(err)
	return ""
}
