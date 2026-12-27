package metrics

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// Caller identifies the authenticated principal executing a metric query.
type Caller struct {
	Subject                 authz.Subject
	InstallationTokenDigest [32]byte
}

// MemberCaller wraps a member subject for metric queries.
func MemberCaller(subject authz.Subject) Caller {
	return Caller{Subject: subject}
}

// InstallationCaller wraps an application installation subject and the SHA-256
// digest of its presented bearer credential.
func InstallationCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return Caller{Subject: subject, InstallationTokenDigest: tokenDigest}
}

// Shared type aliases across panorama, views, and notification models.
type (
	MetricChartRef             = notificationmodel.MetricChartRef
	MetricChartSnapshotSummary = notificationmodel.MetricChartSnapshotSummary
	PanoramaReadRevision       = panoramaquery.ReadRevision
	ProjectViewReadRevision    = viewsquery.ProjectViewReadRevision
	WorkItemRevision           = panoramaquery.WorkItemRevision
	PanoramaViewItem           = panoramaquery.ViewItem
)

// ValidMetricChartID reports whether id is a canonical UUIDv7 chart identifier.
func ValidMetricChartID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}

// ValidMetricBoardID reports whether id is a canonical UUIDv7 board identifier.
func ValidMetricBoardID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}

// ValidWorkItemID reports whether id is a canonical UUIDv7 work item identifier.
func ValidWorkItemID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}

// ValidPanoramaReadRevision reports whether revision is a canonical 64-char lowercase hex SHA-256.
func ValidPanoramaReadRevision(revision PanoramaReadRevision) bool {
	raw, err := hex.DecodeString(string(revision))
	return err == nil && len(raw) == sha256.Size && hex.EncodeToString(raw) == string(revision)
}

// ValidProjectViewReadRevision reports whether revision is a canonical 64-char lowercase hex SHA-256.
func ValidProjectViewReadRevision(revision ProjectViewReadRevision) bool {
	return viewsquery.ValidProjectViewReadRevision(revision)
}

// PanoramaMetricQueryInput specifies grouping, measures, filters, and object options for a metric query.
type PanoramaMetricQueryInput = viewsmodel.PanoramaMetricQueryInput

// PanoramaMetricDimension specifies one grouping dimension ("project", mapped "column", or work item "property").
type PanoramaMetricDimension = viewsmodel.PanoramaMetricDimension

// PanoramaMetricBucket holds one grouped aggregate row.
type PanoramaMetricBucket = viewsmodel.PanoramaMetricBucket

type MetricViewRevision interface {
	int64 | PanoramaReadRevision | ProjectViewReadRevision
}

type MetricResult[V MetricViewRevision] struct {
	Snapshot           *MetricChartSnapshotSummary `json:"snapshot,omitempty"`
	ViewRevision       V                           `json:"viewRevision"`
	ChartRevision      int64                       `json:"chartRevision,omitempty"`
	Buckets            []PanoramaMetricBucket      `json:"buckets"`
	Pivot              *MetricChartPivotResult     `json:"pivot,omitempty"`
	PermissionFiltered bool                        `json:"permissionFiltered,omitempty"`
}

// PanoramaMetricResult is the result of a panorama ad-hoc or saved chart metric query.
type PanoramaMetricResult = MetricResult[PanoramaReadRevision]

// ProjectViewMetricResult is the result of a project view chart query or preview.
type ProjectViewMetricResult = MetricResult[ProjectViewReadRevision]

// MetricBoardChartResult is the result of a metric board chart query or preview.
type MetricBoardChartResult struct {
	Snapshot           *MetricChartSnapshotSummary `json:"snapshot,omitempty"`
	BoardRevision      int64                       `json:"boardRevision"`
	ChartRevision      int64                       `json:"chartRevision,omitempty"`
	SourceRevision     string                      `json:"sourceRevision"`
	Buckets            []PanoramaMetricBucket      `json:"buckets"`
	Pivot              *MetricChartPivotResult     `json:"pivot,omitempty"`
	PermissionFiltered bool                        `json:"permissionFiltered,omitempty"`
}

// RecordDetailMetricChartResult is the result of a work item detail metric chart query.
type RecordDetailMetricChartResult struct {
	Snapshot           *MetricChartSnapshotSummary `json:"snapshot,omitempty"`
	DefinitionRevision int64                       `json:"definitionRevision"`
	RecordRevision     WorkItemRevision            `json:"recordRevision"`
	ChartRevision      int64                       `json:"chartRevision"`
	Buckets            []PanoramaMetricBucket      `json:"buckets"`
	Pivot              *MetricChartPivotResult     `json:"pivot,omitempty"`
	PermissionFiltered bool                        `json:"permissionFiltered,omitempty"`
}

type MetricDrilldownInput[V MetricViewRevision] struct {
	Query         *PanoramaMetricQueryInput `json:"query,omitempty"`
	Keys          []*string                 `json:"keys"`
	MeasureID     string                    `json:"measureId"`
	ViewRevision  V                         `json:"viewRevision"`
	ChartRevision int64                     `json:"chartRevision,omitempty"`
	Limit         int                       `json:"limit,omitempty"`
	Cursor        string                    `json:"cursor,omitempty"`
}

// PanoramaMetricDrilldownInput specifies parameters for panorama ad-hoc or saved chart drilldowns.
type PanoramaMetricDrilldownInput = MetricDrilldownInput[PanoramaReadRevision]

// ProjectViewMetricDrilldownInput specifies parameters for saved project view chart drilldowns.
type ProjectViewMetricDrilldownInput = MetricDrilldownInput[ProjectViewReadRevision]

// MetricBoardChartDrilldownInput specifies parameters for metric board chart drilldowns.
type MetricBoardChartDrilldownInput struct {
	Keys           []*string `json:"keys"`
	MeasureID      string    `json:"measureId"`
	BoardRevision  int64     `json:"boardRevision"`
	ChartRevision  int64     `json:"chartRevision"`
	SourceRevision string    `json:"sourceRevision"`
	Limit          int       `json:"limit,omitempty"`
	Cursor         string    `json:"cursor,omitempty"`
}

// RecordDetailMetricChartDrilldownInput specifies parameters for work item detail chart drilldowns.
type RecordDetailMetricChartDrilldownInput struct {
	Keys               []*string        `json:"keys"`
	MeasureID          string           `json:"measureId"`
	DefinitionRevision int64            `json:"definitionRevision"`
	RecordRevision     WorkItemRevision `json:"recordRevision"`
	ChartRevision      int64            `json:"chartRevision"`
	Limit              int              `json:"limit,omitempty"`
	Cursor             string           `json:"cursor,omitempty"`
}

// PanoramaMetricObjectItem describes an expanded child/schedule/contributor object in a drilldown item.
type PanoramaMetricObjectItem struct {
	Kind             string  `json:"kind"`
	ID               string  `json:"id"`
	ParentRecordID   string  `json:"parentRecordId"`
	Name             string  `json:"name"`
	Status           string  `json:"status"`
	EstimatedMinutes *int    `json:"estimatedMinutes,omitempty"`
	PlannedStartDate string  `json:"plannedStartDate,omitempty"`
	PlannedDueDate   string  `json:"plannedDueDate,omitempty"`
	AllocatedMinutes *string `json:"allocatedMinutes,omitempty"`
	ActualMinutes    *int64  `json:"actualMinutes,omitempty"`
	MemberID         string  `json:"memberId,omitempty"`
	EntryCount       *int64  `json:"entryCount,omitempty"`
}

// PanoramaMetricDrilldownItem is one row in a metric drilldown response page.
type PanoramaMetricDrilldownItem struct {
	PanoramaViewItem
	Contribution  string                    `json:"contribution,omitempty"`
	Contributions map[string]string         `json:"contributions,omitempty"`
	Object        *PanoramaMetricObjectItem `json:"object,omitempty"`
}

type MetricDrilldownPage[V MetricViewRevision] struct {
	Items              []PanoramaMetricDrilldownItem `json:"items"`
	ViewRevision       V                             `json:"viewRevision"`
	ChartRevision      int64                         `json:"chartRevision,omitempty"`
	NextCursor         string                        `json:"nextCursor,omitempty"`
	PermissionFiltered bool                          `json:"permissionFiltered,omitempty"`
}

// PanoramaMetricDrilldownPage is the paginated drilldown result for panorama metrics and saved charts.
type PanoramaMetricDrilldownPage = MetricDrilldownPage[PanoramaReadRevision]

// ProjectViewMetricDrilldownPage is the paginated drilldown result for saved project view charts.
type ProjectViewMetricDrilldownPage = MetricDrilldownPage[ProjectViewReadRevision]

// MetricBoardChartDrilldownPage is the paginated drilldown result for metric board charts.
type MetricBoardChartDrilldownPage struct {
	Items              []PanoramaMetricDrilldownItem `json:"items"`
	BoardRevision      int64                         `json:"boardRevision"`
	ChartRevision      int64                         `json:"chartRevision"`
	SourceRevision     string                        `json:"sourceRevision"`
	NextCursor         string                        `json:"nextCursor,omitempty"`
	PermissionFiltered bool                          `json:"permissionFiltered,omitempty"`
}

// RecordDetailMetricChartDrilldownPage is the paginated drilldown result for work item detail charts.
type RecordDetailMetricChartDrilldownPage struct {
	Items              []PanoramaMetricDrilldownItem `json:"items"`
	DefinitionRevision int64                         `json:"definitionRevision"`
	RecordRevision     WorkItemRevision              `json:"recordRevision"`
	ChartRevision      int64                         `json:"chartRevision"`
	NextCursor         string                        `json:"nextCursor,omitempty"`
	PermissionFiltered bool                          `json:"permissionFiltered,omitempty"`
}

// MetricChartOwner identifies the resource owning a metric chart.
type MetricChartOwner = viewsmodel.MetricChartOwner

// MetricChart describes a saved or published detail metric chart.
type MetricChart struct {
	ID         string                    `json:"id"`
	Name       string                    `json:"name"`
	Owner      MetricChartOwner          `json:"owner"`
	Revision   int64                     `json:"revision"`
	Query      *PanoramaMetricQueryInput `json:"query,omitempty"`
	Display    *MetricChartDisplay       `json:"display,omitempty"`
	Available  bool                      `json:"available"`
	UpdateMode string                    `json:"updateMode"`
}

// MetricChartDisplay specifies chart presentation, sorting, TopN, and pivot layout.
type MetricChartDisplay = viewsmodel.MetricChartDisplay

// MetricChartPivotResult holds projected row/column axis tuples and cells for a pivot chart.
type MetricChartPivotResult = viewsmodel.MetricChartPivotResult

// MetricChartSnapshotResult stores captured buckets, optional pivot, and display settings.
type MetricChartSnapshotResult = viewsmodel.MetricChartSnapshotResult

// MetricChartSnapshot describes a captured metric chart snapshot and its availability.
type MetricChartSnapshot struct {
	MetricChartSnapshotSummary
	Chart     MetricChartRef             `json:"chart"`
	Available bool                       `json:"available"`
	Result    *MetricChartSnapshotResult `json:"result,omitempty"`
}

// ExportResult holds an encoded CSV attachment and exported bucket count.
type ExportResult struct {
	CSV   []byte
	Count int
}

// FlowMetricsQueryInput specifies the space-scoped project/type filter, local
// date range, and bucket granularity for a flow metrics query.
type FlowMetricsQueryInput struct {
	ProjectIDs  []string `json:"projectIds"`
	TypeIDs     []string `json:"typeIds,omitempty"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	Granularity string   `json:"granularity"`
}

// FlowMetricsBucket holds point-in-time status counts at bucket end and
// completions whose latest entry into done fell within the bucket.
type FlowMetricsBucket struct {
	Start      string `json:"start"`
	End        string `json:"end"`
	Todo       int64  `json:"todo"`
	InProgress int64  `json:"inProgress"`
	Done       int64  `json:"done"`
	Completed  int64  `json:"completed"`
}

// FlowMetricsDurationStats holds summary duration statistics in hours.
// Fields are nil (JSON null) when no completed items contribute samples.
type FlowMetricsDurationStats struct {
	Average *float64 `json:"average"`
	P50     *float64 `json:"p50"`
	P85     *float64 `json:"p85"`
}

// FlowMetricsCycle summarizes lead time and cycle time across completed items
// in the queried window.
type FlowMetricsCycle struct {
	Count      int64                    `json:"count"`
	LeadHours  FlowMetricsDurationStats `json:"leadHours"`
	CycleHours FlowMetricsDurationStats `json:"cycleHours"`
}

// FlowMetricsResult is the response of POST /open/v1/spaces/{spaceId}/flow-metrics:query.
type FlowMetricsResult struct {
	TimeZone       string              `json:"timeZone"`
	Buckets        []FlowMetricsBucket `json:"buckets"`
	Cycle          FlowMetricsCycle    `json:"cycle"`
	SyntheticItems int64               `json:"syntheticItems"`
	CurrentThrough *time.Time          `json:"currentThrough"`
}
