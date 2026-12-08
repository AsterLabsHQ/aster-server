package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/authz"

	"ones.local/backend/internal/authzsql"
)

const (
	recordTaskNodeChangedEvent           = "work_item.task_node_changed"
	maxListedRecordNodeTasks             = 100
	recordNodeTaskReadPermission         = "record_node_task.read"
	recordTaskNodeBindingWritePermission = "record_node_task.change_binding"
)

type RecordNodeTask struct {
	ID              string                        `json:"id"`
	Title           string                        `json:"title"`
	TypeID          string                        `json:"typeId"`
	Status          string                        `json:"status"`
	BindingRevision RecordTaskNodeBindingRevision `json:"bindingRevision"`
	AssigneeIDs     []string                      `json:"assigneeIds,omitempty"`
	Schedule        *Schedule                     `json:"schedule,omitempty"`
	CanMove         bool                          `json:"canMove,omitempty"`
}

type RecordNodeTasks struct {
	Items     []RecordNodeTask `json:"items"`
	Truncated bool             `json:"truncated,omitempty"`
	CanManage bool             `json:"canManage"`
}

type SetRecordTaskNodeInput struct {
	BindingRevision RecordTaskNodeBindingRevision `json:"bindingRevision"`
	NodeID          string                        `json:"nodeId"`
}

type RecordTaskNodeBinding struct {
	TaskID          string                        `json:"taskId"`
	NodeID          string                        `json:"nodeId,omitempty"`
	BindingRevision RecordTaskNodeBindingRevision `json:"bindingRevision"`
}

func recordNodeTaskNotFound() error {
	return missing("record_node_task_not_found", "当前流程节点不存在或无法访问")
}

func validateRecordTaskOwnerNode(ctx context.Context, access recordAccess, parent Record, nodeID string, requireUpdate bool) error {
	if !configIdentifier.MatchString(nodeID) {
		return invalid("invalid_task_owner_node", "请选择有效的所属节点")
	}
	flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, parent.ID)
	if err != nil {
		return err
	}
	if flow == nil || flow.NodeFlow == nil {
		return recordNodeTaskNotFound()
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
		return node.ID == nodeID && node.Completion != automaticNodeCompletion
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
		if effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
			sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID, access.projectID, parent.ID)
			if err != nil {
				return err
			}
			explicit = sets[nodeID]
		}
		owners, _, err := resolveRecordNodeAssignees(ctx, access.tx, access.actor.TenantID, access.projectID, parent.ID, parent.RoleAssignments, node, explicit)
		if err != nil {
			return err
		}
		if !owners[access.memberID()] {
			delegation, err := resolveBusinessLineNodeGrant(ctx, access, parent)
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

func requireRecordTaskNodeUpdate(ctx context.Context, access recordAccess, record Record) error {
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	return action.require(ctx, access, record, action.policy.Update, access.writing)
}

// Match the published parent flow and its current visit. Migrating away and
// back to the same definitions must not restore a prior node assignment.
const currentRecordTaskNodeScope = `(binding.tenant_id,binding.project_id,binding.owner_id,binding.owner_flow_revision,binding.owner_flow_key,binding.owner_workflow_epoch)
	= (r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key,` + recordWorkflowEpochForRecordSQL + `)`

// Node task lists and dynamic estimates share visibility and ownership. Each
// caller applies its own projection and any presentation limit.
func visibleRecordNodeTasksSQL() string {
	return parameterizedVisibleRecordNodeTasksSQL("$1", "$2", "$3", "$4", "$5", "$6")
}

func parameterizedVisibleRecordNodeTasksSQL(tenant, project, record, node, member, admin string) string {
	return `FROM records r JOIN record_node_task_bindings binding ON ` + currentRecordTaskNodeScope + `
	JOIN records task ON (task.tenant_id,task.project_id,task.id)=
		(binding.tenant_id,binding.project_id,binding.task_id)
	WHERE (r.tenant_id,r.project_id,r.id,binding.owner_node_id)=(` + tenant + `,` + project + `,` + record + `,` + node + `)
	AND task.archived_at IS NULL AND ` + authzsql.RowVisible(authzsql.Table("task"), authzsql.Ref(member), authzsql.Ref(admin), authzsql.NotDeleted)
}

func (s *Store) ListRecordNodeTasks(ctx context.Context, actor Principal, projectID, recordID, nodeID string) (RecordNodeTasks, error) {
	ctx = s.withWorkItemWriter(ctx)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return RecordNodeTasks{}, err
	}
	defer tx.Rollback()
	access, formAuthority, err := authorizePlanRecordRead(ctx, tx, actor, projectID, recordNodeTaskReadPermission)
	if err != nil {
		return RecordNodeTasks{}, err
	}
	if formAuthority.revision == 0 {
		return RecordNodeTasks{}, conflict("project_unpublished", "项目配置尚未发布")
	}
	canManage := formAuthority.canEdit
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RecordNodeTasks{}, err
	}
	parent, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordNodeTasks{}, err
	}
	if err := validateRecordTaskOwnerNode(ctx, access, parent, nodeID, false); err != nil {
		return RecordNodeTasks{}, err
	}
	if canManage {
		action, err := access.loadRecordActionAccess(ctx, recordID)
		if err != nil {
			return RecordNodeTasks{}, err
		}
		canManage, err = action.allows(ctx, access, parent, action.policy.Update, false)
		if err != nil {
			return RecordNodeTasks{}, err
		}
	}
	items, err := listRecordNodeTasks(ctx, access, recordID, nodeID)
	if err != nil {
		return RecordNodeTasks{}, err
	}
	truncated := len(items) > maxListedRecordNodeTasks
	if truncated {
		items = items[:maxListedRecordNodeTasks]
	}
	if canManage && len(items) > 0 {
		rows := make([]RecordPlanRow, len(items))
		for i, item := range items {
			rows[i] = RecordPlanRow{Kind: "task", RecordID: item.ID, AssigneeIDs: item.AssigneeIDs}
		}
		if err := projectRecordPlanTaskEditAccess(ctx, access, rows, false); err != nil {
			return RecordNodeTasks{}, err
		}
		for i, row := range rows {
			items[i].CanMove = row.CanEditTaskDependencies
		}
	}
	return RecordNodeTasks{Items: sliceOrEmpty(items), CanManage: canManage, Truncated: truncated}, tx.Commit()
}

func listRecordNodeTasks(ctx context.Context, access recordAccess, recordID, nodeID string) ([]RecordNodeTask, error) {
	subject, err := recordAuthorizationSubject(access.actor)
	if err != nil {
		return nil, err
	}
	return queryRows(ctx, access.tx, func(row scanner) (RecordNodeTask, error) {
		var result RecordNodeTask
		var assignees []byte
		var schedule Schedule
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
	}, `SELECT task.id,task.title,task.type_id,task.status,
		COALESCE((SELECT jsonb_agg(a.member_id ORDER BY a.member_id) FROM record_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id)=(task.tenant_id,task.project_id,task.id)), '[]'::jsonb),
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),''),task.estimate_minutes,
		(SELECT direct_task.node_binding_stamp::text FROM tasks direct_task
			WHERE (direct_task.tenant_id,direct_task.project_id,direct_task.id)=(task.tenant_id,task.project_id,task.id)),
		`+recordTaskNodeBindingPinSQL+` `+visibleRecordNodeTasksSQL()+`
		ORDER BY task.id LIMIT $7`, access.actor.TenantID, access.projectID, recordID, nodeID, access.memberID(), access.admin, maxListedRecordNodeTasks+1)
}

func (s *Store) GetRecordTaskNodeBinding(ctx context.Context, actor Principal, projectID, recordID, taskID string) (RecordTaskNodeBinding, error) {
	ctx = s.withWorkItemWriter(ctx)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return RecordTaskNodeBinding{}, err
	}
	defer tx.Rollback()
	access, formAuthority, err := authorizePlanRecordRead(ctx, tx, actor, projectID, recordNodeTaskReadPermission)
	if err != nil {
		return RecordTaskNodeBinding{}, err
	}
	if formAuthority.revision == 0 {
		return RecordTaskNodeBinding{}, conflict("project_unpublished", "项目配置尚未发布")
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RecordTaskNodeBinding{}, err
	}
	if err := access.requireRecordVisibility(ctx, taskID, true); err != nil {
		return RecordTaskNodeBinding{}, err
	}
	parent, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordTaskNodeBinding{}, err
	}
	binding, err := loadRecordTaskNodeBinding(ctx, access, recordID, taskID)
	if err != nil {
		return RecordTaskNodeBinding{}, err
	}
	if binding.nodeID != "" {
		if err := validateRecordTaskOwnerNode(ctx, access, parent, binding.nodeID, false); err != nil {
			return RecordTaskNodeBinding{}, err
		}
	}
	subject, err := recordAuthorizationSubject(actor)
	if err != nil {
		return RecordTaskNodeBinding{}, err
	}
	revision, err := binding.revision(subject, access.projectID, recordID, taskID)
	if err != nil {
		return RecordTaskNodeBinding{}, err
	}
	return RecordTaskNodeBinding{TaskID: taskID, NodeID: binding.nodeID, BindingRevision: revision}, tx.Commit()
}

func (s *Store) SetRecordTaskNode(ctx context.Context, actor Principal, projectID, recordID, taskID string,
	input SetRecordTaskNodeInput) (RecordTaskNodeBinding, error) {
	ctx = s.withNotificationWriter(ctx)
	if !input.BindingRevision.Valid() {
		return RecordTaskNodeBinding{}, invalid("invalid_revision", "须提供任务节点归属的当前修订")
	}
	permission, ok := authz.PermissionByID(recordTaskNodeBindingWritePermission)
	if !ok || permission.InstallationScope == "" || permission.AdditionalInstallationScope == "" {
		return RecordTaskNodeBinding{}, authz.ErrInvalidContext
	}
	var result RecordTaskNodeBinding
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
		access, err := loadRecordWriteAccess(ctx, authorization.Transaction(), actor, authorization.ProjectID())
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, taskID, true); err != nil {
			return err
		}
		parent, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
		if err != nil {
			return err
		}
		task, err := findRecord(ctx, tx, actor.TenantID, projectID, taskID)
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
			if err := saveRecordTaskNodeBinding(ctx, access, recordID, task, input.NodeID); err != nil {
				return err
			}
			if err := binding.rotateStamp(ctx, access, recordID, taskID); err != nil {
				return err
			}
			if err := bumpPlanDependencyRevision(ctx, tx, actor.TenantID, projectID, &task); err != nil {
				return err
			}
			if err := appendRecordTaskNodeChanged(ctx, tx, actor, projectID, recordID, task, previous, input.NodeID); err != nil {
				return err
			}
			binding.nodeID = input.NodeID
			revision, err = binding.revision(authorization.Subject(), access.projectID, recordID, taskID)
			if err != nil {
				return err
			}
		}
		result = RecordTaskNodeBinding{TaskID: taskID, NodeID: input.NodeID, BindingRevision: revision}
		return nil
	})
	return result, err
}

func saveRecordTaskNodeBinding(ctx context.Context, access recordAccess, recordID string, task Record, nodeID string) error {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	taskID := task.ID
	if nodeID == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM record_node_task_bindings WHERE (tenant_id,project_id,task_id)=($1,$2,$3)`, tenantID, projectID, taskID)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO record_node_task_bindings
		(tenant_id,project_id,task_id,owner_id,owner_type_id,owner_flow_revision,owner_flow_key,owner_workflow_epoch,owner_node_id)
		SELECT r.tenant_id,r.project_id,t.id,r.id,r.type_id,r.flow_config_revision,r.flow_key,`+recordWorkflowEpochForRecordSQL+`,$5
		FROM records r JOIN records t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,$4)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		ON CONFLICT (tenant_id,project_id,task_id) DO UPDATE SET owner_flow_revision=EXCLUDED.owner_flow_revision,
			owner_flow_key=EXCLUDED.owner_flow_key,owner_workflow_epoch=EXCLUDED.owner_workflow_epoch,owner_node_id=EXCLUDED.owner_node_id`,
		tenantID, projectID, recordID, taskID, nodeID)
	if err != nil {
		return err
	}
	_, dueDate, _ := task.Schedule.columns()
	return validateRecordMilestoneTaskDue(ctx, access, task, dueDate)
}

func appendRecordTaskNodeChanged(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string, task Record, before, after string) error {
	var workflowID string
	var workflowRevision, workflowEpoch int64
	if err := tx.QueryRowContext(ctx, `SELECT r.flow_key,r.flow_config_revision,`+recordWorkflowEpochForRecordSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, actor.TenantID, projectID, recordID).
		Scan(&workflowID, &workflowRevision, &workflowEpoch); err != nil {
		return err
	}
	return appendEvent(ctx, tx, actor, projectID, recordTaskNodeChangedEvent,
		eventResource{Type: "work_item_node_task", ID: task.ID, Revision: task.Revision},
		map[string]any{"ownerId": recordID, "previousNodeId": before, "nodeId": after,
			"workflowId": workflowID, "workflowRevision": workflowRevision, "workflowEpoch": workflowEpoch})
}
