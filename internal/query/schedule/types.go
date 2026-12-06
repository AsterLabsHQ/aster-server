// Package schedule implements the read-only project view schedule (Gantt) query
// slice, including batched plan seeds, task ancestry, cross-project peer
// projection, and tenant work-calendar critical path evaluation.
package schedule

import (
	"regexp"
	"time"

	"ones.local/backend/internal/platform/errs"
	queryviews "ones.local/backend/internal/query/views"
)

const (
	maxTreeRows              = 2000
	maxPlanDescendants       = 2000
	maxBusinessLineDepth     = 32
	nodeAttemptPage          = 100
	automaticNodeCompletion  = "automatic"
	nodeAssigneeModeLinked   = "role_linked"
	nodeAssigneeModeDirect   = "direct"
	nodeAssigneeModeScope    = "role_scope"
	nodeInactive             = "inactive"
	nodeWaiting              = "waiting"
	nodeActive               = "active"
	nodeCompleted            = "completed"
	nodeSkipped              = "skipped"
	businessLineSuperAdmin   = "super_admin"
	dependencyFinishToStart  = "finish_to_start"
	dependencyFinishToFinish = "finish_to_finish"
)

var configIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// Query specifies the time window and pagination/expansion options for a
// project view schedule (Gantt) query.
type Query struct {
	queryviews.TreeQuery
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

// Page is one paginated project view schedule response, matching the HTTP JSON
// contract directly.
type Page struct {
	queryviews.TreePage
	Bars          []Bar          `json:"bars"`
	PeerBars      []Bar          `json:"peerBars"`
	Dependencies  []Dependency   `json:"dependencies"`
	CriticalPaths []CriticalPath `json:"criticalPaths"`
}

// RowCriticalPath summarizes float and criticality for one schedule activity.
type RowCriticalPath struct {
	TotalFloatWorkdays *int `json:"totalFloatWorkdays,omitempty"`
	Critical           bool `json:"critical"`
	Skipped            bool `json:"skipped,omitempty"`
}

// Bar represents one work item, workflow node, or task bar on the Gantt view.
type Bar struct {
	Kind             string                      `json:"kind"`
	ProjectID        string                      `json:"projectId"`
	RecordID         string                      `json:"recordId"`
	PlanRootID       string                      `json:"planRootId,omitempty"`
	ActivityID       string                      `json:"activityId,omitempty"`
	NodeID           string                      `json:"nodeId,omitempty"`
	ParentID         string                      `json:"parentId,omitempty"`
	Title            string                      `json:"title"`
	Status           string                      `json:"status,omitempty"`
	StartDate        string                      `json:"startDate,omitempty"`
	EndDate          string                      `json:"endDate,omitempty"`
	EstimateMinutes  *int                        `json:"estimateMinutes,omitempty"`
	IsMilestone      bool                        `json:"isMilestone,omitempty"`
	Scheduled        bool                        `json:"scheduled"`
	ScheduleRequired bool                        `json:"scheduleRequired"`
	AssigneeIDs      []string                    `json:"assigneeIds,omitempty"`
	DateRangeFieldID string                      `json:"dateRangeFieldId,omitempty"`
	WorkItemRevision queryviews.WorkItemRevision `json:"revision,omitempty"`
	CriticalPath     *RowCriticalPath            `json:"criticalPath,omitempty"`
}

// Endpoint identifies a schedule activity across local or peer projects.
type Endpoint struct {
	ProjectID  string `json:"projectId"`
	PlanRootID string `json:"planRootId"`
	ActivityID string `json:"activityId"`
}

// Dependency represents a local or cross-project schedule edge between two bars.
type Dependency struct {
	Predecessor    Endpoint `json:"predecessor"`
	Target         Endpoint `json:"target"`
	Kind           string   `json:"kind"`
	Source         string   `json:"source"`
	OffsetWorkdays *int     `json:"offsetWorkdays,omitempty"`
	ScheduleLinked *bool    `json:"scheduleLinked,omitempty"`
}

// CriticalPath reports whether a displayed plan root's critical path is partial.
type CriticalPath struct {
	ProjectID  string `json:"projectId"`
	PlanRootID string `json:"planRootId"`
	Partial    bool   `json:"partial"`
}

// ValidateWindow validates that start and end are canonical YYYY-MM-DD dates
// forming a window of 1 to 366 inclusive calendar days.
func ValidateWindow(start, end string) error {
	badWindow := errs.Invalid("invalid_schedule_window", "请选择有效的开始与结束日期，窗口须为 1 至 366 个自然日")
	if start == "" || end == "" || !validScheduleDate(start) || !validScheduleDate(end) || start > end {
		return badWindow
	}
	first, _ := time.Parse(time.DateOnly, start)
	last, _ := time.Parse(time.DateOnly, end)
	if last.After(first.AddDate(0, 0, 365)) {
		return badWindow
	}
	return nil
}

func validScheduleDate(value string) bool {
	if value == "" {
		return true
	}
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Year() > 0 && date.Format(time.DateOnly) == value
}

func (bar Bar) endpoint() Endpoint {
	return Endpoint{ProjectID: bar.ProjectID, PlanRootID: bar.PlanRootID, ActivityID: bar.ActivityID}
}

func (bar Bar) overlaps(input Query) bool {
	start, end := bar.StartDate, bar.EndDate
	if start == "" {
		start = end
	}
	if end == "" {
		end = start
	}
	return start != "" && start <= input.EndDate && end >= input.StartDate
}

type itemSchedule struct {
	StartDate       string `json:"startDate,omitempty"`
	DueDate         string `json:"dueDate,omitempty"`
	EstimateMinutes *int   `json:"estimateMinutes,omitempty"`
}

func (schedule *itemSchedule) columns() (string, string, *int) {
	if schedule == nil {
		return "", "", nil
	}
	return schedule.StartDate, schedule.DueDate, schedule.EstimateMinutes
}

type taskDependency struct {
	PredecessorID  string `json:"predecessorId"`
	Kind           string `json:"kind"`
	ScheduleLinked *bool  `json:"scheduleLinked,omitempty"`
}

func scheduleLinkEnabled(value *bool) bool {
	return value == nil || *value
}

type planRow struct {
	ID                   string
	ParentID             string
	RecordID             string
	RecordRevision       int64
	NodeID               string
	MilestoneID          string
	Kind                 string
	Title                string
	Status               string
	StatusName           string
	StatusCategory       string
	Schedule             *itemSchedule
	BaseDurationWorkdays *int
	ActualStartAt        *time.Time
	ActualEndAt          *time.Time
	IsMilestone          bool
	AssigneeIDs          []string
	PredecessorIDs       []string
	TaskDependencies     []taskDependency
	CriticalPath         *RowCriticalPath
	nodeScheduleVisible  bool
}

type planScheduleEdge struct {
	From string
	To   string
	Kind string
}

type planActivityEndpoint struct {
	recordID string
	nodeID   string
}

func (endpoint planActivityEndpoint) id() string {
	if endpoint.nodeID != "" {
		return "node:" + endpoint.recordID + ":" + endpoint.nodeID
	}
	return planRowID(endpoint.recordID)
}

func planRowID(recordID string) string { return "record:" + recordID }

func barFromActivity(projectID, rootID string, row planRow) Bar {
	bar := Bar{
		Kind:         row.Kind,
		ProjectID:    projectID,
		RecordID:     row.RecordID,
		PlanRootID:   rootID,
		ActivityID:   row.ID,
		NodeID:       row.NodeID,
		ParentID:     trimRecordPrefix(row.ParentID),
		Title:        row.Title,
		Status:       row.Status,
		IsMilestone:  row.IsMilestone,
		AssigneeIDs:  row.AssigneeIDs,
		CriticalPath: row.CriticalPath,
	}
	bar.StartDate, bar.EndDate, bar.EstimateMinutes = row.Schedule.columns()
	bar.Scheduled = bar.StartDate != "" || bar.EndDate != ""
	return bar
}

func trimRecordPrefix(value string) string {
	if len(value) > len("record:") && value[:len("record:")] == "record:" {
		return value[len("record:"):]
	}
	return value
}

func indexBy[T any](items []T, key func(T) string) map[string]T {
	result := make(map[string]T, len(items))
	for _, item := range items {
		result[key(item)] = item
	}
	return result
}
