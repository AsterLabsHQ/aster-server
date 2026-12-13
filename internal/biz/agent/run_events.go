package agent

// WorkItemEvent is the private, transaction-local projection of a work-item
// change. The producer supplies additions only for direct human commands.
// No comment text, record fields or customer event payload enter this boundary.
type WorkItemEvent struct {
	TenantID, ProjectID, RecordID, EventID string
	Kind, TriggeredBy, CommentID           string
	CommentRevision                        int64
	Added, Removed                         []string
	Deleted                                bool
}
