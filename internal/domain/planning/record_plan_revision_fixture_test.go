package planning_test

import (
	"errors"
	"net/http"
	"testing"

	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/projectfixture"
)

const unauthorizedPlanRevisionFixture = "1111111111111111111111111111111111111111111111111111111111111111"

func planRootRevisionFixture(t *testing.T, repo *projectfixture.World, actor testworld.Actor, projectID, rootID string) planningkit.WorkItemRevision {
	t.Helper()
	record, err := repo.WorkItems.Record(t.Context(), workItemActor(actor), projectID, rootID)
	if err == nil {
		return planningkit.WorkItemRevision(record.WorkItemRevision)
	}
	var failure *errs.Error
	if errors.As(err, &failure) && (failure.Status == http.StatusForbidden || failure.Status == http.StatusNotFound) {
		return unauthorizedPlanRevisionFixture
	}
	t.Fatal(err)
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
