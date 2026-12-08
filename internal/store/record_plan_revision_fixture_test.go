package store_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

const unauthorizedPlanRevisionFixture = "1111111111111111111111111111111111111111111111111111111111111111"

func planRootRevisionFixture(t *testing.T, repo *store.Store, actor store.Principal, projectID, rootID string) store.WorkItemRevision {
	t.Helper()
	record, err := readWorkItemRecord(repo, context.Background(), actor, projectID, rootID)
	if err == nil {
		return record.WorkItemRevision
	}
	var failure *store.Error
	if errors.As(err, &failure) && (failure.Status == http.StatusForbidden || failure.Status == http.StatusNotFound) {
		return unauthorizedPlanRevisionFixture
	}
	t.Fatal(err)
	return ""
}

func planActivityRevisionFixture(t *testing.T, repo *store.Store, actor store.Principal, projectID, rootID, activityID string) store.PlanActivityRevision {
	t.Helper()
	proof, err := store.PlanningForTest(repo).RecordPlanActivityRevision(context.Background(), actor, projectID, rootID, activityID)
	if err == nil {
		return proof.Revision
	}
	var failure *store.Error
	if errors.As(err, &failure) && (failure.Status == http.StatusForbidden || failure.Status == http.StatusNotFound) {
		return unauthorizedPlanRevisionFixture
	}
	t.Fatal(err)
	return ""
}

func planSettingsRevisionValueFixture(plan store.RecordPlan) store.PlanSettingsRevision {
	if plan.Settings.FullRevision == nil {
		return unauthorizedPlanRevisionFixture
	}
	return *plan.Settings.FullRevision
}

func planSettingsRevisionFixture(t *testing.T, repo *store.Store, actor store.Principal, projectID, rootID string) store.PlanSettingsRevision {
	t.Helper()
	plan, err := store.PlanningForTest(repo).RecordPlan(t.Context(), actor, projectID, rootID)
	if err == nil {
		return planSettingsRevisionValueFixture(plan)
	}
	var failure *store.Error
	if errors.As(err, &failure) && (failure.Status == http.StatusForbidden || failure.Status == http.StatusNotFound) {
		return unauthorizedPlanRevisionFixture
	}
	t.Fatal(err)
	return ""
}
