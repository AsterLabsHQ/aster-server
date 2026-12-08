package store_test

import (
	"errors"
	"testing"

	"ones.local/backend/internal/store"
)

// Permission-negative fixtures still submit a well-formed precondition when
// the actor has no authorized projection of the target.
const unmatchedWorkItemRevision store.WorkItemRevision = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"

func lifecycleFixtureRevision(t *testing.T, repo *store.Store, principal store.Principal, projectID, recordID string) store.WorkItemRevision {
	t.Helper()
	if principal.IsApplication() {
		return unmatchedWorkItemRevision
	}
	ctx := t.Context()
	current, err := readWorkItemRecord(repo, ctx, principal, projectID, recordID)
	if err == nil {
		if !current.WorkItemRevision.Valid() {
			t.Fatalf("active work item has no valid revision: %s", recordID)
		}
		return current.WorkItemRevision
	}
	requireLifecycleFixtureDomainError(t, err)
	cursor := ""
	for {
		page, err := readWorkItemArchivedRecords(repo, ctx, principal, projectID, store.RecordPageQuery{Cursor: cursor})
		if err != nil {
			requireLifecycleFixtureDomainError(t, err)
			return unmatchedWorkItemRevision
		}
		for _, row := range page.Items {
			if row.ID == recordID {
				if !row.WorkItemRevision.Valid() {
					t.Fatalf("archived work item has no valid revision: %s", recordID)
				}
				return row.WorkItemRevision
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			return unmatchedWorkItemRevision
		}
	}
}

func recycleFixtureRevision(t *testing.T, repo *store.Store, principal store.Principal, projectID, recordID string) store.WorkItemRevision {
	t.Helper()
	cursor := ""
	for {
		page, err := readWorkItemRecycleBin(repo, t.Context(), principal, projectID, store.RecordPageQuery{Cursor: cursor})
		if err != nil {
			requireLifecycleFixtureDomainError(t, err)
			return unmatchedWorkItemRevision
		}
		for _, row := range page.Items {
			if row.ID == recordID {
				return row.Revision
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			return unmatchedWorkItemRevision
		}
	}
}

func requireLifecycleFixtureDomainError(t *testing.T, err error) {
	t.Helper()
	var domain *store.Error
	if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
		t.Fatal(err)
	}
}
