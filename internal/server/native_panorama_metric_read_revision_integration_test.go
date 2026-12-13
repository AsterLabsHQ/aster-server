package server_test

import (
	"testing"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func readPanoramaQueryRevision(t *testing.T, repo *projectfixture.World, actor testworld.Actor, viewID string,
	query viewsmodel.PanoramaMetricQueryInput,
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
