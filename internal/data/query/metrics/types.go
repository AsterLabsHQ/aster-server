// Package metrics implements read-only metric queries, drilldowns, snapshot reads,
// and CSV exports across panorama views, project views, metric boards, and work item detail charts.
package metrics

import (
	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
)

var configIdentifier = validate.ConfigIdentifierPattern

const (
	MaxPanoramaSources = panoramaquery.MaxSources

	maxPanoramaMetricMeasures       = 8
	maxPanoramaMetricDimensions     = 4
	maxPanoramaMetricBuckets        = 200
	maxPanoramaMetricScalarBytes    = 4096
	maxPanoramaMetricTeams          = 20
	maxPanoramaMetricAllocationDays = 3660
	maxPanoramaMetricObjects        = 5000
	maxMetricSnapshotRecords        = 10000
	maxRecordExportBytes            = 10 * 1024 * 1024

	panoramaMetricObjectWorkItem                 = "work_item"
	panoramaMetricObjectNode                     = "node"
	panoramaMetricObjectSubtask                  = "subtask"
	panoramaMetricObjectNodePersonalPlan         = "node_personal_plan"
	panoramaMetricObjectNodePersonalWorkload     = "node_personal_workload"
	panoramaMetricObjectNodeTeamWorkload         = "node_team_workload"
	panoramaMetricObjectWorkItemPersonalWorkload = "work_item_personal_workload"
	panoramaMetricObjectWorkItemTeamWorkload     = "work_item_team_workload"
	panoramaMetricObjectNodeContributor          = "node_contributor"
	panoramaMetricObjectSubtaskContributor       = "subtask_contributor"

	panoramaMetricActualMinutes = "actualMinutes"
	panoramaMetricMemberID      = "memberId"
	panoramaMetricEntryCount    = "entryCount"

	metricChartPanoramaViewOwner = "panorama_view"
	metricChartProjectViewOwner  = "project_view"
	metricChartBoardOwner        = "metric_board"
	metricChartDetailOwner       = "work_item_type_detail"

	metricChartLiveMode     = "live"
	metricChartSnapshotMode = "snapshot"

	metricBoardSourceProject      = "project"
	metricBoardSourceCrossProject = "cross_project"
	metricBoardSourceProjectView  = "project_view"
	metricBoardSourcePanoramaView = "panorama_view"

	projectDetailMetricHierarchyChildren = "hierarchy_children"
	projectDetailMetricRelation          = "relation"
	projectDetailMetricNodeSubtasks      = "node_subtasks"

	recordQueryCreatedDesc = "created_desc"
	recordQueryCreatedAsc  = "created_asc"
	recordQueryTitleAsc    = "title_asc"
	recordQueryTitleDesc   = "title_desc"
)

// queryCaller adds the holiday reader used inside a reporting transaction.
type queryCaller struct {
	metricsquery.Caller
	regionalHolidays querypanorama.RegionalHolidayReader
}

func (c queryCaller) isApplication() bool {
	return c.Subject.Kind() == authz.Installation
}

func (c queryCaller) tenantID() string {
	return c.Subject.TenantID()
}

func (c queryCaller) memberID() string {
	if c.Subject.Kind() != authz.Member {
		return ""
	}
	return c.Subject.MemberID()
}

func (c queryCaller) appID() string {
	return c.Subject.ApplicationID()
}

func (c queryCaller) installationID() string {
	return c.Subject.InstallationID()
}

func (c queryCaller) panoramaCaller() querypanorama.Caller {
	return querypanorama.Caller{
		Subject:                 c.Subject,
		InstallationTokenDigest: c.InstallationTokenDigest,
	}
}

func (c queryCaller) viewsCaller() viewsquery.Caller {
	return viewsquery.Caller{
		Subject:                 c.Subject,
		InstallationTokenDigest: c.InstallationTokenDigest,
	}
}

type (
	RecordQueryFilter         = panoramaquery.RecordQueryFilter
	PanoramaMetricDateRange   = viewsmodel.PanoramaMetricDateRange
	PanoramaViewSource        = querypanorama.ViewSource
	PanoramaViewColumn        = querypanorama.ViewColumn
	PanoramaViewColumnMapping = querypanorama.ViewColumnMapping
	PanoramaViewOperations    = querypanorama.ViewOperations
	PanoramaViewRecordRef     = querypanorama.ViewRecordRef
)

// ValidMetricChartSnapshotID reports whether id is a canonical UUIDv7 snapshot identifier.
func ValidMetricChartSnapshotID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}

func validPlanningTeamID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func validDefinitionIDs(ids []string, limit int) bool {
	return validate.ValidDefinitionIDs(ids, limit)
}

// PanoramaMetricMeasure specifies one base aggregate or derived formula measure.
type PanoramaMetricMeasure = viewsmodel.PanoramaMetricMeasure

// PanoramaMetricFormula defines binary arithmetic over measures or decimal constants.
type PanoramaMetricFormula = viewsmodel.PanoramaMetricFormula

// PanoramaMetricFormulaOperand references either another measure ID or a decimal literal.
type PanoramaMetricFormulaOperand = viewsmodel.PanoramaMetricFormulaOperand

// storedMetricChart also carries unpublished source settings needed to evaluate the chart.
type storedMetricChart struct {
	metricsquery.MetricChart
	board               *metricBoardChartSettings
	panoramaPublication *panoramaMetricSourcePublication
}

// MetricChartSort specifies chart bucket ordering.
type MetricChartSort = viewsmodel.MetricChartSort

// MetricChartPivot specifies row and column dimension axes for pivot charts.
type MetricChartPivot = viewsmodel.MetricChartPivot

// MetricChartPivotCell holds one cell in a pivot chart projection.
type MetricChartPivotCell = viewsmodel.MetricChartPivotCell

// Internal board / publication / detail source structures matching stored JSON definitions.
type (
	MetricBoardTypeFilter  = viewsmodel.MetricBoardTypeFilter
	MetricBoardFilters     = viewsmodel.MetricBoardFilters
	MetricBoardChartSource = viewsmodel.MetricBoardChartSource
)

type metricBoardChartSettings struct {
	Source MetricBoardChartSource `json:"source"`
	Layout []byte                 `json:"-"`
}

type panoramaMetricSourcePublication struct {
	DefaultBindings   viewsmodel.ColumnBindings `json:"defaultBindings,omitempty"`
	Sort              string                    `json:"sort"`
	Scope             string                    `json:"scope,omitempty"`
	Sources           []PanoramaViewSource      `json:"sources"`
	Columns           []PanoramaViewColumn      `json:"columns,omitempty"`
	ColumnKinds       map[string]string         `json:"columnKinds,omitempty"`
	DefaultOperations *PanoramaViewOperations   `json:"defaultOperations,omitempty"`
}
