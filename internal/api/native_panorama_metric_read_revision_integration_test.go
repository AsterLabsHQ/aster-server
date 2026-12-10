package api_test

import (
	"testing"

	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/metricsfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/viewskit"
)

func readPanoramaQueryRevision(t *testing.T, repo *projectfixture.World, actor testworld.Actor, viewID string,
	query viewskit.PanoramaMetricQueryInput,
) metricsfixture.PanoramaReadRevision {
	t.Helper()
	result, err := repo.Metrics.QueryPanoramaMetrics(t.Context(), viewFixtureMetricCaller(t, actor), viewID, query)
	must(t, err)
	return result.ViewRevision
}

func readPanoramaChartRevision(t *testing.T, repo *projectfixture.World, actor testworld.Actor, viewID, chartID string) metricsfixture.PanoramaReadRevision {
	t.Helper()
	result, err := repo.Metrics.QueryPanoramaMetricChart(t.Context(), viewFixtureMetricCaller(t, actor), viewID, chartID)
	must(t, err)
	return result.ViewRevision
}
