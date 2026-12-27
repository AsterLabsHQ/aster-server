package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

const (
	recordTaskNodeChangedEvent           = planningmodel.RecordTaskNodeChangedEvent
	maxListedRecordNodeTasks             = planningmodel.MaxListedRecordNodeTasks
	recordNodeTaskReadPermission         = planningmodel.RecordNodeTaskReadPermission
	recordTaskNodeBindingWritePermission = planningmodel.RecordTaskNodeBindingWritePermission

	// The receipt ID identifies the workflow visit without carrying the work-item
	// revision or exposing earlier changes that preceded a migration.
	recordTaskNodeBindingPinSQL = `r.flow_key,r.flow_config_revision,COALESCE((
	SELECT migration.id FROM record_workflow_migrations migration
	WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(r.tenant_id,r.project_id,r.id)
	ORDER BY migration.record_revision DESC LIMIT 1
),''),r.node_lifecycle_stamp::text,task.node_lifecycle_stamp::text`
)

type recordTaskNodeBindingState struct {
	nodeID, stamp, workflowID, visitID, parentLifecycle, taskLifecycle string
	workflowRevision                                                   int64
}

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

func loadRecordTaskNodeBinding(ctx context.Context, access planAccess, parentID, taskID string) (recordTaskNodeBindingState, error) {
	var state recordTaskNodeBindingState
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(binding.owner_node_id,''),direct_task.node_binding_stamp::text,`+recordTaskNodeBindingPinSQL+`
		FROM records r
		JOIN tasks direct_task ON (direct_task.tenant_id,direct_task.project_id,direct_task.owner_id)=(r.tenant_id,r.project_id,r.id)
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=(direct_task.tenant_id,direct_task.project_id,direct_task.id)
		LEFT JOIN record_node_task_bindings binding ON `+planningtx.CurrentRecordTaskNodeScopeSQL+` AND binding.task_id=task.id
		WHERE (r.tenant_id,r.project_id,r.id,task.id)=($1,$2,$3,$4)`,
		access.actor.TenantID(), access.projectID, parentID, taskID).
		Scan(&state.nodeID, &state.stamp, &state.workflowID, &state.workflowRevision, &state.visitID, &state.parentLifecycle, &state.taskLifecycle)
	if errors.Is(err, sql.ErrNoRows) {
		return recordTaskNodeBindingState{}, recordTaskNotFound()
	}
	return state, err
}

func staleTaskNodeBindingRevision() error {
	return conflict("stale_task_node_binding_revision", "任务的节点归属已更新，请刷新后重试")
}

func (state *recordTaskNodeBindingState) rotateStamp(ctx context.Context, access planAccess, parentID, taskID string) error {
	err := access.tx.QueryRowContext(ctx, `UPDATE tasks SET node_binding_stamp=gen_random_uuid()
		WHERE (tenant_id,project_id,owner_id,id,node_binding_stamp)=($1,$2,$3,$4,$5::uuid)
		RETURNING node_binding_stamp::text`, access.actor.TenantID(), access.projectID, parentID, taskID, state.stamp).Scan(&state.stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return staleTaskNodeBindingRevision()
	}
	return err
}

func recordTaskNotFound() error {
	return planningbiz.Missing("record_task_not_found", "此任务不属于当前工作项或无法访问")
}

func recordNodeTaskNotFound() error {
	return planningbiz.Missing("record_node_task_not_found", "当前流程节点不存在或无法访问")
}

func validateRecordTaskOwnerNode(ctx context.Context, access planAccess, parent workitemmodel.Record, nodeID string, requireUpdate bool) error {
	if !configIdentifier.MatchString(nodeID) {
		return planningbiz.Invalid("invalid_task_owner_node", "请选择有效的所属节点")
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return err
	}
	flow, err := reader.RecordNodeFlowTx(ctx, access.tx, access.actor.TenantID(), access.projectID, parent.ID)
	if err != nil {
		return err
	}
	if flow == nil || flow.NodeFlow == nil {
		return recordNodeTaskNotFound()
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return node.ID == nodeID && node.Completion != workitemmodel.AutomaticNodeCompletion
	})
	if index < 0 {
		return recordNodeTaskNotFound()
	}
	node := flow.NodeFlow.Nodes[index]
	if node.Restricted && !access.admin {
		if access.actor.IsApplication() {
			return recordNodeTaskNotFound()
		}
		var explicit []string
		if node.AssigneeMode != workitemmodel.NodeAssigneeModeRoleLinked {
			sets, err := reader.LoadRecordNodeAssigneeSetsTx(ctx, access.tx, access.actor.TenantID(), access.projectID, parent.ID)
			if err != nil {
				return err
			}
			explicit = sets[nodeID]
		}
		owners, _, err := reader.ResolveRecordNodeAssigneesTx(ctx, access.tx, access.actor.TenantID(), access.projectID, parent.ID, parent.RoleAssignments, node, explicit)
		if err != nil {
			return err
		}
		if !owners[access.memberID()] {
			delegation, err := reader.ResolveBusinessLineNodeGrantTx(ctx, access.tx, access.workItemAccess(), parent)
			if err != nil {
				return err
			}
			if delegation != businessLineNodeSuperAdmin {
				return recordNodeTaskNotFound()
			}
		}
	}
	if requireUpdate {
		return requireRecordTaskNodeUpdate(ctx, access, parent)
	}
	return nil
}

func requireRecordTaskNodeUpdate(ctx context.Context, access planAccess, record workitemmodel.Record) error {
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	return action.requireUpdate(ctx, access, record, access.writing)
}

func recordAuthorizationSubject(actor planningbiz.Actor) (authz.Subject, error) {
	if actor.Subject == (authz.Subject{}) {
		if actor.IsApplication() {
			return authz.Subject{}, planningbiz.InvalidApplicationToken()
		}
		return authz.Subject{}, planningbiz.Missing("project_not_found", "项目不存在或无法访问")
	}
	return actor.Subject, nil
}

// ListRecordNodeTasks returns the caller-visible tasks bound to one manual workflow node.
// The tasks of an archived work item are archived with it and stay readable.
func (s *Service) ListRecordNodeTasks(ctx context.Context, actor planningbiz.Actor, projectID, recordID, nodeID string) (planningbiz.RecordNodeTasks, error) {
	var result planningbiz.RecordNodeTasks
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, formAuthority, err := s.authorizePlanRecordRead(ctx, tx, actor, projectID, recordNodeTaskReadPermission)
		if err != nil {
			return err
		}
		if formAuthority.revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		activeOnly := actor.IsApplication()
		if err := access.requireRecordVisibility(ctx, recordID, activeOnly); err != nil {
			return err
		}
		parent, err := lookupRecord(ctx, tx, actor.TenantID(), projectID, recordID, !activeOnly)
		if err != nil {
			return err
		}
		if err := validateRecordTaskOwnerNode(ctx, access, parent, nodeID, false); err != nil {
			return err
		}
		canManage := formAuthority.canEdit && parent.ArchivedAt == nil
		if canManage {
			action, err := access.loadRecordActionAccess(ctx, recordID)
			if err != nil {
				return err
			}
			canManage, err = action.allows(ctx, access, parent, action.policy.Update, false)
			if err != nil {
				return err
			}
		}
		items, err := listRecordNodeTasks(ctx, access, recordID, nodeID)
		if err != nil {
			return err
		}
		truncated := len(items) > maxListedRecordNodeTasks
		if truncated {
			items = items[:maxListedRecordNodeTasks]
		}
		if canManage && len(items) > 0 {
			rows := make([]planningbiz.RecordPlanRow, len(items))
			for i, item := range items {
				rows[i] = planningbiz.RecordPlanRow{Kind: "task", RecordID: item.ID, AssigneeIDs: item.AssigneeIDs}
			}
			if err := projectRecordPlanTaskEditAccess(ctx, access, rows, false); err != nil {
				return err
			}
			for i, row := range rows {
				items[i].CanMove = row.CanEditTaskDependencies
			}
		}
		result = planningbiz.RecordNodeTasks{Items: sliceOrEmpty(items), CanManage: canManage, Truncated: truncated}
		return nil
	})
	return result, err
}

func listRecordNodeTasks(ctx context.Context, access planAccess, recordID, nodeID string) ([]RecordNodeTask, error) {
	subject, err := recordAuthorizationSubject(access.actor)
	if err != nil {
		return nil, err
	}
	_qRows, _qErr := access.tx.QueryContext(ctx, `SELECT task.id,task.title,task.type_id,task.status,
		COALESCE((SELECT jsonb_agg(a.member_id ORDER BY a.member_id) FROM record_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id)=(task.tenant_id,task.project_id,task.id)), '[]'::jsonb),
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),''),task.estimate_minutes,
		(SELECT direct_task.node_binding_stamp::text FROM tasks direct_task
			WHERE (direct_task.tenant_id,direct_task.project_id,direct_task.id)=(task.tenant_id,task.project_id,task.id)),
		`+recordTaskNodeBindingPinSQL+` FROM records r JOIN record_node_task_bindings binding ON `+planningtx.CurrentRecordTaskNodeScopeSQL+`
	JOIN records task ON (task.tenant_id,task.project_id,task.id)=
		(binding.tenant_id,binding.project_id,binding.task_id)
	WHERE (r.tenant_id,r.project_id,r.id,binding.owner_node_id)=($1,$2,$3,$4)
	AND (task.archived_at IS NULL OR r.archived_at IS NOT NULL) AND `+authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)+`
		ORDER BY task.id LIMIT $7`, access.actor.TenantID(), access.projectID, recordID, nodeID, access.memberID(), access.admin, maxListedRecordNodeTasks+1)
	return scanRows(_qRows, _qErr, func(row scanner) (RecordNodeTask, error) {
		var result RecordNodeTask
		var assignees []byte
		var schedule planningbiz.Schedule
		binding := recordTaskNodeBindingState{nodeID: nodeID}
		if err := row.Scan(&result.ID, &result.Title, &result.TypeID, &result.Status, &assignees,
			&schedule.StartDate, &schedule.DueDate, &schedule.EstimateMinutes,
			&binding.stamp, &binding.workflowID, &binding.workflowRevision, &binding.visitID,
			&binding.parentLifecycle, &binding.taskLifecycle); err != nil {
			return result, err
		}
		if schedule.StartDate != "" || schedule.DueDate != "" || schedule.EstimateMinutes != nil {
			result.Schedule = &schedule
		}
		if err := json.Unmarshal(assignees, &result.AssigneeIDs); err != nil {
			return result, err
		}
		revision, err := binding.revision(subject, access.projectID, recordID, result.ID)
		result.BindingRevision = revision
		return result, err
	})
}

// GetRecordTaskNodeBinding returns a direct child task's current workflow node binding and CAS revision.
func (s *Service) GetRecordTaskNodeBinding(ctx context.Context, actor planningbiz.Actor, projectID, recordID, taskID string) (planningbiz.RecordTaskNodeBinding, error) {
	var result planningbiz.RecordTaskNodeBinding
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, formAuthority, err := s.authorizePlanRecordRead(ctx, tx, actor, projectID, recordNodeTaskReadPermission)
		if err != nil {
			return err
		}
		if formAuthority.revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		activeOnly := actor.IsApplication()
		if err := access.requireRecordVisibility(ctx, recordID, activeOnly); err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, taskID, true); err != nil {
			return err
		}
		parent, err := lookupRecord(ctx, tx, actor.TenantID(), projectID, recordID, !activeOnly)
		if err != nil {
			return err
		}
		binding, err := loadRecordTaskNodeBinding(ctx, access, recordID, taskID)
		if err != nil {
			return err
		}
		if binding.nodeID != "" {
			if err := validateRecordTaskOwnerNode(ctx, access, parent, binding.nodeID, false); err != nil {
				return err
			}
		}
		subject, err := recordAuthorizationSubject(actor)
		if err != nil {
			return err
		}
		revision, err := binding.revision(subject, access.projectID, recordID, taskID)
		if err != nil {
			return err
		}
		result = planningbiz.RecordTaskNodeBinding{TaskID: taskID, NodeID: binding.nodeID, BindingRevision: revision}
		return nil
	})
	return result, err
}

// SetRecordTaskNode moves or detaches a direct child task's owning workflow node under CAS.
func (s *Service) SetRecordTaskNode(ctx context.Context, actor planningbiz.Actor, projectID, recordID, taskID string, input planningbiz.SetRecordTaskNodeInput) (planningbiz.RecordTaskNodeBinding, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	if !input.BindingRevision.Valid() {
		return planningbiz.RecordTaskNodeBinding{}, planningbiz.Invalid("invalid_revision", "须提供任务节点归属的当前修订")
	}
	permission, ok := authz.PermissionByID(recordTaskNodeBindingWritePermission)
	if !ok || permission.InstallationScope == "" || permission.AdditionalInstallationScope == "" {
		return planningbiz.RecordTaskNodeBinding{}, authz.ErrInvalidContext
	}
	var result planningbiz.RecordTaskNodeBinding
	err := s.writeProjectWithTenantGuard(ctx, actor, projectID, permission.InstallationScope, true, func(tx *sql.Tx, _ int64) error {
		authorization, err := recordAuthorizationContext(tx, actor, projectID, permission.ID())
		if err != nil {
			return err
		}
		if authorization.Subject().Kind() == authz.Installation {
			if err := appInstallationAccess(ctx, authorization.Transaction(), actor, permission.AdditionalInstallationScope, false); err != nil {
				return err
			}
		}
		access, err := s.loadPlanWriteAccess(ctx, authorization.Transaction(), actor, authorization.ProjectID())
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, taskID, true); err != nil {
			return err
		}
		parent, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		task, err := findRecord(ctx, tx, actor.TenantID(), projectID, taskID)
		if err != nil {
			return err
		}
		if task.OwnerID != parent.ID {
			return recordTaskNotFound()
		}
		if err := requireRecordTaskNodeUpdate(ctx, access, parent); err != nil {
			return err
		}
		if err := requireRecordTaskNodeUpdate(ctx, access, task); err != nil {
			return err
		}
		binding, err := loadRecordTaskNodeBinding(ctx, access, recordID, taskID)
		if err != nil {
			return err
		}
		previous := binding.nodeID
		if previous != "" {
			if err := validateRecordTaskOwnerNode(ctx, access, parent, previous, false); err != nil {
				return err
			}
		}
		if input.NodeID != "" && input.NodeID != previous {
			if err := validateRecordTaskOwnerNode(ctx, access, parent, input.NodeID, false); err != nil {
				return err
			}
		}
		revision, err := binding.revision(authorization.Subject(), access.projectID, recordID, taskID)
		if err != nil {
			return err
		}
		if revision != input.BindingRevision {
			return staleTaskNodeBindingRevision()
		}
		if input.NodeID != previous {
			dueDate := ""
			if task.Schedule != nil {
				dueDate = task.Schedule.DueDate
			}
			if err := saveRecordTaskNodeBinding(ctx, access, recordID, task.ID, dueDate, input.NodeID); err != nil {
				return err
			}
			if err := binding.rotateStamp(ctx, access, recordID, taskID); err != nil {
				return err
			}
			if err := bumpPlanDependencyRevision(ctx, access, &task); err != nil {
				return err
			}
			if err := appendRecordTaskNodeChanged(ctx, access, recordID, task.ID, task.Revision, previous, input.NodeID); err != nil {
				return err
			}
			binding.nodeID = input.NodeID
			revision, err = binding.revision(authorization.Subject(), access.projectID, recordID, taskID)
			if err != nil {
				return err
			}
		}
		result = planningbiz.RecordTaskNodeBinding{TaskID: taskID, NodeID: input.NodeID, BindingRevision: revision}
		return nil
	})
	return result, err
}

func saveRecordTaskNodeBinding(ctx context.Context, access planAccess, recordID, taskID, dueDate, nodeID string) error {
	tx, tenantID, projectID := access.tx, access.tenantID(), access.projectID
	if nodeID == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM record_node_task_bindings WHERE (tenant_id,project_id,task_id)=($1,$2,$3)`, tenantID, projectID, taskID)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO record_node_task_bindings
		(tenant_id,project_id,task_id,owner_id,owner_type_id,owner_flow_revision,owner_flow_key,owner_workflow_epoch,owner_node_id)
		SELECT r.tenant_id,r.project_id,t.id,r.id,r.type_id,r.flow_config_revision,r.flow_key,`+planningtx.RecordWorkflowEpochForRecordSQL+`,$5
		FROM records r JOIN records t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,$4)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		ON CONFLICT (tenant_id,project_id,task_id) DO UPDATE SET owner_flow_revision=EXCLUDED.owner_flow_revision,
			owner_flow_key=EXCLUDED.owner_flow_key,owner_workflow_epoch=EXCLUDED.owner_workflow_epoch,owner_node_id=EXCLUDED.owner_node_id`,
		tenantID, projectID, recordID, taskID, nodeID)
	if err != nil {
		return err
	}
	return validateRecordMilestoneTaskDue(ctx, access, taskID, dueDate)
}

func appendRecordTaskNodeChanged(ctx context.Context, access planAccess, recordID, taskID string, taskRevision int64, before, after string) error {
	var workflowID string
	var workflowRevision, workflowEpoch int64
	if err := access.tx.QueryRowContext(ctx, `SELECT r.flow_key,r.flow_config_revision,`+planningtx.RecordWorkflowEpochForRecordSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, access.tenantID(), access.projectID, recordID).
		Scan(&workflowID, &workflowRevision, &workflowEpoch); err != nil {
		return err
	}
	return access.appendEvent(ctx, recordTaskNodeChangedEvent, "work_item_node_task", taskID, taskRevision,
		map[string]any{"ownerId": recordID, "previousNodeId": before, "nodeId": after,
			"workflowId": workflowID, "workflowRevision": workflowRevision, "workflowEpoch": workflowEpoch})
}
