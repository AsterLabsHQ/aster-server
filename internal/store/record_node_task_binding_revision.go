package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/authz"
)

// RecordTaskNodeBindingRevision is an opaque precondition for changing one task's node assignment.
type RecordTaskNodeBindingRevision string

func (revision RecordTaskNodeBindingRevision) Valid() bool {
	return WorkItemRevision(revision).Valid()
}

type recordTaskNodeBindingState struct {
	nodeID, stamp, workflowID, visitID, parentLifecycle, taskLifecycle string
	workflowRevision                                                   int64
}

// The receipt ID identifies the workflow visit without carrying the work-item
// revision or exposing earlier changes that preceded a migration.
const recordTaskNodeBindingPinSQL = `r.flow_key,r.flow_config_revision,COALESCE((
	SELECT migration.id FROM record_workflow_migrations migration
	WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(r.tenant_id,r.project_id,r.id)
	ORDER BY migration.record_revision DESC LIMIT 1
),''),r.node_lifecycle_stamp::text,task.node_lifecycle_stamp::text`

func (state recordTaskNodeBindingState) revision(subject authz.Subject, projectID, parentID, taskID string) (RecordTaskNodeBindingRevision, error) {
	payload, err := json.Marshal(struct {
		Domain, TenantID, ProjectID, ParentID, TaskID                      string
		MemberID, ApplicationID, InstallationID                            string
		WorkflowID, VisitID, ParentLifecycle, TaskLifecycle, NodeID, Stamp string
		WorkflowRevision                                                   int64
	}{
		Domain: "work-item-task-node-binding-v1", TenantID: subject.TenantID(), ProjectID: projectID, ParentID: parentID, TaskID: taskID,
		MemberID: subject.MemberID(), ApplicationID: subject.ApplicationID(), InstallationID: subject.InstallationID(),
		WorkflowID: state.workflowID, VisitID: state.visitID, ParentLifecycle: state.parentLifecycle, TaskLifecycle: state.taskLifecycle,
		NodeID: state.nodeID, Stamp: state.stamp, WorkflowRevision: state.workflowRevision,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	return RecordTaskNodeBindingRevision(hex.EncodeToString(digest[:])), nil
}

func loadRecordTaskNodeBinding(ctx context.Context, access recordAccess, parentID, taskID string) (recordTaskNodeBindingState, error) {
	var state recordTaskNodeBindingState
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(binding.owner_node_id,''),direct_task.node_binding_stamp::text,`+recordTaskNodeBindingPinSQL+`
		FROM records r
		JOIN tasks direct_task ON (direct_task.tenant_id,direct_task.project_id,direct_task.owner_id)=(r.tenant_id,r.project_id,r.id)
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=(direct_task.tenant_id,direct_task.project_id,direct_task.id)
		LEFT JOIN record_node_task_bindings binding ON `+currentRecordTaskNodeScope+` AND binding.task_id=task.id
		WHERE (r.tenant_id,r.project_id,r.id,task.id)=($1,$2,$3,$4)`,
		access.actor.TenantID, access.projectID, parentID, taskID).
		Scan(&state.nodeID, &state.stamp, &state.workflowID, &state.workflowRevision, &state.visitID, &state.parentLifecycle, &state.taskLifecycle)
	if errors.Is(err, sql.ErrNoRows) {
		return recordTaskNodeBindingState{}, recordTaskNotFound()
	}
	return state, err
}

func staleTaskNodeBindingRevision() error {
	return conflict("stale_task_node_binding_revision", "任务的节点归属已更新，请刷新后重试")
}

// The task identity row survives detaching the node, so revisiting an earlier
// binding cannot make its precondition usable again.
func (state *recordTaskNodeBindingState) rotateStamp(ctx context.Context, access recordAccess, parentID, taskID string) error {
	err := access.tx.QueryRowContext(ctx, `UPDATE tasks SET node_binding_stamp=gen_random_uuid()
		WHERE (tenant_id,project_id,owner_id,id,node_binding_stamp)=($1,$2,$3,$4,$5::uuid)
		RETURNING node_binding_stamp::text`, access.actor.TenantID, access.projectID, parentID, taskID, state.stamp).Scan(&state.stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return staleTaskNodeBindingRevision()
	}
	return err
}

func recordTaskNotFound() error {
	return missing("record_task_not_found", "此任务不属于当前工作项或无法访问")
}
