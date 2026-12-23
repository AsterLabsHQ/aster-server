package workitem

import "context"

// Reader defines read-only work item queries.
type Reader interface {
	QueryRecords(ctx context.Context, caller Caller, projectID string, input RecordQueryInput) (RecordQueryPage, error)
	GroupRecords(ctx context.Context, caller Caller, projectID string, input RecordGroupInput) (RecordGroupResult, error)
	SelectRecords(ctx context.Context, caller Caller, projectID string, input RecordSelectionInput) (RecordSelection, error)
	RecordChanges(ctx context.Context, caller Caller, projectID string, input RecordChangeInput) (RecordChangePage, error)
	QueryRecordsAcrossProjects(ctx context.Context, caller Caller, input CrossProjectRecordQueryInput) (CrossProjectRecordQueryPage, error)
	ExportRecords(ctx context.Context, caller Caller, projectID string, input RecordExportInput) (RecordExportResult, error)
}
