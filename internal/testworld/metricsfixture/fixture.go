// Package metricsfixture connects integration tests to the production
// metrics query service without giving legacy packages a production dependency.
package metricsfixture

import (
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/notificationkit"
	platformdb "ones.local/backend/internal/platform/db"
	querymetrics "ones.local/backend/internal/query/metrics"
)

type (
	Service                               = querymetrics.Service
	Caller                                = querymetrics.Caller
	MetricChartRef                        = notificationkit.MetricChartRef
	MetricChartSnapshotSummary            = notificationkit.MetricChartSnapshotSummary
	PanoramaReadRevision                  = querymetrics.PanoramaReadRevision
	ProjectViewReadRevision               = querymetrics.ProjectViewReadRevision
	WorkItemRevision                      = querymetrics.WorkItemRevision
	RecordQueryFilter                     = querymetrics.RecordQueryFilter
	PanoramaMetricDateRange               = querymetrics.PanoramaMetricDateRange
	PanoramaMetricQueryInput              = querymetrics.PanoramaMetricQueryInput
	PanoramaMetricDimension               = querymetrics.PanoramaMetricDimension
	PanoramaMetricMeasure                 = querymetrics.PanoramaMetricMeasure
	PanoramaMetricFormula                 = querymetrics.PanoramaMetricFormula
	PanoramaMetricFormulaOperand          = querymetrics.PanoramaMetricFormulaOperand
	PanoramaMetricBucket                  = querymetrics.PanoramaMetricBucket
	PanoramaMetricResult                  = querymetrics.PanoramaMetricResult
	ProjectViewMetricResult               = querymetrics.ProjectViewMetricResult
	MetricBoardChartResult                = querymetrics.MetricBoardChartResult
	RecordDetailMetricChartResult         = querymetrics.RecordDetailMetricChartResult
	PanoramaMetricDrilldownInput          = querymetrics.PanoramaMetricDrilldownInput
	ProjectViewMetricDrilldownInput       = querymetrics.ProjectViewMetricDrilldownInput
	MetricBoardChartDrilldownInput        = querymetrics.MetricBoardChartDrilldownInput
	RecordDetailMetricChartDrilldownInput = querymetrics.RecordDetailMetricChartDrilldownInput
	PanoramaMetricObjectItem              = querymetrics.PanoramaMetricObjectItem
	PanoramaMetricDrilldownItem           = querymetrics.PanoramaMetricDrilldownItem
	PanoramaMetricDrilldownPage           = querymetrics.PanoramaMetricDrilldownPage
	ProjectViewMetricDrilldownPage        = querymetrics.ProjectViewMetricDrilldownPage
	MetricBoardChartDrilldownPage         = querymetrics.MetricBoardChartDrilldownPage
	RecordDetailMetricChartDrilldownPage  = querymetrics.RecordDetailMetricChartDrilldownPage
	MetricChart                           = querymetrics.MetricChart
	MetricChartOwner                      = querymetrics.MetricChartOwner
	MetricChartDisplay                    = querymetrics.MetricChartDisplay
	MetricChartSort                       = querymetrics.MetricChartSort
	MetricChartPivot                      = querymetrics.MetricChartPivot
	MetricChartPivotResult                = querymetrics.MetricChartPivotResult
	MetricChartPivotCell                  = querymetrics.MetricChartPivotCell
	MetricChartSnapshot                   = querymetrics.MetricChartSnapshot
	MetricChartSnapshotResult             = querymetrics.MetricChartSnapshotResult
	ExportResult                          = querymetrics.ExportResult
)

func New(conn *sql.DB) *Service {
	return querymetrics.NewService(platformdb.NewTxManager(conn))
}

func ValidPanoramaReadRevision(rev PanoramaReadRevision) bool {
	return querymetrics.ValidPanoramaReadRevision(rev)
}

func MemberSubjectCaller(subject authz.Subject) Caller {
	return querymetrics.MemberCaller(subject)
}

func InstallationSubjectCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return querymetrics.InstallationCaller(subject, tokenDigest)
}

func MemberCaller(tenantID, memberID string) (Caller, error) {
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err != nil {
		return Caller{}, err
	}
	return querymetrics.MemberCaller(subject), nil
}

func InstallationCaller(tenantID, appID, installationID string, tokenDigest [32]byte) (Caller, error) {
	subject, err := authz.NewInstallationSubject(tenantID, appID, installationID)
	if err != nil {
		return Caller{}, err
	}
	return querymetrics.InstallationCaller(subject, tokenDigest), nil
}
