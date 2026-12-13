package model

// ReviewIssueGateMove describes how an open review issue gate remaps during workflow migration.
type ReviewIssueGateMove struct {
	SourceNodeID string `json:"source_node_id"`
	TargetNodeID string `json:"target_node_id"`
	FromAttempt  int    `json:"from_attempt"`
}

// MoveReviewIssueGatesInput updates gate coordinates after inserting a workflow migration receipt.
type MoveReviewIssueGatesInput struct {
	TenantID         string
	ProjectID        string
	SourceRecordID   string
	NewWorkflowEpoch int64
	Moves            []ReviewIssueGateMove
}

// ClosedReviewGate identifies an active review node unblocked by a closed review issue.
type ClosedReviewGate struct {
	Present    bool
	RecordID   string
	WorkflowID string
	NodeID     string
	Attempt    int
}
