package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func readPanoramaQueryRevision(t *testing.T, repo *store.Store, actor store.Principal, viewID string,
	query store.PanoramaMetricQueryInput,
) metricsfixture.PanoramaReadRevision {
	t.Helper()
	result, err := queryPanoramaMetrics(repo, t.Context(), actor, viewID, query)
	must(t, err)
	return result.ViewRevision
}

func readPanoramaChartRevision(t *testing.T, repo *store.Store, actor store.Principal, viewID, chartID string) metricsfixture.PanoramaReadRevision {
	t.Helper()
	result, err := queryPanoramaMetricChart(repo, t.Context(), actor, viewID, chartID)
	must(t, err)
	return result.ViewRevision
}
