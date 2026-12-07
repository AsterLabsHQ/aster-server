package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func TestSearchReindexProjectAndDatabaseOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newSearchTestStore(db)
	count := func(projectID string) int {
		t.Helper()
		var result int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM search_documents
			WHERE ($1='' OR project_id=$1)`, projectID).Scan(&result))
		return result
	}
	projectCount := count(store.DemoProjectID)
	if projectCount < 2 {
		t.Fatalf("seeded search documents: %d", projectCount)
	}
	_, err := db.ExecContext(ctx, `DELETE FROM search_documents`)
	must(t, err)
	for range 2 {
		result, err := reindexSearch(repo, ctx, store.DemoProjectID)
		must(t, err)
		if result.Projects != 1 || result.Records == 0 || count(store.DemoProjectID) != projectCount {
			t.Fatalf("unexpected project reconstruction %+v", result)
		}
	}
	_, err = db.ExecContext(ctx, `DELETE FROM search_documents`)
	must(t, err)
	result, err := reindexSearch(repo, ctx, "")
	must(t, err)
	if result.Projects == 0 || count("") < projectCount {
		t.Fatalf("unexpected database reconstruction %+v", result)
	}
	_, err = reindexSearch(repo, ctx, "missing-search-project")
	requireStatus(t, err, 404)
}
