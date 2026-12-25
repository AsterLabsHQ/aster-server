package model

import (
	"crypto/sha256"
	"time"
)

// UpdateRecordRow carries one revision-guarded records row UPDATE produced by
// the ordinary work-item update command.
type UpdateRecordRow struct {
	TenantID              string
	ProjectID             string
	RecordID              string
	Status                string
	Title                 string
	Attributes            string
	Revision              int64
	PlannedStartDate      string
	PlannedDueDate        string
	EstimateMinutes       *int
	BusinessLineChanged   bool
	BusinessLineID        string
	BusinessLineSpaceID   string
	RoleAppearanceChanged bool
	InactiveRoleIDs       any
	ArchivedAt            *time.Time
}

// IdempotencyReceipt identifies one command receipt persisted in
// idempotency_keys. Empty member, installation, and record IDs are stored as NULL.
type IdempotencyReceipt struct {
	TenantID       string
	ProjectID      string
	Operation      string
	Key            string
	MemberID       string
	InstallationID string
	RecordID       string
	RequestHash    [sha256.Size]byte
	Response       any
}

// RecordRoleRemoval lists the role IDs removed from one work item.
type RecordRoleRemoval struct {
	RecordID string
	RoleIDs  []string
}

// NodeConsentSupersession identifies the earlier single confirmation intents
// superseded by a newly accepted one.
type NodeConsentSupersession struct {
	TenantID      string
	ProjectID     string
	RecordID      string
	NodeID        string
	Attempt       int
	ActorMemberID string
	IntentID      string
}

// NodeIntentOutcome records the worker outcome of one claimed pending intent.
type NodeIntentOutcome struct {
	TenantID     string
	ProjectID    string
	ID           string
	State        string
	Diagnostic   string
	Failures     int
	DelaySeconds int
}

// RecordWorkflowMigrationRow carries the record_workflow_migrations receipt
// and the records re-pin values of one workflow migration.
type RecordWorkflowMigrationRow struct {
	TenantID             string
	ProjectID            string
	RecordID             string
	MigrationID          string
	TypeID               string
	ExpectedRevision     int64
	RecordRevision       int64
	SourceConfigRevision int64
	TargetConfigRevision int64
	TargetWorkflowID     string
	SourceStatusID       string
	TargetStatusID       string
	InactiveRoleIDs      any
	ActorMemberID        string
	Details              string
}

// RecordTypeChangeRow carries the records columns written by a work-item type change.
type RecordTypeChangeRow struct {
	TenantID             string
	ProjectID            string
	RecordID             string
	TargetTypeID         string
	TargetWorkflowID     string
	TargetConfigRevision int64
	TargetStatusID       string
	Attributes           string
	BusinessLineChanged  bool
	BusinessLineID       string
	BusinessLineSpaceID  string
	InactiveRoleIDs      any
	ExpectedRevision     int64
	RecordRevision       int64
}
