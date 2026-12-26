package views

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// Caller identifies the authenticated principal executing a view query.
// For application installations, InstallationTokenDigest holds the SHA-256
// digest of the presented bearer token so the query can re-verify live token,
// installation, application, and scope grants inside its read snapshot.
type Caller struct {
	Subject                 authz.Subject
	InstallationTokenDigest [32]byte
}

// MemberCaller wraps a member subject for view queries.
func MemberCaller(subject authz.Subject) Caller {
	return Caller{Subject: subject}
}

// InstallationCaller wraps an application installation subject and the SHA-256
// digest of its presented bearer credential.
func InstallationCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return Caller{Subject: subject, InstallationTokenDigest: tokenDigest}
}

// ProjectViewSettingsRevision binds a caller's readable view settings projection.
type ProjectViewSettingsRevision string

// ProjectViewMembershipRevision binds a caller's editable fixed-view membership.
type ProjectViewMembershipRevision string

// ProjectViewLifecycleRevision binds an actor-scoped lifecycle precondition.
type ProjectViewLifecycleRevision string

// ProjectViewReadRevision binds a caller's readable saved view for query cursors.
type ProjectViewReadRevision string

// WorkItemRevision binds the current work item facts readable by the caller.
type WorkItemRevision string

// ValidProjectViewReadRevision reports whether revision is a canonical 64-char lowercase hex SHA-256.
func ValidProjectViewReadRevision(revision ProjectViewReadRevision) bool {
	return ValidHexSHA256(string(revision))
}

// Valid reports whether revision is a canonical 64-char lowercase hex SHA-256.
func (revision WorkItemRevision) Valid() bool {
	return ValidHexSHA256(string(revision))
}

func ValidHexSHA256(text string) bool {
	if len(text) != sha256.Size*2 {
		return false
	}
	decoded, err := hex.DecodeString(text)
	return err == nil && hex.EncodeToString(decoded) == text
}

// BusinessLineFilter narrows records by space business lines or routing keys.
type BusinessLineFilter struct {
	LineIDs            []string `json:"lineIds,omitempty"`
	RoutingKeys        []string `json:"routingKeys,omitempty"`
	IncludeDescendants bool     `json:"includeDescendants,omitempty"`
	IncludeUnassigned  bool     `json:"includeUnassigned,omitempty"`
}

// RecordQueryFilter represents a boolean tree of field filter predicates.
type RecordQueryFilter = viewsmodel.RecordQueryFilter

// ViewQuickFilter is one named saved filter toggle belonging to a project work-item view.
type ViewQuickFilter = viewsmodel.ViewQuickFilter

type BoardSwimlaneBy = viewsmodel.BoardSwimlaneBy

type ViewGroupBy = viewsmodel.ViewGroupBy
type BoardColumnLimit = viewsmodel.BoardColumnLimit
type ProjectBoardViewSettings = viewsmodel.ProjectBoardViewSettings

// MaxViewQuickFilters bounds saved view quick filters and quickFilterIds selections.
const MaxViewQuickFilters = viewsmodel.MaxViewQuickFilters

// RecordFormulaSort specifies sorting by a formula field.
type RecordFormulaSort = viewsmodel.RecordFormulaSort

// RecordFieldSort is one ordering key: a custom field or a built-in property.
type RecordFieldSort = viewsmodel.RecordFieldSort

// ProjectTreeViewSettings configures the hierarchy tree and level overrides for a tree view.
type ProjectTreeViewSettings struct {
	TreeID             string                 `json:"treeId"`
	Depth              int                    `json:"depth"`
	RootSort           string                 `json:"rootSort,omitempty"`
	Levels             []ProjectTreeViewLevel `json:"levels,omitempty"`
	HideEmptyAncestors bool                   `json:"hideEmptyAncestors,omitempty"`
}

// ProjectTreeViewLevel configures level-specific filtering, sorting, and display columns.
type ProjectTreeViewLevel struct {
	Level       int                `json:"level"`
	Filter      *RecordQueryFilter `json:"filter,omitempty"`
	Sort        string             `json:"sort,omitempty"`
	FormulaSort *RecordFormulaSort `json:"formulaSort,omitempty"`
	Columns     *[]string          `json:"columns,omitempty"`
}

// ProjectViewScheduleSettings configures schedule mode display on a list or tree view.
type ProjectViewScheduleSettings struct {
	Columns          *[]string                      `json:"columns,omitempty"`
	Levels           []ProjectViewScheduleLevel     `json:"levels,omitempty"`
	NodeFilter       *ProjectViewScheduleNodeFilter `json:"nodeFilter,omitempty"`
	ShowTasks        bool                           `json:"showTasks,omitempty"`
	ShowDependencies bool                           `json:"showDependencies,omitempty"`
	Layout           string                         `json:"layout,omitempty"`
	Calendar         *ProjectViewCalendarSettings   `json:"calendar,omitempty"`
	Zoom             string                         `json:"zoom,omitempty"`
	ColorBy          *ViewGroupBy                   `json:"colorBy,omitempty"`
}

// ProjectViewCalendarSettings names the date fields that place a work item on the
// calendar. Without it the calendar uses the schedule dates.
type ProjectViewCalendarSettings struct {
	StartFieldID string `json:"startFieldId"`
	EndFieldID   string `json:"endFieldId,omitempty"`
}

// FieldIDs returns the fields that the calendar reads.
func (settings *ProjectViewCalendarSettings) FieldIDs() []string {
	switch {
	case settings == nil:
		return nil
	case settings.EndFieldID == "":
		return []string{settings.StartFieldID}
	default:
		return []string{settings.StartFieldID, settings.EndFieldID}
	}
}

// ColumnsForLevel returns the schedule display column override configured for level.
func (settings ProjectViewScheduleSettings) ColumnsForLevel(level int) *[]string {
	if level == 1 {
		return settings.Columns
	}
	for _, override := range settings.Levels {
		if override.Level == level {
			return override.Columns
		}
	}
	return nil
}

// ProjectViewScheduleLevel configures displayed schedule columns for one tree level.
type ProjectViewScheduleLevel struct {
	Level   int       `json:"level"`
	Columns *[]string `json:"columns"`
}

// ProjectViewScheduleNodeFilter restricts schedule nodes shown in a schedule view.
type ProjectViewScheduleNodeFilter struct {
	ScheduleRequired *bool    `json:"scheduleRequired,omitempty"`
	Name             string   `json:"name,omitempty"`
	Statuses         []string `json:"statuses,omitempty"`
	AssigneeIDs      []string `json:"assigneeIds,omitempty"`
	Scheduled        *bool    `json:"scheduled,omitempty"`
}

// ViewAccessSettings is retained on ViewInput only to preserve exact JSON
// serialization parity with stored settings revisions (always nil on reads).
type ViewAccessSettings struct {
	Mode        string                 `json:"mode"`
	Grants      []ViewAccessGrant      `json:"grants"`
	GroupGrants []ViewAccessGroupGrant `json:"groupGrants,omitzero"`
}

// ViewAccessGrant represents a direct member grant on a shared view.
type ViewAccessGrant struct {
	MemberID string `json:"memberId"`
	Role     string `json:"role"`
}

// ViewAccessGroupGrant represents a permission group grant on a shared view.
type ViewAccessGroupGrant struct {
	GroupID string `json:"groupId"`
	Role    string `json:"role"`
}

// ViewInput holds the saved settings of a project view. Field order and JSON
// tags intentionally match the stored revision digest contract byte-for-byte.
type ViewInput struct {
	Name               string                       `json:"name"`
	Visibility         string                       `json:"visibility"`
	CriteriaAudience   string                       `json:"criteriaAudience,omitempty"`
	Scope              string                       `json:"scope,omitempty"`
	TypeID             string                       `json:"typeId,omitempty"`
	Mode               string                       `json:"mode"`
	Search             string                       `json:"search,omitempty"`
	StatusID           string                       `json:"statusId,omitempty"`
	Descending         bool                         `json:"descending"`
	Columns            *[]string                    `json:"columns,omitempty"`
	AssigneeID         string                       `json:"assigneeId,omitempty"`
	BusinessLineFilter *BusinessLineFilter          `json:"businessLineFilter,omitempty"`
	Filter             *RecordQueryFilter           `json:"filter,omitempty"`
	QuickFilters       []ViewQuickFilter            `json:"quickFilters,omitempty"`
	FormulaSort        *RecordFormulaSort           `json:"formulaSort,omitempty"`
	FieldSorts         []RecordFieldSort            `json:"fieldSorts,omitempty"`
	GroupFieldID       string                       `json:"groupFieldId,omitempty"`
	GroupBy            *ViewGroupBy                 `json:"groupBy,omitempty"`
	Board              *ProjectBoardViewSettings    `json:"board,omitempty"`
	Tree               *ProjectTreeViewSettings     `json:"tree,omitempty"`
	Schedule           *ProjectViewScheduleSettings `json:"schedule,omitempty"`
	Revision           int64                        `json:"revision,omitempty"`
	RecordIDs          *[]string                    `json:"recordIds,omitempty"`
	Access             *ViewAccessSettings          `json:"access,omitempty"`
}

// SavedView holds a caller-projected view before transport revision wrapping.
type SavedView struct {
	ViewInput
	ID                 string                        `json:"id"`
	AccessMode         string                        `json:"accessMode,omitempty"`
	CanEdit            bool                          `json:"canEdit"`
	CanQuery           bool                          `json:"canQuery"`
	CanDelete          bool                          `json:"canDelete"`
	CanManageAccess    bool                          `json:"canManageAccess"`
	Stale              bool                          `json:"stale,omitempty"`
	MemberGrantRole    string                        `json:"-"`
	MemberGrantDirect  bool                          `json:"-"`
	ActiveGeneration   int64                         `json:"-"`
	TreeBinding        string                        `json:"-"`
	TreeRevisionState  string                        `json:"-"`
	SettingsRevision   ProjectViewSettingsRevision   `json:"-"`
	MembershipRevision ProjectViewMembershipRevision `json:"-"`
	LifecycleRevision  ProjectViewLifecycleRevision  `json:"-"`
	CanAddFixedMembers bool                          `json:"-"`
}

// ProjectViewSettings is the HTTP-ready projected representation of a saved project view.
type ProjectViewSettings struct {
	SavedView
	Revision           ProjectViewSettingsRevision   `json:"revision"`
	MembershipRevision ProjectViewMembershipRevision `json:"membershipRevision,omitempty"`
	CanAddFixedMembers bool                          `json:"canAddFixedMembers,omitempty"`
	LifecycleRevision  ProjectViewLifecycleRevision  `json:"lifecycleRevision,omitempty"`
	CanReplaceCriteria bool                          `json:"canReplaceCriteria"`
}

func (view SavedView) Settings() ProjectViewSettings {
	return ProjectViewSettings{
		SavedView:          view,
		Revision:           view.SettingsRevision,
		MembershipRevision: view.MembershipRevision,
		CanAddFixedMembers: view.CanAddFixedMembers,
		LifecycleRevision:  view.LifecycleRevision,
		CanReplaceCriteria: view.CanEdit && (view.Visibility == "private" || view.CanManageAccess),
	}
}

// TreeQuery specifies pagination, expansion, and search options for a tree view query.
type TreeQuery struct {
	Limit       int    `json:"limit,omitempty"`
	Cursor      string `json:"cursor,omitempty"`
	ParentID    string `json:"parentId,omitempty"`
	ParentLevel int    `json:"parentLevel,omitempty"`
	ExpandDepth int    `json:"expandDepth,omitempty"`
	Search      string `json:"search,omitempty"`
	// Offset and PositionOf address the displayed rows from top to bottom.
	Offset     *int   `json:"offset,omitempty"`
	PositionOf string `json:"positionOf,omitempty"`
	// ToggledIDs are the items whose expansion differs from ExpandDepth.
	ToggledIDs     []string `json:"toggledIds,omitempty"`
	QuickFilterIDs []string `json:"quickFilterIds,omitempty"`
}

// Windowed reports whether the query addresses rows by their position.
func (query TreeQuery) Windowed() bool { return query.Offset != nil || query.PositionOf != "" }

// TreePage is one page of hierarchical work item rows returned by QueryProjectViewTree.
type TreePage struct {
	Rows           []TreeRow               `json:"rows"`
	NextCursor     string                  `json:"nextCursor,omitempty"`
	Truncated      bool                    `json:"truncated"`
	ConfigRevision int64                   `json:"configRevision"`
	ViewRevision   ProjectViewReadRevision `json:"viewRevision,omitempty"`
	Total          *int64                  `json:"total,omitempty"`
	Position       *int64                  `json:"position,omitempty"`
	// LayoutRevision changes when a row is added, removed or moved.
	LayoutRevision string `json:"layoutRevision,omitempty"`
}

// TreeRow is one positioned work item inside a tree query response.
type TreeRow struct {
	Record      WorkItemQuerySnapshot `json:"record"`
	ProjectID   string                `json:"projectId"`
	Level       int                   `json:"level"`
	ParentID    string                `json:"parentId,omitempty"`
	ChildCount  int64                 `json:"childCount"`
	HasChildren bool                  `json:"hasChildren"`
	Context     bool                  `json:"context"`
	ChildCursor string                `json:"childCursor,omitempty"`
	PosInSet    int                   `json:"posInSet,omitempty"`
	SetSize     int                   `json:"setSize,omitempty"`
}

// Schedule holds the planned dates and effort of a work item itself.
type Schedule struct {
	StartDate       string `json:"startDate,omitempty"`
	DueDate         string `json:"dueDate,omitempty"`
	EstimateMinutes *int   `json:"estimateMinutes,omitempty"`
}

// RecordTermination records when, by whom, and why a work item was terminated.
type RecordTermination struct {
	At       time.Time `json:"at"`
	MemberID string    `json:"memberId"`
	ReasonID string    `json:"reasonId,omitempty"`
	Note     string    `json:"note,omitempty"`
}

// RecordFreeze records when, by whom, and why a work item was frozen.
type RecordFreeze struct {
	At       time.Time `json:"at"`
	MemberID string    `json:"memberId"`
	Note     string    `json:"note,omitempty"`
}

// WorkItemQuerySnapshot is the compact authorized work item projection returned
// inside each tree row. Its JSON layout matches api.recordTreeRowResponse.Record.
type WorkItemQuerySnapshot struct {
	ID                    string                     `json:"id"`
	DisplayCode           string                     `json:"displayCode,omitempty"`
	TypeID                string                     `json:"typeId"`
	SprintID              string                     `json:"sprintId,omitempty"`
	BusinessLineID        string                     `json:"businessLineId,omitempty"`
	Title                 string                     `json:"title"`
	Status                string                     `json:"status"`
	Values                map[string]json.RawMessage `json:"values"`
	AssigneeIDs           []string                   `json:"assigneeIds"`
	CreatedAt             time.Time                  `json:"createdAt"`
	CanEdit               bool                       `json:"canEdit"`
	HasNewWorkflowVersion *bool                      `json:"hasNewWorkflowVersion,omitempty"`
	Schedule              *Schedule                  `json:"schedule,omitempty"`
	Termination           *RecordTermination         `json:"termination,omitempty"`
	Freeze                *RecordFreeze              `json:"freeze,omitempty"`
	StatusName            string                     `json:"statusName,omitempty"`
	StatusCategory        string                     `json:"statusCategory,omitempty"`
	StatusColor           string                     `json:"statusColor,omitempty"`
	Revision              WorkItemRevision           `json:"revision"`
}
