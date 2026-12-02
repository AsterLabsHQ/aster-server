package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func readPanoramaQueryRevision(t *testing.T, repo *store.Store, actor store.Principal, viewID string,
	query store.PanoramaMetricQueryInput,
) store.PanoramaReadRevision {
	t.Helper()
	result, err := repo.QueryPanoramaMetrics(t.Context(), actor, viewID, query)
	must(t, err)
	return result.ViewRevision
}

func readPanoramaChartRevision(t *testing.T, repo *store.Store, actor store.Principal, viewID, chartID string) store.PanoramaReadRevision {
	t.Helper()
	result, err := repo.QueryPanoramaMetricChart(t.Context(), actor, viewID, chartID)
	must(t, err)
	return result.ViewRevision
}
