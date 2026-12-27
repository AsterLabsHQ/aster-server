package planning

import "time"

// WorkTimeEntry represents one member's actual work-time ledger entry.
type WorkTimeEntry struct {
	ID                     string     `json:"id"`
	ProjectID              string     `json:"projectId"`
	RecordID               string     `json:"recordId"`
	MemberID               string     `json:"memberId"`
	NodeID                 string     `json:"nodeId,omitempty"`
	NodeAttempt            int        `json:"nodeAttempt,omitempty"`
	WorkflowID             string     `json:"workflowId,omitempty"`
	WorkflowConfigRevision int64      `json:"workflowConfigRevision,omitempty"`
	WorkflowEpoch          int64      `json:"workflowEpoch,omitempty"`
	WorkDate               string     `json:"workDate"`
	Minutes                int        `json:"minutes"`
	Description            string     `json:"description,omitempty"`
	Revision               int64      `json:"revision"`
	CreatedAt              time.Time  `json:"createdAt"`
	UpdatedAt              time.Time  `json:"updatedAt"`
	VoidedAt               *time.Time `json:"voidedAt,omitempty"`
}

// CreateWorkTimeEntryInput registers a new work-time entry on a work item or node.
type CreateWorkTimeEntryInput struct {
	NodeID      string `json:"nodeId,omitempty"`
	WorkDate    string `json:"workDate"`
	Minutes     int    `json:"minutes"`
	Description string `json:"description,omitempty"`
}

// UpdateWorkTimeEntryInput updates an existing own work-time entry at an expected revision.
type UpdateWorkTimeEntryInput struct {
	Revision    int64  `json:"revision"`
	WorkDate    string `json:"workDate"`
	Minutes     int    `json:"minutes"`
	Description string `json:"description,omitempty"`
}

// WorkTimeEntryListInput paginates work-time entries over an optional date window.
type WorkTimeEntryListInput struct {
	StartDate string `json:"startDate,omitempty"`
	EndDate   string `json:"endDate,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
}

// WorkTimeEntryPage holds one cursor-paginated page of work-time entries.
type WorkTimeEntryPage struct {
	Items      []WorkTimeEntry `json:"items"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

// MyWorkTimeOverview summarizes a member's personal work-time saturation and paginated entries.
type MyWorkTimeOverview struct {
	StartDate                 string  `json:"startDate"`
	EndDate                   string  `json:"endDate"`
	CalendarRevision          int64   `json:"calendarRevision"`
	StandardDailyMinutes      int     `json:"standardDailyMinutes"`
	DailyWorkTimeLimitMinutes *int    `json:"dailyWorkTimeLimitMinutes,omitempty"`
	TotalActualMinutes        int64   `json:"totalActualMinutes"`
	TotalStandardMinutes      int64   `json:"totalStandardMinutes"`
	EntryCount                int64   `json:"entryCount"`
	SaturationPercent         *string `json:"saturationPercent,omitempty"`
	// The standard ignores part-time work and absences, so both measures are returned.
	TotalAvailableMinutes      int64             `json:"totalAvailableMinutes"`
	AvailableSaturationPercent *string           `json:"availableSaturationPercent,omitempty"`
	Days                       []MyWorkTimeDay   `json:"days"`
	Items                      []MyWorkTimeEntry `json:"items"`
	NextCursor                 string            `json:"nextCursor,omitempty"`
}

// MyWorkTimeDay holds one calendar day's actual vs standard minutes in MyWorkTimeOverview.
type MyWorkTimeDay struct {
	WorkDate                   string  `json:"workDate"`
	Working                    bool    `json:"working"`
	ActualMinutes              int64   `json:"actualMinutes"`
	StandardMinutes            int64   `json:"standardMinutes"`
	EntryCount                 int64   `json:"entryCount"`
	SaturationPercent          *string `json:"saturationPercent,omitempty"`
	AvailableMinutes           int64   `json:"availableMinutes"`
	AvailableSaturationPercent *string `json:"availableSaturationPercent,omitempty"`
}

// MyWorkTimeEntry identifies the project and work item of a visible personal entry.
type MyWorkTimeEntry struct {
	WorkTimeEntry
	SpaceID     string `json:"spaceId"`
	ProjectName string `json:"projectName"`
	RecordTitle string `json:"recordTitle"`
	DisplayCode string `json:"displayCode,omitempty"`
}

// WorkTimeSummaryInput configures team work-time aggregation on a work item or node.
type WorkTimeSummaryInput struct {
	NodeID    string `json:"nodeId,omitempty"`
	StartDate string `json:"startDate,omitempty"`
	EndDate   string `json:"endDate,omitempty"`
	GroupBy   string `json:"groupBy,omitempty"`
}

// WorkTimeSummary holds aggregated team work-time totals and breakdown groups.
// The node totals belong to a summary without a node and leave out nodes that the caller cannot read.
type WorkTimeSummary struct {
	ProjectID              string                 `json:"projectId"`
	RecordID               string                 `json:"recordId"`
	NodeID                 string                 `json:"nodeId,omitempty"`
	WorkflowID             string                 `json:"workflowId,omitempty"`
	WorkflowConfigRevision int64                  `json:"workflowConfigRevision,omitempty"`
	WorkflowEpoch          int64                  `json:"workflowEpoch,omitempty"`
	TotalMinutes           int64                  `json:"totalMinutes"`
	EntryCount             int64                  `json:"entryCount"`
	NodeMinutes            *int64                 `json:"nodeMinutes,omitempty"`
	NodeEntryCount         *int64                 `json:"nodeEntryCount,omitempty"`
	Groups                 []WorkTimeSummaryGroup `json:"groups"`
}

// WorkTimeSummaryGroup holds one grouped bucket in WorkTimeSummary.
type WorkTimeSummaryGroup struct {
	MemberID     string `json:"memberId,omitempty"`
	WorkDate     string `json:"workDate,omitempty"`
	TotalMinutes int64  `json:"totalMinutes"`
	EntryCount   int64  `json:"entryCount"`
}
