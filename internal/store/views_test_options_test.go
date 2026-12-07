package store

import (
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/testworld/viewsfixture"
)

func init() {
	defaultTestViewsWriter = viewsfixture.Writer()
}

// ViewsServiceForTest composes the production views domain service bound to
// repo's database pool and holiday reader for store integration tests.
func ViewsServiceForTest(repo *Store) *viewsfixture.Service {
	return viewsfixture.New(repo.db, ViewsCollaborators(repo.regionalHolidays))
}

// ViewsDBForTest exposes the underlying database pool for test fixtures.
func ViewsDBForTest(repo *Store) *sql.DB {
	return repo.db
}

func encodeMetricChartQuery(query PanoramaMetricQueryInput, publication *panoramaMetricSourcePublication) ([]byte, error) {
	definition, err := json.Marshal(metricChartQueryData{PanoramaMetricQueryInput: query, PanoramaPublication: publication})
	if err == nil && len(definition) > maxProjectDefinitionBytes {
		return nil, invalid("invalid_metric_chart", "单个指标图表配置最多 1 MiB")
	}
	return definition, err
}
