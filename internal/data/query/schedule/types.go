// Package schedule implements the read-only project view schedule (Gantt) query
// slice, including batched plan seeds, task ancestry, cross-project peer
// projection, and tenant work-calendar critical path evaluation.
package schedule

import (
	"time"

	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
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
	dateRuleStartToFinish    = "start_to_finish"
)

var configIdentifier = validate.ConfigIdentifierPattern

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
	CriticalPath         *schedulequery.RowCriticalPath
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

func barFromActivity(projectID, rootID string, row planRow) schedulequery.Bar {
	bar := schedulequery.Bar{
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
