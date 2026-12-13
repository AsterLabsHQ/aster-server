package server_test

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSearchReindexProjectAndDatabaseOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	count := func(projectID string) int {
		t.Helper()
		var result int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM search_documents
			WHERE ($1='' OR project_id=$1)`, projectID).Scan(&result))
		return result
	}
	projectCount := count(schema.DemoProjectID)
	if projectCount < 2 {
		t.Fatalf("seeded search documents: %d", projectCount)
	}
	_, err := db.ExecContext(ctx, `DELETE FROM search_documents`)
	must(t, err)
	for range 2 {
		result, err := repo.SearchWrite.ReindexSearch(ctx, schema.DemoProjectID)
		must(t, err)
		if result.Projects != 1 || result.Records == 0 || count(schema.DemoProjectID) != projectCount {
			t.Fatalf("unexpected project reconstruction %+v", result)
		}
	}
	_, err = db.ExecContext(ctx, `DELETE FROM search_documents`)
	must(t, err)
	result, err := repo.SearchWrite.ReindexSearch(ctx, "")
	must(t, err)
	if result.Projects == 0 || count("") < projectCount {
		t.Fatalf("unexpected database reconstruction %+v", result)
	}
	_, err = repo.SearchWrite.ReindexSearch(ctx, "missing-search-project")
	requireViewStatus(t, err, 404)
}
