package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"ones.local/backend/internal/authzsql"
)

type TrimRecordReviewElementInput struct {
	Revision      RecordNodeRevision `json:"revision"`
	Attempt       int                `json:"attempt"`
	DeliverableID string             `json:"deliverableId"`
}

type AddRecordReviewElementInput struct {
	Revision   RecordNodeRevision `json:"revision"`
	Attempt    int                `json:"attempt"`
	ElementKey string             `json:"elementKey"`
}

type recordReviewNodeScope struct {
	recordAccess
	source             Record
	node               ProjectWorkflowNode
	attempt            int
	purpose            recordNodeRevisionPurpose
	expectedRevision   RecordNodeRevision
	flowConfigRevision int64
	workflowEpoch      int64
}

func (s *Store) TrimRecordReviewElement(ctx context.Context, actor Principal, projectID, recordID, nodeID string,
	input TrimRecordReviewElementInput) (RecordNodeFlow, error) {
	ctx = s.withNotificationWriter(ctx)
	if !ValidWorkItemID(input.DeliverableID) {
		return RecordNodeFlow{}, invalid("invalid_review_element_record", "请选择有效的要素工作项")
	}
	return s.writeRecordReviewElement(ctx, actor, projectID, recordID, nodeID, input.Revision, input.Attempt,
		recordNodeReviewTrimRevision, recordReviewElementTrimmedEvent, func(scope recordReviewNodeScope) (string, error) {
			return input.DeliverableID, scope.trim(ctx, input.DeliverableID)
		})
}

func (s *Store) AddRecordReviewElement(ctx context.Context, actor Principal, projectID, recordID, nodeID string,
	input AddRecordReviewElementInput) (RecordNodeFlow, error) {
	ctx = s.withNotificationWriter(ctx)
	if !configIdentifier.MatchString(input.ElementKey) {
		return RecordNodeFlow{}, invalid("invalid_review_element_key", "请选择有效的共享评审要素")
	}
	return s.writeRecordReviewElement(ctx, actor, projectID, recordID, nodeID, input.Revision, input.Attempt,
		recordNodeReviewAddRevision, recordReviewElementAddedEvent, func(scope recordReviewNodeScope) (string, error) {
			return scope.add(ctx, input.ElementKey)
		})
}

func reviewElementAddAuthorityRequired() error {
	return &Error{Status: 403, Code: "review_element_add_authority_required",
		Message: "手动添加评审要素需要当前租户管理员及项目直接管理员权限"}
}

func (s *Store) writeRecordReviewElement(ctx context.Context, actor Principal, projectID, recordID, nodeID string,
	revision RecordNodeRevision, attempt int, purpose recordNodeRevisionPurpose, eventType string, apply func(recordReviewNodeScope) (string, error)) (RecordNodeFlow, error) {
	if actor.IsApplication() {
		return RecordNodeFlow{}, applicationOperationForbidden()
	}
	if !ValidWorkItemID(recordID) || !configIdentifier.MatchString(nodeID) || !revision.Valid() || attempt < 1 {
		return RecordNodeFlow{}, invalid("invalid_review_element_action", "请提供有效的工作项、节点、评审操作修订号和节点轮次")
	}
	var result RecordNodeFlow
	command := func(access recordAccess, _ int64) error {
		tx := access.tx
		scope, flow, err := access.prepareReviewNodeWrite(ctx, recordID, nodeID, revision, attempt, purpose)
		if err != nil {
			return err
		}
		deliverableID, err := apply(scope)
		if err != nil {
			return err
		}
		source := scope.source
		if err := tx.QueryRowContext(ctx, `UPDATE records SET revision=revision+1
			WHERE (tenant_id,project_id,id)=($1,$2,$3) RETURNING revision`, actor.TenantID, projectID, recordID).Scan(&source.Revision); err != nil {
			return err
		}
		if err := appendEvent(ctx, tx, actor, projectID, eventType, recordResource(source), map[string]string{
			"workflowId": source.WorkflowID, "nodeId": nodeID, "deliverableId": deliverableID,
		}); err != nil {
			return err
		}
		if _, err := reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, source.ID, deliverableID); err != nil {
			return err
		}
		source, err = findRecord(ctx, tx, actor.TenantID, projectID, recordID)
		if err != nil {
			return err
		}
		state, err := loadRecordNodeState(ctx, tx, actor.TenantID, projectID, recordID, flow.NodeFlow.Nodes)
		if err != nil {
			return err
		}
		result, err = projectNodeFlowForAccess(ctx, access, source, flow, state)
		return err
	}
	denied := recordLifecycleTopologyAuthorityRequired()
	if purpose == recordNodeReviewAddRevision {
		denied = reviewElementAddAuthorityRequired()
	}
	// Add examines protected generation state. Trim deletes a work item and
	// must evaluate the complete lifecycle graph before modifying the binding.
	err := s.writeCompleteProject(ctx, actor, projectID, denied, command)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	return result, nil
}

func (access recordAccess) prepareReviewNodeWrite(ctx context.Context, recordID, nodeID string,
	revision RecordNodeRevision, attempt int, purpose recordNodeRevisionPurpose) (recordReviewNodeScope, recordFlowSnapshot, error) {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	var scope recordReviewNodeScope
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return scope, recordFlowSnapshot{}, err
	}
	record, err := findRecord(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return scope, recordFlowSnapshot{}, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return scope, recordFlowSnapshot{}, err
	}
	nodeIndex := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == nodeID })
	if nodeIndex < 0 {
		return scope, recordFlowSnapshot{}, missing("node_not_found", "节点不存在")
	}
	node := flow.NodeFlow.Nodes[nodeIndex]
	if err := access.requireReviewNodeAuthority(ctx, record, node, purpose != recordNodeReviewIssueRevision); err != nil {
		return scope, recordFlowSnapshot{}, err
	}
	index, exists := state.currentAttempts()[nodeID]
	if exists && state.Attempts[index].Attempt != attempt {
		return scope, recordFlowSnapshot{}, conflict("node_attempt_conflict", "节点已进入别的处理轮次，请刷新后重试")
	}
	if !exists || state.Attempts[index].State != nodeActive {
		return scope, recordFlowSnapshot{}, conflict("node_not_active", "只有进行中的节点可执行评审操作")
	}
	scope = recordReviewNodeScope{recordAccess: access, source: record, node: node, attempt: attempt, purpose: purpose, expectedRevision: revision}
	err = tx.QueryRowContext(ctx, `SELECT r.flow_config_revision,`+recordWorkflowEpochForRecordSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`,
		tenantID, projectID, recordID).Scan(&scope.flowConfigRevision, &scope.workflowEpoch)
	return scope, flow, err
}

func actorHasReviewNodeTrimRole(record Record, node ProjectWorkflowNode, memberID string) bool {
	return slices.ContainsFunc(node.TrimRoleIDs, func(role string) bool {
		return !slices.Contains(record.inactiveRoleIDs, role) && slices.Contains(record.RoleAssignments[role], memberID)
	})
}

func (access recordAccess) requireReviewNodeAuthority(ctx context.Context, record Record, node ProjectWorkflowNode, useTrimRoles bool) error {
	if access.admin || useTrimRoles && actorHasReviewNodeTrimRole(record, node, access.actor.MemberID) {
		return nil
	}
	if node.Completion != automaticNodeCompletion {
		var explicit []string
		if effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
			sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
			if err != nil {
				return err
			}
			explicit = sets[node.ID]
		}
		eligible, _, err := resolveRecordNodeAssignees(ctx, access.tx, access.actor.TenantID, access.projectID,
			record.ID, record.RoleAssignments, node, explicit)
		if err != nil || eligible[access.actor.MemberID] {
			return err
		}
	}
	if node.Restricted {
		return missing("node_not_found", "节点不存在")
	}
	if !useTrimRoles {
		return &Error{Status: 403, Code: "review_issue_action_forbidden", Message: "只有节点负责人或项目管理员可提出评审问题"}
	}
	return &Error{Status: 403, Code: "review_element_action_forbidden", Message: "只有节点负责人、指定流程角色或项目管理员可调整评审要素"}
}

// Consume the caller's proof only after admitting the exact command and target.
// Stamp updates roll back with the command and are intentionally member-specific.
func (scope recordReviewNodeScope) consumeReviewRevision(ctx context.Context) error {
	request := nodeReviewRevisionRequest(scope.node.ID, scope.attempt, scope.purpose)
	if err := scope.requireRecordNodeRevision(ctx, scope.source, request, scope.expectedRevision); err != nil {
		return err
	}
	_, err := scope.tx.ExecContext(ctx, `INSERT INTO record_node_review_stamps
		(tenant_id,project_id,record_id,node_id,attempt,member_id,purpose) VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (tenant_id,project_id,record_id,node_id,attempt,member_id,purpose)
		DO UPDATE SET stamp=gen_random_uuid()`, scope.actor.TenantID, scope.projectID, scope.source.ID, scope.node.ID,
		scope.attempt, scope.actor.MemberID, scope.purpose)
	return err
}

func (scope recordReviewNodeScope) currentReviewRevision(ctx context.Context) (RecordNodeRevision, error) {
	request := nodeReviewRevisionRequest(scope.node.ID, scope.attempt, scope.purpose)
	revisions, err := scope.loadRecordNodeRevisions(ctx, scope.source, []recordNodeRevisionRequest{request})
	return revisions[request.recordNodeRevisionKey], err
}

func (scope recordReviewNodeScope) trim(ctx context.Context, deliverableID string) error {
	tx, tenantID, projectID := scope.tx, scope.actor.TenantID, scope.projectID
	if err := scope.requireRecordVisibility(ctx, deliverableID, false); err != nil {
		return err
	}
	var trimmable, concluded bool
	err := tx.QueryRowContext(ctx, `SELECT g.trimmable, EXISTS (
		SELECT 1 FROM records r
		JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.node_id)
			=(r.tenant_id,r.project_id,r.id,g.conclusion_node_id)
		WHERE (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.deliverable_id)
			AND `+currentPlanDeliverableConclusionPinSQL+`
			AND NOT COALESCE((attempt.snapshot->>'archivedByWorkflowMigration')::boolean,false)
			AND (jsonb_typeof(attempt.snapshot->'conclusion')='object' OR jsonb_path_exists(attempt.snapshot,
				'$.votes[*] ? (exists(@.conclusionId) && !(exists(@.revokedAt)))'))
		)
		FROM record_plan_generated_deliverables g
		WHERE (g.tenant_id,g.project_id,g.source_id,g.source_node_id,g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch,g.deliverable_id)
			=($1,$2,$3,$4,$5,$6,$7,$8) AND g.binding_state='attached'`, tenantID, projectID, scope.source.ID,
		scope.node.ID, scope.flowConfigRevision, scope.source.WorkflowID, scope.workflowEpoch, deliverableID).Scan(&trimmable, &concluded)
	if errors.Is(err, sql.ErrNoRows) {
		return missing("review_element_not_found", "当前节点没有此评审要素")
	}
	if err != nil {
		return err
	}
	if !trimmable {
		return conflict("review_element_not_trimmable", "此评审要素不允许裁剪")
	}
	if concluded {
		return conflict("review_element_already_concluded", "已有评审结论的要素不能裁剪")
	}
	child, err := findRecordIncludingArchived(ctx, tx, tenantID, projectID, deliverableID)
	if err != nil {
		return err
	}
	if err := scope.consumeReviewRevision(ctx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE record_plan_generated_deliverables SET binding_state='trimmed',trimmed_node_attempt=$4
		WHERE (tenant_id,project_id,deliverable_id)=($1,$2,$3)`, tenantID, projectID, deliverableID, scope.attempt); err != nil {
		return err
	}
	if err := scope.checkRecordRecycleChange(ctx, child, recordDeleteAction, nil, nil); err != nil {
		return err
	}
	_, err = scope.writeRecordDeleted(ctx, child)
	return err
}

func (scope recordReviewNodeScope) add(ctx context.Context, elementKey string) (string, error) {
	tx, tenantID, projectID := scope.tx, scope.actor.TenantID, scope.projectID
	var existingID string
	var deleted bool
	err := tx.QueryRowContext(ctx, `SELECT r.id, r.deleted_at IS NOT NULL
		FROM record_plan_generated_deliverables g
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.deliverable_id)
		WHERE (g.tenant_id,g.project_id,g.source_id,g.source_workflow_epoch,g.source_node_id,g.element_key)=($1,$2,$3,$4,$5,$6)`,
		tenantID, projectID, scope.source.ID, scope.workflowEpoch, scope.node.ID, elementKey).Scan(&existingID, &deleted)
	if err == nil {
		lifecycle := authzsql.NotDeleted
		if deleted {
			lifecycle = authzsql.Deleted
		}
		if err := scope.checkRecordVisibility(ctx, existingID, lifecycle); err != nil {
			var problem *Error
			if errors.As(err, &problem) && problem.Code == "record_not_found" {
				return "", missingReviewElementKey()
			}
			return "", err
		}
		return "", conflict("review_element_already_generated", "此节点已生成过该评审要素")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, scope.flowConfigRevision)
	if err != nil {
		return "", err
	}
	index := slices.IndexFunc(definition.ReviewElements, func(item ProjectReviewElementDefinition) bool { return item.Key == elementKey })
	if index < 0 {
		return "", missingReviewElementKey()
	}
	entry := definition.ReviewElements[index].generation("")
	if plan := scope.node.PlanDeliverables; plan != nil {
		index := slices.IndexFunc(plan.Generate, func(item ProjectPlanDeliverableGeneration) bool { return item.ElementKey == elementKey })
		if index >= 0 {
			entry = plan.Generate[index]
		}
	}
	kind, err := configuredProjectType(definition, scope.source.TypeID)
	if err != nil {
		return "", err
	}
	if err := checkPlanDeliverableGenerationConditions(definition, kind, entry); err != nil {
		return "", err
	}
	if !entry.appliesTo(scope.source.Values) {
		return "", conflict("review_element_condition_unmet", "此工作项不满足评审要素的生成条件")
	}
	if err := scope.consumeReviewRevision(ctx); err != nil {
		return "", err
	}
	if entry.ID == "" {
		entry.ID, err = newSystemID()
		if err != nil {
			return "", err
		}
	}
	source := recordCreation{Record: scope.source, configRevision: scope.flowConfigRevision}
	budget := maxGeneratedPlanDeliverables
	child, err := createRecordPlanDeliverable(ctx, scope.recordAccess, source, scope.workflowEpoch,
		planDeliverableBinding{nodeID: scope.node.ID, ProjectPlanDeliverableGeneration: entry}, &budget)
	return child.ID, err
}

func missingReviewElementKey() error {
	return missing("review_element_not_found", "当前工作流版本中没有可用的共享评审要素")
}

// Recovery keeps an old trim receipt when the source node is no longer in
// that active round. In that case the recovered record has no live binding.
func (access recordAccess) recoverTrimmedRecordReviewElement(ctx context.Context, deliverableID string) error {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	var sourceID string
	err := tx.QueryRowContext(ctx, `WITH candidate AS (
		SELECT g.source_id,r.deleted_at IS NULL AND r.archived_at IS NULL
			AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
				=(r.flow_config_revision,r.flow_key,`+recordWorkflowEpochForRecordSQL+`)
			AND COALESCE(attempt.snapshot->>'state'='active',false) AS rebind
		FROM record_plan_generated_deliverables g
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.source_id)
		LEFT JOIN record_node_attempts attempt
			ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)
				=(g.tenant_id,g.project_id,g.source_id,g.source_node_id,g.trimmed_node_attempt)
		WHERE (g.tenant_id,g.project_id,g.deliverable_id)=($1,$2,$3) AND g.binding_state='trimmed'
	)
	UPDATE record_plan_generated_deliverables g
	SET binding_state=CASE WHEN candidate.rebind THEN 'attached' ELSE 'detached' END,
		trimmed_node_attempt=CASE WHEN candidate.rebind THEN NULL ELSE g.trimmed_node_attempt END
	FROM candidate WHERE (g.tenant_id,g.project_id,g.deliverable_id)=($1,$2,$3)
	RETURNING CASE WHEN candidate.rebind THEN candidate.source_id::text ELSE '' END`,
		tenantID, projectID, deliverableID).Scan(&sourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || sourceID == "" {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE records SET revision=revision+1 WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		tenantID, projectID, sourceID); err != nil {
		return err
	}
	_, err = reconcileDeliverableAutomaticNodes(ctx, tx, access.actor, projectID, sourceID, deliverableID)
	return err
}
