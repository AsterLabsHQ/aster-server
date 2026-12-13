// Package metricsfixture connects integration tests to the production
// metrics query service without giving legacy packages a production dependency.
package metricsfixture

import (
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
)

type (
	Service                               = querymetrics.Service
	Caller                                = metricsquery.Caller
	MetricChartRef                        = notificationmodel.MetricChartRef
	MetricChartSnapshotSummary            = notificationmodel.MetricChartSnapshotSummary
	PanoramaReadRevision                  = metricsquery.PanoramaReadRevision
	ProjectViewReadRevision               = metricsquery.ProjectViewReadRevision
	WorkItemRevision                      = metricsquery.WorkItemRevision
	RecordQueryFilter                     = querymetrics.RecordQueryFilter
	PanoramaMetricDateRange               = querymetrics.PanoramaMetricDateRange
	PanoramaMetricQueryInput              = metricsquery.PanoramaMetricQueryInput
	PanoramaMetricDimension               = metricsquery.PanoramaMetricDimension
	PanoramaMetricMeasure                 = querymetrics.PanoramaMetricMeasure
	PanoramaMetricFormula                 = querymetrics.PanoramaMetricFormula
	PanoramaMetricFormulaOperand          = querymetrics.PanoramaMetricFormulaOperand
	PanoramaMetricBucket                  = metricsquery.PanoramaMetricBucket
	PanoramaMetricResult                  = metricsquery.PanoramaMetricResult
	ProjectViewMetricResult               = metricsquery.ProjectViewMetricResult
	MetricBoardChartResult                = metricsquery.MetricBoardChartResult
	RecordDetailMetricChartResult         = metricsquery.RecordDetailMetricChartResult
	PanoramaMetricDrilldownInput          = metricsquery.PanoramaMetricDrilldownInput
	ProjectViewMetricDrilldownInput       = metricsquery.ProjectViewMetricDrilldownInput
	MetricBoardChartDrilldownInput        = metricsquery.MetricBoardChartDrilldownInput
	RecordDetailMetricChartDrilldownInput = metricsquery.RecordDetailMetricChartDrilldownInput
	PanoramaMetricObjectItem              = metricsquery.PanoramaMetricObjectItem
	PanoramaMetricDrilldownItem           = metricsquery.PanoramaMetricDrilldownItem
	PanoramaMetricDrilldownPage           = metricsquery.PanoramaMetricDrilldownPage
	ProjectViewMetricDrilldownPage        = metricsquery.ProjectViewMetricDrilldownPage
	MetricBoardChartDrilldownPage         = metricsquery.MetricBoardChartDrilldownPage
	RecordDetailMetricChartDrilldownPage  = metricsquery.RecordDetailMetricChartDrilldownPage
	MetricChart                           = metricsquery.MetricChart
	MetricChartOwner                      = metricsquery.MetricChartOwner
	MetricChartDisplay                    = metricsquery.MetricChartDisplay
	MetricChartSort                       = querymetrics.MetricChartSort
	MetricChartPivot                      = querymetrics.MetricChartPivot
	MetricChartPivotResult                = metricsquery.MetricChartPivotResult
	MetricChartPivotCell                  = querymetrics.MetricChartPivotCell
	MetricChartSnapshot                   = metricsquery.MetricChartSnapshot
	MetricChartSnapshotResult             = metricsquery.MetricChartSnapshotResult
	ExportResult                          = metricsquery.ExportResult
)

func New(conn *sql.DB) *Service {
	return querymetrics.NewService(platformdb.NewTxManager(conn))
}

func ValidPanoramaReadRevision(rev PanoramaReadRevision) bool {
	return metricsquery.ValidPanoramaReadRevision(rev)
}

func MemberSubjectCaller(subject authz.Subject) Caller {
	return metricsquery.MemberCaller(subject)
}

func InstallationSubjectCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return metricsquery.InstallationCaller(subject, tokenDigest)
}

func MemberCaller(tenantID, memberID string) (Caller, error) {
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err != nil {
		return Caller{}, err
	}
	return metricsquery.MemberCaller(subject), nil
}

func InstallationCaller(tenantID, appID, installationID string, tokenDigest [32]byte) (Caller, error) {
	subject, err := authz.NewInstallationSubject(tenantID, appID, installationID)
	if err != nil {
		return Caller{}, err
	}
	return metricsquery.InstallationCaller(subject, tokenDigest), nil
}
