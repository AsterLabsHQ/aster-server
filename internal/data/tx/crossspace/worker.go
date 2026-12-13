package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

// WorkerCollaborators read and change work-item facts under the worker's existing transaction.
type WorkerCollaborators struct {
	RecoveredSinceEnqueue    func(context.Context, *sql.Tx, crossspacemodel.SyncJob) (bool, error)
	LoadSyncRecord           func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, endpoint crossspacemodel.CrossSpaceRelationEndpoint, fields, writing bool) (crossspacemodel.SyncRecord, error)
	TargetActionCheck        func(context.Context, *sql.Tx, crossspacemodel.SyncJob, bool) (func(context.Context) (bool, error), error)
	CurrentSourceFields      func(context.Context, *sql.Tx, crossspacemodel.SyncJob) ([]string, error)
	ReadSourceFieldValues    func(context.Context, *sql.Tx, crossspacemodel.SyncJob, []string) (map[string]json.RawMessage, error)
	GuardTargetFieldValues   func(context.Context, *sql.Tx, crossspacemodel.SyncJob, map[string]json.RawMessage) (map[string]json.RawMessage, bool, error)
	PrepareFieldWrite        func(context.Context, *sql.Tx, crossspacemodel.SyncJob, crossspacemodel.SyncRecord, crossspacemodel.SyncRecord, []crossspacemodel.CrossSpaceSyncFieldMapping, map[string]json.RawMessage) (func(context.Context) error, error)
	LoadPinnedWorkflow       func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, workflowID, nodeID string) (crossspacemodel.SyncWorkflowProjection, error)
	MatchFlowOrigin          func(context.Context, *sql.Tx, crossspacemodel.SyncJob, crossspacemodel.CrossSpaceFlowRule) (bool, automationmodel.Cause, error)
	MatchFlowTargetWake      func(context.Context, *sql.Tx, crossspacemodel.SyncJob, crossspacemodel.CrossSpaceFlowTarget) (bool, automationmodel.Cause, error)
	EvaluateDeliverableWake  func(context.Context, *sql.Tx, crossspacemodel.SyncJob) (current, completed bool, err error)
	TargetWorkflowMigrated   func(context.Context, *sql.Tx, crossspacemodel.SyncJob) (bool, error)
	TargetStatusCurrent      func(context.Context, *sql.Tx, crossspacemodel.SyncJob, crossspacemodel.CrossSpaceFlowTarget) (bool, error)
	PrepareNodeCompletion    func(context.Context, *sql.Tx, crossspacemodel.SyncJob, crossspacemodel.CrossSpaceFlowTarget, crossspacemodel.SyncRecord, automationmodel.Cause) (func(context.Context) (bool, error), error)
	PrepareStatusTransition  func(context.Context, *sql.Tx, crossspacemodel.SyncJob, crossspacemodel.CrossSpaceFlowTarget, crossspacemodel.SyncRecord, automationmodel.Cause) (func(context.Context) error, error)
	CaptureNodeSnapshot      func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, ref crossspacemodel.CrossSpaceNodeSyncNodeRef, roleID string, includeSchedule, target bool) (crossspacemodel.WorkerNodeSnapshot, error)
	MatchNodeSyncOrigin      func(context.Context, *sql.Tx, crossspacemodel.SyncJob, crossspacemodel.CrossSpaceNodeSyncRule, crossspacemodel.CrossSpaceNodeSyncAssignment) (bool, error)
	TargetNodeHistoryChanged func(context.Context, *sql.Tx, crossspacemodel.SyncJob, crossspacemodel.CrossSpaceNodeSyncRule, crossspacemodel.NodeSyncSnapshot, crossspacemodel.NodeSyncSnapshot) (bool, error)
	ChangedNodeSchedules     func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64) (map[string]bool, error)
	WriteNodeAssignments     func(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, rule crossspacemodel.CrossSpaceNodeSyncRule, source, target crossspacemodel.NodeSyncSnapshot, membersChanged, scheduleChanged bool) (status, code string, err error)
}
