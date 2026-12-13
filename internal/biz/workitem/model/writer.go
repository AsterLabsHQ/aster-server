package model

import "context"

// AttachmentClaimInput identifies the complete set of attachments to bind to
// one work-item field inside the caller's write transaction.
type AttachmentClaimInput struct {
	TenantID       string
	ProjectID      string
	RecordID       string
	FieldID        string
	AttachmentIDs  []string
	MemberID       string
	InstallationID string
}

// LinkCapacity describes which link cardinality or hierarchy bounds the caller
// has already established inside the transaction.
type LinkCapacity struct {
	SourceKnown    bool
	TargetKnown    bool
	HierarchyKnown bool
	ExactReplay    bool
}

// InsertLinkInput carries one authorized record_links insert request executed
// inside the caller's write transaction.
type InsertLinkInput struct {
	Actor             Actor
	ProjectID         string
	Admin             bool
	Link              Link
	SourceTypeID      string
	TargetTypeID      string
	SourceMax         *int
	TargetMax         *int
	Hierarchy         bool
	Capacity          LinkCapacity
	RequireReplayRead func(context.Context) error
}
