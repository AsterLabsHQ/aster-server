package workitem

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	// RecordDisplayCodeSQL resolves a record's formatted display code from its
	// assigned project_record_number_series prefix and issued number.
	RecordDisplayCodeSQL = `COALESCE((
		SELECT series.prefix || '-' || r.record_number::text
		FROM project_record_number_series series
		WHERE (series.tenant_id, series.project_id, series.id) = (r.tenant_id, r.project_id, r.number_series_id)
	), '')`
)

// UpdateRecordTxInput carries an internal/transactional work-item update
// (numeric revision or scoped WorkItemRevision).
type UpdateRecordTxInput struct {
	ExpectedConfigRevision   *int64
	Revision                 int64
	WorkItemRevision         workitemmodel.WorkItemRevision
	Title                    *string
	BusinessLineID           *string
	Values                   map[string]json.RawMessage
	Status                   *string
	AssigneeIDs              []string
	Schedule                 *workitemmodel.Schedule
	RoleAssignments          map[string][]string
	RoleAppearanceOverrides  map[string]bool
	TransitionValues         map[string]json.RawMessage
	RoleAssignmentPatchID    string
	RemovedDeliverableLinks  []workitemmodel.Link
	DeferRecordAudienceCheck bool
	CrossSpaceStatus         *CrossSpaceStatusWriteInput
	ImportID                 string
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
	Cause          workitemmodel.AutomationCause
}

// UpdateRecordTxRequest executes work-item update inside the caller's tx.
type UpdateRecordTxRequest struct {
	Access         workitemmodel.AccessContext
	ConfigRevision int64
	RecordID       string
	Input          UpdateRecordTxInput
	DryRun         bool
}

// RecordPipeline exposes work-item operations to collaborators that share
// the transaction, including creation, delivery, links and replay.
type RecordPipeline interface {
	NormalizeCreateInput(actor workitemmodel.Actor, projectID string, input workitemmodel.CreateWorkItemInput) (workitemmodel.CreateWorkItemInput, error)
	CreateRecordTx(ctx context.Context, tx *sql.Tx, req workitemmodel.CreateRecordTxRequest) (workitemmodel.Record, error)
	CreateRecordWithPipelineTx(ctx context.Context, tx *sql.Tx, req workitemmodel.CreateRecordTxRequest, datePlan workitemmodel.DateRulePlan, dateRuleProjectsLocked bool) (workitemmodel.Record, string, error)
	PrepareRecordCreationTx(ctx context.Context, tx *sql.Tx, req workitemmodel.CreateRecordTxRequest, write bool) (workitemmodel.PreparedRecordCreation, error)
	StagePreparedRecordCreationTx(ctx context.Context, tx *sql.Tx, req workitemmodel.CreateRecordTxRequest, prepared workitemmodel.PreparedRecordCreation, stageInitialLinks bool) (workitemmodel.StagedRecordCreation, error)
	StageRecordCreationTx(ctx context.Context, tx *sql.Tx, req workitemmodel.CreateRecordTxRequest, stageInitialLinks bool) (workitemmodel.StagedRecordCreation, error)
	FinishRecordCreationTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, staged workitemmodel.StagedRecordCreation, withInitialLinks bool) error
	UpdateRecordTx(ctx context.Context, tx *sql.Tx, req UpdateRecordTxRequest) (workitemmodel.Record, error)
	ProjectRecordReplayTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, receipt workitemmodel.Record, useActiveRecord bool, selectorFieldID string) (workitemmodel.Record, error)
	RecordReceipt(projected workitemmodel.Record, attributes map[string]json.RawMessage) workitemmodel.Record
	CheckTaskTemplateBusinessLineDirectoryTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, expected *int64) error
	ResolveProjectCreateBusinessLineRoutingKeyTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, typeID string, configRevision int64, values map[string]json.RawMessage, lineID string, skipDefault bool, expectedRevision *int64, write bool) (string, error)
	DeleteTrimmedDeliverableTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, recordID string) error
	PrepareRecordValuesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64, memberID string, before workitemmodel.Record, input UpdateRecordTxInput, form *configmodel.RecordTransitionForm, removedLinks []workitemmodel.Link) (map[string]json.RawMessage, []workitemmodel.RecordHistoryChange, error)
	ProjectNodeFlowForAccessTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, record workitemmodel.Record, flow workitemmodel.RecordFlowSnapshot, state workitemmodel.RecordNodeState) (workitemmodel.RecordNodeFlow, error)
	ProjectRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, record workitemmodel.Record, flow workitemmodel.RecordFlowSnapshot, result *workitemmodel.RecordNodeFlow) error
	ReconcileDeliverableAutomaticNodesTx(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, recordIDs ...string) (map[string]bool, error)
	ReconcileDeliverableNodesWithCauseEvidenceTx(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, evidence workitemmodel.DeliverableCauseEvidence, recordIDs ...string) (map[string]bool, error)
	InsertInitialRecordLinksTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, links []workitemmodel.Link, newRecords map[string]struct{}, newParentID string, publicationRevision int64) ([]workitemmodel.Link, error)
	InsertRecordLinkWithEventTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, link workitemmodel.Link, definition configmodel.Relation) error
	DeleteAuthorizedLinkTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, link workitemmodel.Link, revision int64) error
	ValidateLinkTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, link workitemmodel.Link, creating bool) (configmodel.Relation, error)
	ValidateLinkDefinitionTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, link workitemmodel.Link, creating bool) (configmodel.Relation, error)
	WriteRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, record *workitemmodel.Record, nodeID string, before, members []string, state *workitemmodel.RecordNodeState, current int, phase string) error
	LoadWorkItemRevisionsTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, recordIDs []string, activeOnly bool) (map[string]workitemmodel.WorkItemRevision, error)
	RequireWorkItemRevisionTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, recordID string, expected workitemmodel.WorkItemRevision) error
	ProjectRecordsTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, records []workitemmodel.Record) error
	RequireRecordAudienceAfterWriteTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, recordID string) error
	CheckExpectedRoleDefaultsRevisionTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, expected *int64) error
}
