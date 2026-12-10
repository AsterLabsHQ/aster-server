package workitemkit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"time"

	"ones.local/backend/internal/definitionkit/configmodel"
)

// CreateRecordRow carries the column values of one records INSERT executed
// inside the caller's write transaction. Empty strings for nullable text and
// date columns are stored as NULL.
type CreateRecordRow struct {
	TenantID            string
	ProjectID           string
	ID                  string
	TypeID              string
	Title               string
	Status              string
	Attributes          string
	ConfigRevision      int64
	PlannedStartDate    string
	PlannedDueDate      string
	EstimateMinutes     *int
	FlowKey             string
	CreatedByMemberID   string
	BusinessLineID      string
	BusinessLineSpaceID string
	InactiveRoleIDs     any
	NumberSeriesID      string
	RecordNumber        sql.NullInt64
}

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

// RecordCommandWriter executes transaction-bound records row mutations owned by
// the workitem domain inside the caller's *sql.Tx. Revision-guarded methods
// return sql.ErrNoRows unchanged when the guarded row no longer matches so the
// caller keeps its existing conflict mapping.
type RecordCommandWriter interface {
	// CreateRecordTx inserts one records row.
	CreateRecordTx(ctx context.Context, tx *sql.Tx, row CreateRecordRow) error
	// UpdateRecordTx applies the ordinary work-item update and returns the new revision.
	UpdateRecordTx(ctx context.Context, tx *sql.Tx, row UpdateRecordRow) (int64, error)
	// BumpRecordRevisionTx increments the revision of the row still at revision.
	BumpRecordRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64) (int64, error)
	// IncrementRecordRevisionTx increments the revision unconditionally and returns it.
	IncrementRecordRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (int64, error)
	// TouchRecordRevisionTx increments the revision unconditionally without reading it back.
	TouchRecordRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error
	// UpdateActiveRecordAttributesTx replaces the attributes of an active row still at revision.
	UpdateActiveRecordAttributesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, attributes string, revision int64) (int64, error)
	// UpdateRecordNodeOutcomeTx writes status and attributes of an unarchived row still at revision.
	UpdateRecordNodeOutcomeTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, status, attributes string, revision int64) (int64, error)
	// UpdateDeliverableNodeStatusTx writes status of an active row still at revision and workflow.
	UpdateDeliverableNodeStatusTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, status string, revision int64, workflowID string) (int64, error)
}

// RecordLifecycleWriter executes transaction-bound archive, soft-delete, and
// recovery mutations on records inside the caller's *sql.Tx. Methods return
// sql.ErrNoRows unchanged when the revision guard no longer matches.
type RecordLifecycleWriter interface {
	SetRecordArchivedAtTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, archivedAt *time.Time, revision int64) (int64, error)
	MarkRecordDeletedTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64, memberID string) (int64, time.Time, error)
	MarkRecordRecoveredTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64) (int64, error)
}

// RecordNumberIssue reports the series assignment and issued number for one
// work-item type at a published configuration revision.
type RecordNumberIssue struct {
	Assigned  bool
	SeriesID  string
	Prefix    string
	Number    sql.NullInt64
	Available bool
}

// RecordNumberingWriter issues work-item numbers from
// project_record_number_series inside the caller's *sql.Tx. IssueRecordNumberTx
// returns sql.ErrNoRows unchanged when the configuration revision is missing.
type RecordNumberingWriter interface {
	IssueRecordNumberTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID string) (RecordNumberIssue, error)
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

// IdempotencyReceiptWriter reads and persists command idempotency receipts inside the
// caller's *sql.Tx.
type IdempotencyReceiptWriter interface {
	LookupIdempotencyReceiptTx(ctx context.Context, tx *sql.Tx, scope IdempotencyReceiptScope) (*StoredIdempotencyReceipt, error)
	SaveIdempotencyReceiptTx(ctx context.Context, tx *sql.Tx, receipt IdempotencyReceipt) error
}

// RecordRoleRemoval lists the role IDs removed from one work item.
type RecordRoleRemoval struct {
	RecordID string
	RoleIDs  []string
}

// RecordAssignmentWriter replaces and clears record_assignees and
// record_role_assignments rows inside the caller's *sql.Tx.
type RecordAssignmentWriter interface {
	ReplaceRecordAssigneesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) error
	// ReplaceRecordRoleAssignmentsTx replaces all roles (roleID == "") or one role.
	ReplaceRecordRoleAssignmentsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, roleID string, assignments map[string][]string) error
	// RemoveMemberRecordRolesTx deletes every role assignment of memberID in the project.
	RemoveMemberRecordRolesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) ([]RecordRoleRemoval, error)
}

// RecordNodeWriter persists record_node_attempts snapshots and
// record_node_assignees sets inside the caller's *sql.Tx.
type RecordNodeWriter interface {
	// SaveRecordNodeAttemptsTx rewrites changed attempts and inserts new ones from a JSON array.
	SaveRecordNodeAttemptsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, attempts string) error
	InsertRecordNodeAssigneeSetsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, sets map[string][]string) error
	DeleteRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, memberIDs []string) error
	ClearRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error
}

// NodeIntentRow carries one accepted record_node_intents admission.
type NodeIntentRow struct {
	TenantID              string
	ProjectID             string
	ID                    string
	ActorMemberID         string
	Operation             string
	IdempotencyKey        string
	RequestDigest         []byte
	ProjectConfigRevision int64
	MemberFence           []byte
	ItemCount             int
	ExpiresAt             sql.NullTime
	Cosign                bool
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

// RecordNodeIntentWriter executes record_node_intents and
// record_node_intent_items mutations inside the caller's *sql.Tx.
type RecordNodeIntentWriter interface {
	// InsertNodeIntentTx admits an intent and returns accepted/expiry times, or
	// sql.ErrNoRows when the supplied expiry has already passed.
	InsertNodeIntentTx(ctx context.Context, tx *sql.Tx, row NodeIntentRow) (time.Time, time.Time, error)
	// InsertNodeIntentItemsTx inserts the JSON recordset of intent items.
	InsertNodeIntentItemsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, intentID string, items []byte) error
	SupersedeSingleNodeConsentTx(ctx context.Context, tx *sql.Tx, input NodeConsentSupersession) error
	// WithdrawNodeIntentTx revokes a pending intent and reports the affected row count.
	WithdrawNodeIntentTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, intentID string) (int64, error)
	ClearNodeIntentPayloadTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, intentID string) error
	// PersistNodeIntentOutcomeTx updates the claimed pending intent, requires
	// exactly one affected row, and clears the payload of a finished intent.
	PersistNodeIntentOutcomeTx(ctx context.Context, tx *sql.Tx, outcome NodeIntentOutcome) error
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

// RecordNodeReader exposes transaction-bound workitem reads of pinned node flows,
// attempts, assignees, role defaults, and business-line node grants owned by domain/workitem.
type RecordNodeReader interface {
	RecordNodeFlowTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (*RecordFlowSnapshot, error)
	LoadRequiredRecordNodeFlowTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (RecordFlowSnapshot, RecordNodeState, error)
	LoadRecordNodeStateTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, nodes []configmodel.ProjectWorkflowNode) (RecordNodeState, error)
	LoadActiveRecordNodeAttemptsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (RecordNodeState, error)
	SaveRecordNodeStateTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, state RecordNodeState) error
	LoadRecordNodeAssigneeSetsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (map[string][]string, error)
	RecordNodeProjectEditorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) ([]string, error)
	RecordNodeAssignableEditorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) ([]string, error)
	ResolveRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, roles map[string][]string, node configmodel.ProjectWorkflowNode, explicit []string) (map[string]bool, bool, error)
	RecordWorkflowMigrationOriginTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (int64, *RecordFlowSnapshot, error)
	LoadProjectRoleDefaultBindingsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (ProjectRoleDefaultBindings, error)
	ValidateNewFieldMembersTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, members map[string]struct{}) error
	ResolveBusinessLineNodeGrantTx(ctx context.Context, tx *sql.Tx, access AccessContext, record Record) (string, error)
	ReadHistoricalRecordBusinessLineRoutingKeyTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (string, error)
}

// RecordWorkflowMigrationWriter re-pins a work item's workflow and persists the
// migration receipt inside the caller's *sql.Tx.
type RecordWorkflowMigrationWriter interface {
	// RepinRecordWorkflowTx updates the records row still at ExpectedRevision
	// and returns its previous workflow, or sql.ErrNoRows when stale.
	RepinRecordWorkflowTx(ctx context.Context, tx *sql.Tx, row RecordWorkflowMigrationRow) (string, error)
	InsertRecordWorkflowMigrationTx(ctx context.Context, tx *sql.Tx, row RecordWorkflowMigrationRow, sourceWorkflowID string) error
}
