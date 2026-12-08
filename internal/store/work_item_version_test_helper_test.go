package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func currentWorkItemRevision(t *testing.T, repo *store.Store, principal store.Principal, projectID, recordID string) store.WorkItemRevision {
	t.Helper()
	item, err := readWorkItemRecord(repo, t.Context(), principal, projectID, recordID)
	must(t, err)
	if !item.WorkItemRevision.Valid() {
		t.Fatalf("no valid work item revision for %s", recordID)
	}
	return item.WorkItemRevision
}
