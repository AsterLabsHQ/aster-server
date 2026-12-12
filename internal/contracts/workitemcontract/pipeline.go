package workitemcontract

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/errs"
)

const (
	// RecordDisplayCodeSQL resolves a record's formatted display code from its
	// assigned project_record_number_series prefix and issued number.
	RecordDisplayCodeSQL = `COALESCE((
		SELECT series.prefix || '-' || r.record_number::text
		FROM project_record_number_series series
		WHERE (series.tenant_id, series.project_id, series.id) = (r.tenant_id, r.project_id, r.number_series_id)
	), '')`

	// RecordDeleteAction and RecordRecoverAction name the recycle-bin lifecycle actions.
	RecordDeleteAction  = "delete"
	RecordRecoverAction = "recover"
)

// StaleRecordRecycleRevision returns the standard revision-conflict error for
// recycle-bin mutations.
func StaleRecordRecycleRevision() error {
	return errs.Conflict("stale_revision", "工作项已更新，请刷新后重试")
}

// NormalizeTitle trims and validates a work-item title.
func NormalizeTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if n := utf8.RuneCountInString(title); n < 1 || n > 200 || strings.ContainsRune(title, 0) {
		return "", errs.Invalid("invalid_title", "标题应为 1 至 200 个字符")
	}
	return title, nil
}

// NormalizeAssignees validates the limit and deduplicates a member assignee list.
func NormalizeAssignees(memberIDs []string) ([]string, error) {
	if len(memberIDs) > 50 {
		return nil, errs.Invalid("too_many_assignees", "单条工作项最多指派 50 人")
	}
	ids := make([]string, len(memberIDs))
	copy(ids, memberIDs)
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// AccessContext carries the already-authorized access flags of a caller's
// transaction into a workitem domain transactional entrypoint.
type AccessContext struct {
	Actor         Actor
	ProjectID     string
	Admin         bool
	ProjectEditor bool
	Writing       bool
}

// CreateRecordTxRequest executes work-item creation inside the caller's tx.
type CreateRecordTxRequest struct {
	Access                   AccessContext
	ConfigRevision           int64
	Input                    CreateWorkItemInput
	ImportID                 string
	TaskTemplateBaseDuration *int
	TaskTemplateNewParent    bool
	DeliverableBudget        *int
	CrossSpaceViewAttachment *CrossSpaceViewAttachment
}

// CrossSpaceViewAttachment carries resolved cross-space related-view create facts.
type CrossSpaceViewAttachment struct {
	Link             crossspacecontract.CreateCrossSpaceRecordLinkInput
	ViewID           string
	RelationRevision int64
	Filter           *crossspacecontract.CrossSpaceRelatedViewFilter
	WorkflowIDs      []string
}

// PreparedRecordCreation is an opaque handle to a validated, unpersisted
// creation returned by PrepareRecordCreationTx.
type PreparedRecordCreation struct {
	Record           Record
	IsTask           bool
	ConfigRevision   int64
	NodeFlow         *configmodel.ProjectNodeFlow
	TaskDeliverables *configmodel.ProjectPlanDeliverables
	Handle           any
}

// StagedRecordCreation is an opaque handle to a staged creation (rows inserted,
// events & deliverables pending) returned by StageRecordCreationTx.
type StagedRecordCreation struct {
	Record            Record
	IsTask            bool
	ConfigRevision    int64
	InitialLinks      []Link
	DeliverableBudget *int
	Handle            any
}

// UpdateRecordTxInput carries an internal/transactional work-item update
// (numeric revision or scoped WorkItemRevision).
type UpdateRecordTxInput struct {
	ExpectedConfigRevision   *int64
	Revision                 int64
	WorkItemRevision         WorkItemRevision
	Title                    *string
	BusinessLineID           *string
	Values                   map[string]json.RawMessage
	Status                   *string
	AssigneeIDs              []string
	Schedule                 *Schedule
	RoleAssignments          map[string][]string
	RoleAppearanceOverrides  map[string]bool
	TransitionValues         map[string]json.RawMessage
	RoleAssignmentPatchID    string
	RemovedDeliverableLinks  []Link
	DeferRecordAudienceCheck bool
	CrossSpaceStatus         *CrossSpaceStatusWriteInput
}

// CrossSpaceStatusWriteInput carries a verified cross-space flow status write
// command executed under the flow worker's locks.
type CrossSpaceStatusWriteInput struct {
	Tx             *sql.Tx
	JobID          string
	TenantID       string
	ProjectID      string
	RecordID       string
	WorkflowID     string
	FromStatus     string
	ToStatus       string
	ConfigRevision int64
	Revision       int64
	Cause          AutomationCause
}

// UpdateRecordTxRequest executes work-item update inside the caller's tx.
type UpdateRecordTxRequest struct {
	Access         AccessContext
	ConfigRevision int64
	RecordID       string
	Input          UpdateRecordTxInput
	DryRun         bool
}

// DeliverableCauseEvidence configures causal provenance collection during
// automatic deliverable node reconciliation.
type DeliverableCauseEvidence struct {
	CollectPrerequisiteCauses bool
	InheritedRecordID         string
	InheritedCause            AutomationCause
}

// RecordPipeline exposes the real domain/workitem transactional create, stage,
// finish, update, node-flow projection, deliverable reconciliation, link, and
// replay entrypoints through L2 workitemkit so unextracted planning and
// notification/panorama paths call forward into internal/domain/workitem
// without reverse command-shelling.
type RecordPipeline interface {
	NormalizeCreateInput(actor Actor, projectID string, input CreateWorkItemInput) (CreateWorkItemInput, error)
	CreateRecordTx(ctx context.Context, tx *sql.Tx, req CreateRecordTxRequest) (Record, error)
	CreateRecordWithPipelineTx(ctx context.Context, tx *sql.Tx, req CreateRecordTxRequest, datePlan DateRulePlan, dateRuleProjectsLocked bool) (Record, string, error)
	PrepareRecordCreationTx(ctx context.Context, tx *sql.Tx, req CreateRecordTxRequest, write bool) (PreparedRecordCreation, error)
	StagePreparedRecordCreationTx(ctx context.Context, tx *sql.Tx, req CreateRecordTxRequest, prepared PreparedRecordCreation, stageInitialLinks bool) (StagedRecordCreation, error)
	StageRecordCreationTx(ctx context.Context, tx *sql.Tx, req CreateRecordTxRequest, stageInitialLinks bool) (StagedRecordCreation, error)
	FinishRecordCreationTx(ctx context.Context, tx *sql.Tx, access AccessContext, staged StagedRecordCreation, withInitialLinks bool) error
	UpdateRecordTx(ctx context.Context, tx *sql.Tx, req UpdateRecordTxRequest) (Record, error)
	ProjectRecordReplayTx(ctx context.Context, tx *sql.Tx, access AccessContext, receipt Record, useActiveRecord bool, selectorFieldID string) (Record, error)
	RecordReceipt(projected Record, attributes map[string]json.RawMessage) Record
	CheckTaskTemplateBusinessLineDirectoryTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, expected *int64) error
	ResolveProjectCreateBusinessLineRoutingKeyTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, typeID string, configRevision int64, values map[string]json.RawMessage, lineID string, skipDefault bool, expectedRevision *int64, write bool) (string, error)
	DeleteTrimmedDeliverableTx(ctx context.Context, tx *sql.Tx, access AccessContext, recordID string) error
	PrepareRecordValuesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64, memberID string, before Record, input UpdateRecordTxInput, form *configmodel.RecordTransitionForm, removedLinks []Link) (map[string]json.RawMessage, []RecordHistoryChange, error)
	ProjectNodeFlowForAccessTx(ctx context.Context, tx *sql.Tx, access AccessContext, record Record, flow RecordFlowSnapshot, state RecordNodeState) (RecordNodeFlow, error)
	ProjectRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, access AccessContext, record Record, flow RecordFlowSnapshot, result *RecordNodeFlow) error
	ReconcileDeliverableAutomaticNodesTx(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, recordIDs ...string) (map[string]bool, error)
	ReconcileDeliverableNodesWithCauseEvidenceTx(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, evidence DeliverableCauseEvidence, recordIDs ...string) (map[string]bool, error)
	InsertInitialRecordLinksTx(ctx context.Context, tx *sql.Tx, access AccessContext, links []Link, newRecords map[string]struct{}, newParentID string, publicationRevision int64) ([]Link, error)
	InsertRecordLinkWithEventTx(ctx context.Context, tx *sql.Tx, access AccessContext, link Link, definition configmodel.Relation) error
	DeleteAuthorizedLinkTx(ctx context.Context, tx *sql.Tx, access AccessContext, link Link, revision int64) error
	ValidateLinkTx(ctx context.Context, tx *sql.Tx, access AccessContext, link Link, creating bool) (configmodel.Relation, error)
	ValidateLinkDefinitionTx(ctx context.Context, tx *sql.Tx, access AccessContext, link Link, creating bool) (configmodel.Relation, error)
	WriteRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, access AccessContext, record *Record, nodeID string, before, members []string, state *RecordNodeState, current int, phase string) error
	LoadWorkItemRevisionsTx(ctx context.Context, tx *sql.Tx, access AccessContext, recordIDs []string, activeOnly bool) (map[string]WorkItemRevision, error)
	RequireWorkItemRevisionTx(ctx context.Context, tx *sql.Tx, access AccessContext, recordID string, expected WorkItemRevision) error
	ProjectRecordsTx(ctx context.Context, tx *sql.Tx, access AccessContext, records []Record) error
	RequireRecordAudienceAfterWriteTx(ctx context.Context, tx *sql.Tx, access AccessContext, recordID string) error
	CheckExpectedRoleDefaultsRevisionTx(ctx context.Context, tx *sql.Tx, access AccessContext, expected *int64) error
}
