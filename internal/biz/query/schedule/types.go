package schedule

import (
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

// Query specifies the time window and pagination/expansion options for a
// project view schedule (Gantt) query.
type Query struct {
	viewsquery.TreeQuery
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

// Page is one paginated project view schedule response, matching the HTTP JSON
// contract directly.
type Page struct {
	viewsquery.TreePage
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
	WorkItemRevision viewsquery.WorkItemRevision `json:"revision,omitempty"`
	CriticalPath     *RowCriticalPath            `json:"criticalPath,omitempty"`
}

// Endpoint identifies a schedule activity across local or peer projects.
type Endpoint struct {
	ProjectID  string `json:"projectId"`
	PlanRootID string `json:"planRootId"`
	ActivityID string `json:"activityId"`
}

// Dependency represents a local or cross-project schedule edge. Each end is a bar
// of the page or one of its peer bars.
type Dependency struct {
	Predecessor    Endpoint `json:"predecessor"`
	Target         Endpoint `json:"target"`
	Kind           string   `json:"kind"`
	Source         string   `json:"source"`
	OffsetWorkdays *int     `json:"offsetWorkdays,omitempty"`
	ScheduleLinked *bool    `json:"scheduleLinked,omitempty"`
	// Violated tells that the dates of the two bars break the link.
	Violated bool `json:"violated"`
	// Critical tells that both bars are critical and the link leaves no slack.
	Critical bool `json:"critical"`
}

// CriticalPath reports whether a displayed plan root's critical path is partial.
type CriticalPath struct {
	ProjectID  string `json:"projectId"`
	PlanRootID string `json:"planRootId"`
	Partial    bool   `json:"partial"`
}

const maxWindowDays = 3660

// ValidateWindow validates that start and end are canonical YYYY-MM-DD dates
// forming a window of 1 to 3660 inclusive calendar days.
func ValidateWindow(start, end string) error {
	badWindow := errs.Invalid("invalid_schedule_window", "请选择有效的开始与结束日期，窗口须为 1 至 3660 个自然日")
	if start == "" || end == "" || !ValidScheduleDate(start) || !ValidScheduleDate(end) || start > end {
		return badWindow
	}
	first, _ := time.Parse(time.DateOnly, start)
	last, _ := time.Parse(time.DateOnly, end)
	if last.After(first.AddDate(0, 0, maxWindowDays-1)) {
		return badWindow
	}
	return nil
}

func ValidScheduleDate(value string) bool {
	return validate.ValidScheduleDate(value)
}

func (bar Bar) Endpoint() Endpoint {
	return Endpoint{ProjectID: bar.ProjectID, PlanRootID: bar.PlanRootID, ActivityID: bar.ActivityID}
}

func (bar Bar) Overlaps(input Query) bool {
	start, end := bar.StartDate, bar.EndDate
	if start == "" {
		start = end
	}
	if end == "" {
		end = start
	}
	return start != "" && start <= input.EndDate && end >= input.StartDate
}
