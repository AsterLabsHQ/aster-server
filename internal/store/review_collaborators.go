package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/workitemkit"
)

// ReviewCollaborators binds review domain commands and reads to the existing
// project lock, work-item creation/lifecycle, deliverable, and event rules.
func (s *Store) ReviewCollaborators() reviewkit.Collaborators {
	return reviewkit.Collaborators{
		WithEventHooks:               s.withNotificationWriter,
		NormalizeTitle:               normalizeTitle,
		NormalizeAssignees:           normalizeAssignees,
		BeginCompleteReviewNodeWrite: beginCompleteReviewNodeWriteTx,
		BeginReviewIssueWrite:        beginReviewIssueWriteTx,
		AuthorizeReviewIssueRead:     authorizeReviewIssueReadTx,
	}
}

func reviewPrincipal(actor reviewkit.Actor) (Principal, error) {
	switch actor.Kind() {
	case authz.Member:
		return Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}, nil
	case authz.Installation:
		if actor.Bearer.Subject() == (authz.Subject{}) {
			return Principal{
				TenantID: actor.TenantID(), AppID: actor.ApplicationID(),
				InstallationID: actor.InstallationID(), RequestID: actor.RequestID,
			}, nil
		}
		if actor.Bearer.Subject() != actor.Subject {
			return Principal{}, invalidApplicationToken()
		}
		principal, err := PrincipalFromInstallationBearer(actor.Bearer)
		principal.RequestID = actor.RequestID
		return principal, err
	default:
		return Principal{}, missing("project_not_found", "项目不存在或无法访问")
	}
}

func reviewElementAddAuthorityRequired() error {
	return &Error{Status: 403, Code: "review_element_add_authority_required",
		Message: "手动添加评审要素需要当前租户管理员及项目直接管理员权限"}
}

func missingReviewElementKey() error {
	return missing("review_element_not_found", "当前工作流版本中没有可用的共享评审要素")
}

type recordReviewNodeScope struct {
	recordAccess
	source             Record
	node               ProjectWorkflowNode
	attempt            int
	purpose            recordNodeRevisionPurpose
	flowConfigRevision int64
	workflowEpoch      int64
}

func beginCompleteReviewNodeWriteTx(ctx context.Context, tx *sql.Tx, actor reviewkit.Actor,
	projectID, recordID, nodeID string, attempt int, purpose reviewkit.RevisionPurpose,
) (reviewkit.ReviewNodeWriteScope, error) {
	principal, err := reviewPrincipal(actor)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	denied := recordLifecycleTopologyAuthorityRequired()
	if purpose == reviewkit.RevisionPurposeAdd {
		denied = reviewElementAddAuthorityRequired()
	}
	if err := requireCompleteProjectTenantAdmin(ctx, tx, principal, true, denied); err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	revision, err := requireCompleteProjectAdmin(ctx, tx, principal, projectID, true, denied)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	access := newRecordAccess(tx, principal, projectID)
	access.admin, access.writing = true, true
	scope, flow, err := access.prepareReviewNodeWrite(ctx, recordID, nodeID, attempt, recordNodeRevisionPurpose(purpose))
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	return bindReviewNodeWriteScope(scope, flow, revision), nil
}

func beginReviewIssueWriteTx(ctx context.Context, tx *sql.Tx, actor reviewkit.Actor,
	projectID, recordID, nodeID string, attempt int,
) (reviewkit.ReviewNodeWriteScope, error) {
	principal, err := reviewPrincipal(actor)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	// Preserve Golden Chain 2 lock order: tenant directory share lock, then
	// exclusive project/member lock shared with workflow node completion.
	if err := lockTenantDirectory(ctx, tx, principal.TenantID, false); err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	revision, err := projectRevisionForScope(ctx, tx, principal, projectID, "", true)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	if revision == 0 {
		return reviewkit.ReviewNodeWriteScope{}, conflict("project_unpublished", "项目配置尚未发布")
	}
	access, err := loadRecordWriteAccess(ctx, tx, principal, projectID)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	scope, flow, err := access.prepareReviewNodeWrite(ctx, recordID, nodeID, attempt, recordNodeReviewIssueRevision)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	return bindReviewNodeWriteScope(scope, flow, revision), nil
}

func (access recordAccess) prepareReviewNodeWrite(ctx context.Context, recordID, nodeID string,
	attempt int, purpose recordNodeRevisionPurpose,
) (recordReviewNodeScope, recordFlowSnapshot, error) {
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
	scope = recordReviewNodeScope{recordAccess: access, source: record, node: node, attempt: attempt, purpose: purpose}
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

func bindReviewNodeWriteScope(scope recordReviewNodeScope, flow recordFlowSnapshot, projectRevision int64) reviewkit.ReviewNodeWriteScope {
	tx, actor, tenantID, projectID := scope.tx, scope.actor, scope.actor.TenantID, scope.projectID
	var issueConfig *reviewkit.ReviewIssueConfig
	if scope.node.Issues != nil {
		issueConfig = &reviewkit.ReviewIssueConfig{
			TypeID:     scope.node.Issues.TypeID,
			RelationID: scope.node.Issues.RelationID,
		}
	}
	return reviewkit.ReviewNodeWriteScope{
		SourceID:           scope.source.ID,
		SourceTypeID:       scope.source.TypeID,
		SourceWorkflowID:   scope.source.WorkflowID,
		FlowConfigRevision: scope.flowConfigRevision,
		WorkflowEpoch:      scope.workflowEpoch,
		MemberID:           scope.memberID(),
		Admin:              scope.admin,
		IssueConfig:        issueConfig,
		RequireRecordVisibility: func(ctx context.Context, targetID string, activeOnly bool) error {
			return scope.requireRecordVisibility(ctx, targetID, activeOnly)
		},
		CheckRecordVisibility: func(ctx context.Context, targetID string, deleted bool) error {
			lifecycle := authzsql.NotDeleted
			if deleted {
				lifecycle = authzsql.Deleted
			}
			return scope.checkRecordVisibility(ctx, targetID, lifecycle)
		},
		RequireReviewRevision: func(ctx context.Context, expected reviewkit.RecordNodeRevision) error {
			request := nodeReviewRevisionRequest(scope.node.ID, scope.attempt, scope.purpose)
			return scope.requireRecordNodeRevision(ctx, scope.source, request, expected)
		},
		CurrentReviewRevision: func(ctx context.Context) (reviewkit.RecordNodeRevision, error) {
			request := nodeReviewRevisionRequest(scope.node.ID, scope.attempt, scope.purpose)
			revisions, err := scope.loadRecordNodeRevisions(ctx, scope.source, []recordNodeRevisionRequest{request})
			return revisions[request.recordNodeRevisionKey], err
		},
		PrepareTrimDeliverable: func(ctx context.Context, deliverableID string) (func(context.Context) error, error) {
			if _, err := findRecordIncludingArchived(ctx, tx, tenantID, projectID, deliverableID); err != nil {
				return nil, err
			}
			return func(ctx context.Context) error {
				if _, err := tx.ExecContext(ctx, `UPDATE record_plan_generated_deliverables SET binding_state='trimmed',trimmed_node_attempt=$4
					WHERE (tenant_id,project_id,deliverable_id)=($1,$2,$3)`, tenantID, projectID, deliverableID, scope.attempt); err != nil {
					return err
				}
				pipeline, err := recordPipelineFrom(ctx)
				if err != nil {
					return err
				}
				accessCtx, err := workItemAccessFromRecordAccess(scope.recordAccess)
				if err != nil {
					return err
				}
				return pipeline.DeleteTrimmedDeliverableTx(ctx, tx, accessCtx, deliverableID)
			}, nil
		},
		PrepareAddReviewElement: func(ctx context.Context, elementKey string) (reviewkit.PreparedReviewElementAdd, error) {
			definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, scope.flowConfigRevision)
			if err != nil {
				return reviewkit.PreparedReviewElementAdd{}, err
			}
			index := slices.IndexFunc(definition.ReviewElements, func(item ProjectReviewElementDefinition) bool { return item.Key == elementKey })
			if index < 0 {
				return reviewkit.PreparedReviewElementAdd{}, missingReviewElementKey()
			}
			entry := definition.ReviewElements[index].Generation("")
			if plan := scope.node.PlanDeliverables; plan != nil {
				index := slices.IndexFunc(plan.Generate, func(item ProjectPlanDeliverableGeneration) bool { return item.ElementKey == elementKey })
				if index >= 0 {
					entry = plan.Generate[index]
				}
			}
			kind, err := configuredProjectType(definition, scope.source.TypeID)
			if err != nil {
				return reviewkit.PreparedReviewElementAdd{}, err
			}
			if err := checkPlanDeliverableGenerationConditions(definition, kind, entry); err != nil {
				return reviewkit.PreparedReviewElementAdd{}, err
			}
			if !planDeliverableGenerationAppliesTo(entry, scope.source.Values) {
				return reviewkit.PreparedReviewElementAdd{}, conflict("review_element_condition_unmet", "此工作项不满足评审要素的生成条件")
			}
			return reviewkit.PreparedReviewElementAdd{
				CreateDeliverable: func(ctx context.Context) (string, error) {
					if entry.ID == "" {
						var err error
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
				},
			}, nil
		},
		FinalizeReviewElementWrite: func(ctx context.Context, eventType, deliverableID string) (json.RawMessage, error) {
			recordWriter, err := recordCommandWriterFrom(ctx)
			if err != nil {
				return nil, err
			}
			source := scope.source
			source.Revision, err = recordWriter.IncrementRecordRevisionTx(ctx, tx, tenantID, projectID, source.ID)
			if err != nil {
				return nil, err
			}
			if err := appendEvent(ctx, tx, actor, projectID, eventType, recordResource(source), map[string]string{
				"workflowId": source.WorkflowID, "nodeId": scope.node.ID, "deliverableId": deliverableID,
			}); err != nil {
				return nil, err
			}
			if _, err := reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, source.ID, deliverableID); err != nil {
				return nil, err
			}
			source, err = findRecord(ctx, tx, tenantID, projectID, source.ID)
			if err != nil {
				return nil, err
			}
			state, err := loadRecordNodeState(ctx, tx, tenantID, projectID, source.ID, flow.NodeFlow.Nodes)
			if err != nil {
				return nil, err
			}
			projected, err := projectNodeFlowForAccess(ctx, scope.recordAccess, source, flow, state)
			if err != nil {
				return nil, err
			}
			return json.Marshal(projected)
		},
		PrepareIssueRecord: func(ctx context.Context, input reviewkit.CreateIssueRecordInput) (reviewkit.PreparedReviewIssueRecord, error) {
			pipeline, err := recordPipelineFrom(ctx)
			if err != nil {
				return reviewkit.PreparedReviewIssueRecord{}, err
			}
			accessCtx, err := workItemAccessFromRecordAccess(scope.recordAccess)
			if err != nil {
				return reviewkit.PreparedReviewIssueRecord{}, err
			}
			req := workitemkit.CreateRecordTxRequest{
				Access:         accessCtx,
				ConfigRevision: projectRevision,
				Input: workitemkit.CreateWorkItemInput{
					TypeID: input.TypeID, Title: input.Title, Values: input.Values, AssigneeIDs: input.AssigneeIDs,
					InitialLinks: []CreateRecordInitialLink{{RelationID: input.RelationID, Direction: input.Direction, RecordID: scope.source.ID}},
				},
			}
			creation, err := pipeline.PrepareRecordCreationTx(ctx, tx, req, true)
			if err != nil {
				return reviewkit.PreparedReviewIssueRecord{}, err
			}
			if creation.IsTask {
				return reviewkit.PreparedReviewIssueRecord{}, conflict("review_issue_type_unavailable", "评审问题类型已不可用于独立工作项")
			}
			var staged workitemkit.StagedRecordCreation
			return reviewkit.PreparedReviewIssueRecord{
				StageRecordAndLinks: func(ctx context.Context) (string, error) {
					var err error
					staged, err = pipeline.StagePreparedRecordCreationTx(ctx, tx, req, creation, true)
					if err != nil {
						return "", err
					}
					return staged.Record.ID, nil
				},
				FinishAndEmitEvent: func(ctx context.Context) error {
					if err := pipeline.FinishRecordCreationTx(ctx, tx, accessCtx, staged, true); err != nil {
						return err
					}
					recordWriter, err := recordCommandWriterFrom(ctx)
					if err != nil {
						return err
					}
					source := scope.source
					source.Revision, err = recordWriter.IncrementRecordRevisionTx(ctx, tx, tenantID, projectID, source.ID)
					if err != nil {
						return err
					}
					if err := appendEvent(ctx, tx, actor, projectID, recordReviewIssueRaisedEvent, recordResource(source), recordReviewIssueEventData{
						WorkflowID: source.WorkflowID, NodeID: scope.node.ID, IssueRecordID: staged.Record.ID,
					}); err != nil {
						return err
					}
					_, err = reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, staged.Record.ID)
					return err
				},
			}, nil
		},
	}
}

func authorizeReviewIssueReadTx(ctx context.Context, tx *sql.Tx, actor reviewkit.Actor,
	projectID, recordID string,
) (reviewkit.ReviewIssueReadScope, error) {
	principal, err := reviewPrincipal(actor)
	if err != nil {
		return reviewkit.ReviewIssueReadScope{}, err
	}
	access, revision, err := authorizeRecordResourceRead(ctx, tx, principal, projectID, "review_issue.read")
	if err != nil {
		return reviewkit.ReviewIssueReadScope{}, err
	}
	if revision == 0 {
		return reviewkit.ReviewIssueReadScope{}, conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return reviewkit.ReviewIssueReadScope{}, err
	}
	return reviewkit.ReviewIssueReadScope{
		MemberID: access.memberID(),
		Admin:    access.admin,
		LoadCurrentNodeJSON: func(ctx context.Context, nodeID string) ([]byte, error) {
			flow, err := recordNodeFlow(ctx, tx, principal.TenantID, projectID, recordID)
			if err != nil {
				return nil, err
			}
			if flow == nil || flow.NodeFlow == nil {
				return nil, nil
			}
			index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == nodeID })
			if index < 0 {
				return nil, nil
			}
			return json.Marshal(flow.NodeFlow.Nodes[index])
		},
		CanReadNodeJSON: func(ctx context.Context, rawNode []byte) (bool, error) {
			var node ProjectWorkflowNode
			if err := json.Unmarshal(rawNode, &node); err != nil {
				return false, err
			}
			return memberNotificationNodeLinkVisible(ctx, access, recordID, node)
		},
	}, nil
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
	recordWriter, err := recordCommandWriterFrom(ctx)
	if err != nil {
		return err
	}
	if err := recordWriter.TouchRecordRevisionTx(ctx, tx, tenantID, projectID, sourceID); err != nil {
		return err
	}
	_, err = reconcileDeliverableAutomaticNodes(ctx, tx, access.actor, projectID, sourceID, deliverableID)
	return err
}
