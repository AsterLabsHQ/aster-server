package store_test

import (
	"context"
	"encoding/json"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func metricsTestService(repo *store.Store) *metricsfixture.Service {
	return metricsfixture.New(store.OpenPlatformDBForTest(repo))
}

func metricsTestCaller(actor store.Principal) metricsfixture.Caller {
	if actor.IsApplication() {
		bearer, err := actor.InstallationBearer()
		if err != nil {
			instID := actor.InstallationID
			if instID == "" {
				instID = "missing-installation"
			}
			if sub, subErr := authz.NewInstallationSubject(actor.TenantID, actor.AppID, instID); subErr == nil {
				return metricsfixture.InstallationSubjectCaller(sub, [32]byte{1})
			}
			return metricsfixture.Caller{InstallationTokenDigest: [32]byte{1}}
		}
		return metricsfixture.InstallationSubjectCaller(bearer.Subject(), bearer.TokenDigest())
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return metricsfixture.Caller{}
	}
	return metricsfixture.MemberSubjectCaller(subject)
}

func convertMetricsValue[T any](src any) T {
	if typed, ok := src.(T); ok {
		return typed
	}
	var out T
	raw, err := json.Marshal(src)
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(err)
	}
	return out
}

func queryPanoramaMetrics(repo *store.Store, ctx context.Context, actor store.Principal, viewID string, input any) (metricsfixture.PanoramaMetricResult, error) {
	return metricsTestService(repo).QueryPanoramaMetrics(ctx, metricsTestCaller(actor), viewID, convertMetricsValue[metricsfixture.PanoramaMetricQueryInput](input))
}

func drilldownPanoramaMetrics(repo *store.Store, ctx context.Context, actor store.Principal, viewID string, input metricsfixture.PanoramaMetricDrilldownInput) (metricsfixture.PanoramaMetricDrilldownPage, error) {
	return metricsTestService(repo).DrilldownPanoramaMetrics(ctx, metricsTestCaller(actor), viewID, input)
}

func queryPanoramaMetricChart(repo *store.Store, ctx context.Context, actor store.Principal, viewID, chartID string) (metricsfixture.PanoramaMetricResult, error) {
	return metricsTestService(repo).QueryPanoramaMetricChart(ctx, metricsTestCaller(actor), viewID, chartID)
}

func drilldownPanoramaMetricChart(repo *store.Store, ctx context.Context, actor store.Principal, viewID, chartID string, input metricsfixture.PanoramaMetricDrilldownInput) (metricsfixture.PanoramaMetricDrilldownPage, error) {
	return metricsTestService(repo).DrilldownPanoramaMetricChart(ctx, metricsTestCaller(actor), viewID, chartID, input)
}

func queryProjectViewMetricChart(repo *store.Store, ctx context.Context, actor store.Principal, projectID, viewID, chartID string) (metricsfixture.ProjectViewMetricResult, error) {
	return metricsTestService(repo).QueryProjectViewMetricChart(ctx, metricsTestCaller(actor), projectID, viewID, chartID)
}

func drilldownProjectViewMetricChart(repo *store.Store, ctx context.Context, actor store.Principal, projectID, viewID, chartID string, input metricsfixture.ProjectViewMetricDrilldownInput) (metricsfixture.ProjectViewMetricDrilldownPage, error) {
	return metricsTestService(repo).DrilldownProjectViewMetricChart(ctx, metricsTestCaller(actor), projectID, viewID, chartID, input)
}

func queryMetricBoardChart(repo *store.Store, ctx context.Context, actor store.Principal, boardID, chartID string) (metricsfixture.MetricBoardChartResult, error) {
	return metricsTestService(repo).QueryMetricBoardChart(ctx, metricsTestCaller(actor), boardID, chartID)
}

func drilldownMetricBoardChart(repo *store.Store, ctx context.Context, actor store.Principal, boardID, chartID string, input metricsfixture.MetricBoardChartDrilldownInput) (metricsfixture.MetricBoardChartDrilldownPage, error) {
	return metricsTestService(repo).DrilldownMetricBoardChart(ctx, metricsTestCaller(actor), boardID, chartID, input)
}

func recordDetailMetricCharts(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string) ([]metricsfixture.MetricChart, error) {
	return metricsTestService(repo).RecordDetailMetricCharts(ctx, metricsTestCaller(actor), projectID, recordID)
}

func queryRecordDetailMetricChart(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID, chartID string) (metricsfixture.RecordDetailMetricChartResult, error) {
	return metricsTestService(repo).QueryRecordDetailMetricChart(ctx, metricsTestCaller(actor), projectID, recordID, chartID)
}

func drilldownRecordDetailMetricChart(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID, chartID string, input metricsfixture.RecordDetailMetricChartDrilldownInput) (metricsfixture.RecordDetailMetricChartDrilldownPage, error) {
	return metricsTestService(repo).DrilldownRecordDetailMetricChart(ctx, metricsTestCaller(actor), projectID, recordID, chartID, input)
}

func metricChartSnapshotHistory(repo *store.Store, ctx context.Context, actor store.Principal, ref store.MetricChartRef) ([]metricsfixture.MetricChartSnapshot, error) {
	return metricsTestService(repo).MetricChartSnapshotHistory(ctx, metricsTestCaller(actor), ref)
}

func metricChartSnapshot(repo *store.Store, ctx context.Context, actor store.Principal, snapshotID string) (metricsfixture.MetricChartSnapshot, error) {
	return metricsTestService(repo).MetricChartSnapshot(ctx, metricsTestCaller(actor), snapshotID)
}

func exportMetricChartCSV(repo *store.Store, ctx context.Context, actor store.Principal, ref store.MetricChartRef) (metricsfixture.ExportResult, error) {
	return metricsTestService(repo).ExportMetricChartCSV(ctx, metricsTestCaller(actor), ref)
}

func metricsQueryInput(input store.PanoramaMetricQueryInput) *metricsfixture.PanoramaMetricQueryInput {
	v := convertMetricsValue[metricsfixture.PanoramaMetricQueryInput](input)
	return &v
}
