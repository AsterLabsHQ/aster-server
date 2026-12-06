// Package metrics implements read-only metric queries, drilldowns, snapshot reads,
// and CSV exports across panorama views, project views, metric boards, and work item detail charts.
package metrics

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/notificationkit"
	platformid "ones.local/backend/internal/platform/id"
	querypanorama "ones.local/backend/internal/query/panorama"
	queryviews "ones.local/backend/internal/query/views"
)

var configIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

const (
	MaxPanoramaSources = querypanorama.MaxSources

	maxPanoramaMetricMeasures       = 8
	maxPanoramaMetricDimensions     = 4
	maxPanoramaMetricBuckets        = 200
	maxPanoramaMetricScalarBytes    = 4096
	maxPanoramaMetricTeams          = 20
	maxPanoramaMetricAllocationDays = 3660
	maxPanoramaMetricObjects        = 5000
	maxMetricSnapshotRecords        = 10000
	maxRecordExportBytes            = 10 * 1024 * 1024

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

func (c Caller) isApplication() bool {
	return c.Subject.Kind() == authz.Installation
}

func (c Caller) tenantID() string {
	return c.Subject.TenantID()
}

func (c Caller) memberID() string {
	if c.Subject.Kind() != authz.Member {
		return ""
	}
	return c.Subject.MemberID()
}

func (c Caller) appID() string {
	return c.Subject.ApplicationID()
}

func (c Caller) installationID() string {
	return c.Subject.InstallationID()
}

func (c Caller) panoramaCaller() querypanorama.Caller {
	return querypanorama.Caller{
		Subject:                 c.Subject,
		InstallationTokenDigest: c.InstallationTokenDigest,
	}
}

func (c Caller) viewsCaller() queryviews.Caller {
	return queryviews.Caller{
		Subject:                 c.Subject,
		InstallationTokenDigest: c.InstallationTokenDigest,
	}
}

// Shared type aliases across panorama, views, and notificationkit.
type (
	MetricChartRef             = notificationkit.MetricChartRef
	MetricChartSnapshotSummary = notificationkit.MetricChartSnapshotSummary
	PanoramaReadRevision       = querypanorama.ReadRevision
	ProjectViewReadRevision    = queryviews.ProjectViewReadRevision
	WorkItemRevision           = querypanorama.WorkItemRevision
	RecordQueryFilter          = querypanorama.RecordQueryFilter
	PanoramaMetricDateRange    = querypanorama.MetricDateRange
	PanoramaViewItem           = querypanorama.ViewItem
	PanoramaViewSource         = querypanorama.ViewSource
	PanoramaViewColumn         = querypanorama.ViewColumn
	PanoramaViewColumnMapping  = querypanorama.ViewColumnMapping
	PanoramaViewOperations     = querypanorama.ViewOperations
	PanoramaViewRecordRef      = querypanorama.ViewRecordRef
)

// ValidMetricChartID reports whether id is a canonical UUIDv7 chart identifier.
func ValidMetricChartID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}

// ValidMetricBoardID reports whether id is a canonical UUIDv7 board identifier.
func ValidMetricBoardID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}

// ValidMetricChartSnapshotID reports whether id is a canonical UUIDv7 snapshot identifier.
func ValidMetricChartSnapshotID(id string) bool {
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
	return queryviews.ValidProjectViewReadRevision(revision)
}

func validPlanningTeamID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func validDefinitionIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !configIdentifier.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// PanoramaMetricQueryInput specifies grouping, measures, filters, and object options for a metric query.
type PanoramaMetricQueryInput struct {
	Object                string                    `json:"object,omitempty"`
	DateRange             *PanoramaMetricDateRange  `json:"dateRange,omitempty"`
	ActualDateRange       *PanoramaMetricDateRange  `json:"actualDateRange,omitempty"`
	IncludeDirectSubtasks bool                      `json:"includeDirectSubtasks,omitempty"`
	TeamIDs               []string                  `json:"teamIds,omitempty"`
	Search                string                    `json:"search,omitempty"`
	Filter                *RecordQueryFilter        `json:"filter,omitempty"`
	Dimension             *PanoramaMetricDimension  `json:"dimension,omitempty"`
	Dimensions            []PanoramaMetricDimension `json:"dimensions,omitempty"`
	Measures              []PanoramaMetricMeasure   `json:"measures"`
}

// PanoramaMetricDimension specifies one grouping dimension ("project" or mapped "column").
type PanoramaMetricDimension struct {
	Kind     string `json:"kind"`
	ColumnID string `json:"columnId,omitempty"`
}

// PanoramaMetricMeasure specifies one base aggregate or derived formula measure.
type PanoramaMetricMeasure struct {
	ID        string                 `json:"id"`
	Operation string                 `json:"operation"`
	ColumnID  string                 `json:"columnId,omitempty"`
	Filter    *RecordQueryFilter     `json:"filter,omitempty"`
	Formula   *PanoramaMetricFormula `json:"formula,omitempty"`
}

// PanoramaMetricFormula defines binary arithmetic over measures or decimal constants.
type PanoramaMetricFormula struct {
	Operator string                       `json:"operator"`
	Left     PanoramaMetricFormulaOperand `json:"left"`
	Right    PanoramaMetricFormulaOperand `json:"right"`
}

// PanoramaMetricFormulaOperand references either another measure ID or a decimal literal.
type PanoramaMetricFormulaOperand struct {
	MeasureID string  `json:"measureId,omitempty"`
	Value     *string `json:"value,omitempty"`
}

// PanoramaMetricBucket holds one grouped aggregate row.
type PanoramaMetricBucket struct {
	Key      *string            `json:"key"`
	Keys     []*string          `json:"keys,omitempty"`
	RowCount int64              `json:"rowCount"`
	Values   map[string]*string `json:"values"`
}

type metricViewRevision interface {
	int64 | PanoramaReadRevision | ProjectViewReadRevision
}

type metricResult[V metricViewRevision] struct {
	Snapshot           *MetricChartSnapshotSummary `json:"snapshot,omitempty"`
	ViewRevision       V                           `json:"viewRevision"`
	ChartRevision      int64                       `json:"chartRevision,omitempty"`
	Buckets            []PanoramaMetricBucket      `json:"buckets"`
	Pivot              *MetricChartPivotResult     `json:"pivot,omitempty"`
	PermissionFiltered bool                        `json:"permissionFiltered,omitempty"`
}

// PanoramaMetricResult is the result of a panorama ad-hoc or saved chart metric query.
type PanoramaMetricResult = metricResult[PanoramaReadRevision]

// ProjectViewMetricResult is the result of a saved project view metric chart query.
type ProjectViewMetricResult = metricResult[ProjectViewReadRevision]

// MetricBoardChartResult is the result of a metric board chart query.
type MetricBoardChartResult struct {
	Snapshot           *MetricChartSnapshotSummary `json:"snapshot,omitempty"`
	BoardRevision      int64                       `json:"boardRevision"`
	ChartRevision      int64                       `json:"chartRevision"`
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

type metricDrilldownInput[V metricViewRevision] struct {
	Query         *PanoramaMetricQueryInput `json:"query,omitempty"`
	Keys          []*string                 `json:"keys"`
	MeasureID     string                    `json:"measureId"`
	ViewRevision  V                         `json:"viewRevision"`
	ChartRevision int64                     `json:"chartRevision,omitempty"`
	Limit         int                       `json:"limit,omitempty"`
	Cursor        string                    `json:"cursor,omitempty"`
}

// PanoramaMetricDrilldownInput specifies parameters for panorama ad-hoc or saved chart drilldowns.
type PanoramaMetricDrilldownInput = metricDrilldownInput[PanoramaReadRevision]

// ProjectViewMetricDrilldownInput specifies parameters for saved project view chart drilldowns.
type ProjectViewMetricDrilldownInput = metricDrilldownInput[ProjectViewReadRevision]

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

type metricDrilldownPage[V metricViewRevision] struct {
	Items              []PanoramaMetricDrilldownItem `json:"items"`
	ViewRevision       V                             `json:"viewRevision"`
	ChartRevision      int64                         `json:"chartRevision,omitempty"`
	NextCursor         string                        `json:"nextCursor,omitempty"`
	PermissionFiltered bool                          `json:"permissionFiltered,omitempty"`
}

// PanoramaMetricDrilldownPage is the paginated drilldown result for panorama metrics and saved charts.
type PanoramaMetricDrilldownPage = metricDrilldownPage[PanoramaReadRevision]

// ProjectViewMetricDrilldownPage is the paginated drilldown result for saved project view charts.
type ProjectViewMetricDrilldownPage = metricDrilldownPage[ProjectViewReadRevision]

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
type MetricChartOwner struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	ProjectID string `json:"projectId,omitempty"`
}

// MetricChart describes a saved or published detail metric chart.
type MetricChart struct {
	ID                  string                    `json:"id"`
	Name                string                    `json:"name"`
	Owner               MetricChartOwner          `json:"owner"`
	Revision            int64                     `json:"revision"`
	Query               *PanoramaMetricQueryInput `json:"query,omitempty"`
	Display             *MetricChartDisplay       `json:"display,omitempty"`
	Available           bool                      `json:"available"`
	UpdateMode          string                    `json:"updateMode"`
	board               *metricBoardChartSettings
	panoramaPublication *panoramaMetricSourcePublication
}

// MetricChartDisplay specifies chart presentation, sorting, TopN, and pivot layout.
type MetricChartDisplay struct {
	Type       string            `json:"type"`
	Dimensions []int             `json:"dimensions,omitempty"`
	MeasureIDs []string          `json:"measureIds,omitempty"`
	Sort       *MetricChartSort  `json:"sort,omitempty"`
	TopN       int               `json:"topN,omitempty"`
	ShowValues bool              `json:"showValues,omitempty"`
	Pivot      *MetricChartPivot `json:"pivot,omitempty"`
}

// MetricChartSort specifies chart bucket ordering.
type MetricChartSort struct {
	Dimension *int   `json:"dimension,omitempty"`
	MeasureID string `json:"measureId,omitempty"`
	Direction string `json:"direction"`
}

// MetricChartPivot specifies row and column dimension axes for pivot charts.
type MetricChartPivot struct {
	RowDimensions    []int `json:"rowDimensions"`
	ColumnDimensions []int `json:"columnDimensions"`
}

// MetricChartPivotResult holds projected row/column axis tuples and cells for a pivot chart.
type MetricChartPivotResult struct {
	Rows    [][]*string            `json:"rows"`
	Columns [][]*string            `json:"columns"`
	Cells   []MetricChartPivotCell `json:"cells"`
}

// MetricChartPivotCell holds one cell in a pivot chart projection.
type MetricChartPivotCell struct {
	Row      int                `json:"row"`
	Column   int                `json:"column"`
	RowCount int64              `json:"rowCount"`
	Values   map[string]*string `json:"values"`
}

// MetricChartSnapshotResult stores captured buckets, optional pivot, and display settings.
type MetricChartSnapshotResult struct {
	Buckets []PanoramaMetricBucket  `json:"buckets"`
	Pivot   *MetricChartPivotResult `json:"pivot,omitempty"`
	Display MetricChartDisplay      `json:"display"`
}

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

// Internal board / publication / detail source structures matching stored JSON definitions.

type MetricBoardTypeFilter struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
}

type MetricBoardFilters struct {
	CreatedFrom       *time.Time              `json:"createdFrom,omitempty"`
	CreatedBefore     *time.Time              `json:"createdBefore,omitempty"`
	AssigneeMemberIDs []string                `json:"assigneeMemberIds,omitempty"`
	WorkItemTypes     []MetricBoardTypeFilter `json:"workItemTypes,omitempty"`
}

type MetricBoardChartSource struct {
	Kind      string               `json:"kind"`
	ProjectID string               `json:"projectId,omitempty"`
	ViewID    string               `json:"viewId,omitempty"`
	Sources   []PanoramaViewSource `json:"sources,omitempty"`
	Columns   []PanoramaViewColumn `json:"columns,omitempty"`
}

type metricBoardChartSettings struct {
	Source MetricBoardChartSource `json:"source"`
	Layout []byte                 `json:"-"`
}

type panoramaMetricSourcePublication struct {
	Sort              string                  `json:"sort"`
	Scope             string                  `json:"scope,omitempty"`
	Sources           []PanoramaViewSource    `json:"sources"`
	Columns           []PanoramaViewColumn    `json:"columns,omitempty"`
	ColumnKinds       map[string]string       `json:"columnKinds,omitempty"`
	DefaultOperations *PanoramaViewOperations `json:"defaultOperations,omitempty"`
}
