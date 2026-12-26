package workitem

import (
	"context"
	"time"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// ProjectReader keeps project reports separate from record commands and exports.
type ProjectReader interface {
	ListRecordPresets(ctx context.Context, actor workitemmodel.Actor, projectID string, input RecordPresetListQuery) (RecordPresetPage, error)
	GetRecordPreset(ctx context.Context, actor workitemmodel.Actor, projectID, presetID string) (workitemmodel.RecordPreset, error)
	ListProjectSprints(ctx context.Context, actor workitemmodel.Actor, projectID string, input ProjectSprintQuery) (ProjectSprintPage, error)
	GetSprintReport(ctx context.Context, actor workitemmodel.Actor, projectID, recordID string) (SprintReport, error)
	QueryRecordHistory(ctx context.Context, actor workitemmodel.Actor, projectID string, input RecordHistoryQueryInput) (RecordHistoryQueryPage, error)
}

const (
	MaxRecordHistoryQueryRecords    = 50
	MaxRecordHistoryQueryMembers    = 20
	MaxRecordHistoryQueryEventTypes = 50
	MaxRecordHistoryQueryDays       = 366
)

// RecordHistoryQueryInput filters and paginates multi-item work-item history in one project.
type RecordHistoryQueryInput struct {
	RecordIDs  []string   `json:"recordIds,omitempty"`
	MemberIDs  []string   `json:"memberIds,omitempty"`
	EventTypes []string   `json:"eventTypes,omitempty"`
	From       *time.Time `json:"from,omitempty"`
	To         *time.Time `json:"to,omitempty"`
	Limit      int        `json:"limit,omitempty"`
	Cursor     string     `json:"cursor,omitempty"`
}

// RecordHistoryQueryEntry is one single-item history entry tagged with its work item ID.
type RecordHistoryQueryEntry struct {
	workitemmodel.RecordHistoryEntry
	RecordID string `json:"recordId"`
}

// RecordHistoryQueryPage is one cursor-paginated page of multi-item history entries.
type RecordHistoryQueryPage struct {
	Items      []RecordHistoryQueryEntry `json:"items"`
	NextCursor string                    `json:"nextCursor,omitempty"`
}

// ProjectSprintQuery filters and paginates sprint work items within a project.
type ProjectSprintQuery struct {
	TypeID string
	State  string
	Limit  int
	Cursor string
}

// SprintSummary describes one sprint work item and its caller-visible progress totals.
type SprintSummary struct {
	ID                       string     `json:"id"`
	DisplayCode              string     `json:"displayCode,omitempty"`
	Title                    string     `json:"title"`
	TypeID                   string     `json:"typeId"`
	Status                   string     `json:"status"`
	State                    string     `json:"state"`
	StartDate                string     `json:"startDate,omitempty"`
	DueDate                  string     `json:"dueDate,omitempty"`
	StartedAt                *time.Time `json:"startedAt,omitempty"`
	CompletedAt              *time.Time `json:"completedAt,omitempty"`
	ItemCount                int        `json:"itemCount"`
	CompletedItemCount       int        `json:"completedItemCount"`
	EstimateMinutes          int64      `json:"estimateMinutes"`
	CompletedEstimateMinutes int64      `json:"completedEstimateMinutes"`
}

// ProjectSprintPage is one cursor-paginated page of project sprints.
type ProjectSprintPage struct {
	Items      []SprintSummary `json:"items"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

// SprintScopeTotals aggregates item count and estimate minutes for one report bucket.
type SprintScopeTotals struct {
	ItemCount       int   `json:"itemCount"`
	EstimateMinutes int64 `json:"estimateMinutes"`
}

// SprintReportItem is one caller-visible work item in a sprint report.
type SprintReportItem struct {
	ID              string     `json:"id"`
	DisplayCode     string     `json:"displayCode,omitempty"`
	Title           string     `json:"title"`
	TypeID          string     `json:"typeId"`
	Status          string     `json:"status"`
	StatusCategory  string     `json:"statusCategory"`
	EstimateMinutes *int       `json:"estimateMinutes,omitempty"`
	Scope           string     `json:"scope"`
	Completed       bool       `json:"completed"`
	RemovedAt       *time.Time `json:"removedAt,omitempty"`
}

// SprintReport summarizes committed, added, removed, completed, and incomplete sprint scope.
type SprintReport struct {
	Sprint     SprintSummary      `json:"sprint"`
	Committed  SprintScopeTotals  `json:"committed"`
	Added      SprintScopeTotals  `json:"added"`
	Removed    SprintScopeTotals  `json:"removed"`
	Completed  SprintScopeTotals  `json:"completed"`
	Incomplete SprintScopeTotals  `json:"incomplete"`
	Items      []SprintReportItem `json:"items"`
}

// RecordPresetSummary is one preset entry returned by list operations without field values.
type RecordPresetSummary struct {
	ID          string    `json:"id"`
	TypeID      string    `json:"typeId"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Title       string    `json:"title,omitempty"`
	Revision    int64     `json:"revision"`
	CreatedBy   string    `json:"createdBy"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// A full-length escaped preset name can exceed the normal cursor limit.
const MaxRecordPresetCursorBytes = 1024

// RecordPresetListQuery filters and paginates record presets in one project.
type RecordPresetListQuery struct {
	TypeID string
	Limit  int
	Cursor string
}

// RecordPresetPage is one cursor-paginated page of record preset summaries.
type RecordPresetPage struct {
	Items      []RecordPresetSummary `json:"items"`
	NextCursor string                `json:"nextCursor,omitempty"`
}
