package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/workitemkit"
)

// ReviewCollaborators binds review domain commands and reads directly to this
// workitem Service's project locks, node review authority, work-item creation,
// deliverable hooks, and event rules.
func (s *Service) ReviewCollaborators() reviewkit.Collaborators {
	return reviewkit.Collaborators{
		WithEventHooks: func(ctx context.Context) context.Context {
			ctx = workitemkit.WithWriter(ctx, s.Writer())
			if s.reviewWriter.HasOpenReviewIssues != nil || s.reviewWriter.ClosedIssueSources != nil || s.reviewWriter.MoveReviewIssueGates != nil {
				ctx = reviewkit.WithWriter(ctx, s.reviewWriter)
			}
			return ctx
		},
		NormalizeTitle:               workitemkit.NormalizeTitle,
		NormalizeAssignees:           workitemkit.NormalizeAssignees,
		BeginCompleteReviewNodeWrite: s.beginCompleteReviewNodeWriteTx,
		BeginReviewIssueWrite:        s.beginReviewIssueWriteTx,
		AuthorizeReviewIssueRead:     s.authorizeReviewIssueReadTx,
	}
}

func reviewActor(actor reviewkit.Actor) (Actor, error) {
	switch actor.Kind() {
	case authz.Member:
		return Actor{Subject: actor.Subject, RequestID: actor.RequestID}, nil
	case authz.Installation:
		if actor.Bearer.Subject() != (authz.Subject{}) && actor.Bearer.Subject() != actor.Subject {
			return Actor{}, invalidApplicationToken()
		}
		return Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}, nil
	default:
		return Actor{}, missing("project_not_found", "项目不存在或无法访问")
	}
}

func reviewElementAddAuthorityRequired() error {
	return forbidden("review_element_add_authority_required", "手动添加评审要素需要当前租户管理员及项目直接管理员权限")
}

type recordReviewNodeScope struct {
	service *Service
	recordAccess
	source             Record
	node               configmodel.ProjectWorkflowNode
	attempt            int
	purpose            recordNodeRevisionPurpose
	flowConfigRevision int64
	workflowEpoch      int64
}

func (s *Service) beginCompleteReviewNodeWriteTx(ctx context.Context, tx *sql.Tx, actor reviewkit.Actor,
	projectID, recordID, nodeID string, attempt int, purpose reviewkit.RevisionPurpose,
) (reviewkit.ReviewNodeWriteScope, error) {
	workItemActor, err := reviewActor(actor)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	denied := recordLifecycleTopologyAuthorityRequired()
	if purpose == reviewkit.RevisionPurposeAdd {
		denied = reviewElementAddAuthorityRequired()
	}
	if err := requireCompleteProjectTenantAdmin(ctx, tx, workItemActor, true, denied); err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	revision, err := requireCompleteProjectAdmin(ctx, tx, workItemActor, projectID, true, denied)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	access := newRecordAccess(tx, workItemActor, projectID)
	access.admin, access.writing = true, true
	scope, flow, err := s.prepareReviewNodeWrite(ctx, access, recordID, nodeID, attempt, recordNodeRevisionPurpose(purpose))
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	return s.bindReviewNodeWriteScope(scope, flow, revision), nil
}

func (s *Service) beginReviewIssueWriteTx(ctx context.Context, tx *sql.Tx, actor reviewkit.Actor,
	projectID, recordID, nodeID string, attempt int,
) (reviewkit.ReviewNodeWriteScope, error) {
	workItemActor, err := reviewActor(actor)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	// Preserve Golden Chain 2 lock order: tenant directory share lock, then
	// exclusive project/member lock shared with workflow node completion.
	if err := lockTenantDirectory(ctx, tx, workItemActor.TenantID(), false); err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	revision, err := projectRevisionForScope(ctx, tx, workItemActor, projectID, "", true)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	if revision == 0 {
		return reviewkit.ReviewNodeWriteScope{}, conflict("project_unpublished", "项目配置尚未发布")
	}
	access, err := loadRecordWriteAccess(ctx, tx, workItemActor, projectID)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	scope, flow, err := s.prepareReviewNodeWrite(ctx, access, recordID, nodeID, attempt, recordNodeReviewIssueRevision)
	if err != nil {
		return reviewkit.ReviewNodeWriteScope{}, err
	}
	return s.bindReviewNodeWriteScope(scope, flow, revision), nil
}

func (s *Service) prepareReviewNodeWrite(ctx context.Context, access recordAccess, recordID, nodeID string,
	attempt int, purpose recordNodeRevisionPurpose,
) (recordReviewNodeScope, recordFlowSnapshot, error) {
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
	var scope recordReviewNodeScope
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return scope, recordFlowSnapshot{}, err
	}
	record, err := findFullRecord(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return scope, recordFlowSnapshot{}, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return scope, recordFlowSnapshot{}, err
	}
	nodeIndex := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ID == nodeID })
	if nodeIndex < 0 {
		return scope, recordFlowSnapshot{}, missing("node_not_found", "节点不存在")
	}
	node := flow.NodeFlow.Nodes[nodeIndex]
	if err := access.requireReviewNodeAuthority(ctx, record, node, purpose != recordNodeReviewIssueRevision); err != nil {
		return scope, recordFlowSnapshot{}, err
	}
	index, exists := state.CurrentAttempts()[nodeID]
	if exists && state.Attempts[index].Attempt != attempt {
		return scope, recordFlowSnapshot{}, conflict("node_attempt_conflict", "节点已进入别的处理轮次，请刷新后重试")
	}
	if !exists || state.Attempts[index].State != nodeActive {
		return scope, recordFlowSnapshot{}, conflict("node_not_active", "只有进行中的节点可执行评审操作")
	}
	scope = recordReviewNodeScope{service: s, recordAccess: access, source: record, node: node, attempt: attempt, purpose: purpose}
	err = tx.QueryRowContext(ctx, `SELECT r.flow_config_revision,`+workitemkit.RecordWorkflowEpochForRecordSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`,
		tenantID, projectID, recordID).Scan(&scope.flowConfigRevision, &scope.workflowEpoch)
	return scope, flow, err
}

func actorHasReviewNodeTrimRole(record Record, node configmodel.ProjectWorkflowNode, memberID string) bool {
	inactive := record.InactiveRoleIDs()
	return slices.ContainsFunc(node.TrimRoleIDs, func(role string) bool {
		return !slices.Contains(inactive, role) && slices.Contains(record.RoleAssignments[role], memberID)
	})
}

func (access recordAccess) requireReviewNodeAuthority(ctx context.Context, record Record, node configmodel.ProjectWorkflowNode, useTrimRoles bool) error {
	if access.admin || useTrimRoles && actorHasReviewNodeTrimRole(record, node, access.actor.MemberID()) {
		return nil
	}
	if node.Completion != automaticNodeCompletion {
		var explicit []string
		if effectiveNodeAssigneeMode(node) != nodeAssigneeModeRoleLinked {
			sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID)
			if err != nil {
				return err
			}
			explicit = sets[node.ID]
		}
		eligible, _, err := resolveRecordNodeAssigneesWithReady(ctx, access.tx, access.actor.TenantID(), access.projectID,
			record.ID, record.RoleAssignments, node, explicit)
		if err != nil || eligible[access.actor.MemberID()] {
			return err
		}
	}
	if node.Restricted {
		return missing("node_not_found", "节点不存在")
	}
	if !useTrimRoles {
		return forbidden("review_issue_action_forbidden", "只有节点负责人或项目管理员可提出评审问题")
	}
	return forbidden("review_element_action_forbidden", "只有节点负责人、指定流程角色或项目管理员可调整评审要素")
}

func (s *Service) bindReviewNodeWriteScope(scope recordReviewNodeScope, flow recordFlowSnapshot, projectRevision int64) reviewkit.ReviewNodeWriteScope {
	tx, actor, tenantID, projectID := scope.tx, scope.actor, scope.actor.TenantID(), scope.projectID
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
		PrepareTrimDeliverable: func(ctx context.Context, deliverableID string) (reviewkit.PreparedReviewElementTrim, error) {
			child, err := findFullRecordIncludingArchived(ctx, tx, tenantID, projectID, deliverableID)
			if err != nil {
				return reviewkit.PreparedReviewElementTrim{}, err
			}
			return reviewkit.PreparedReviewElementTrim{
				TrimBinding: func(ctx context.Context) error {
					if trim := s.planningHooks.PlanDeliverableAndSchedule.TrimReviewElementDeliverableBinding; trim != nil {
						return trim(ctx, tx, tenantID, projectID, deliverableID, scope.attempt)
					}
					return nil
				},
				DeleteDeliverable: func(ctx context.Context) error {
					if err := s.checkRecordRecycleChange(ctx, scope.recordAccess, child, recordDeleteAction, nil, nil); err != nil {
						return err
					}
					_, err := s.writeRecordDeleted(ctx, scope.recordAccess, child)
					return err
				},
			}, nil
		},
		PrepareAddReviewElement: func(ctx context.Context, elementKey string) (reviewkit.PreparedReviewElementAdd, error) {
			prepare := s.planningHooks.PlanDeliverableAndSchedule.PrepareAddReviewElementDeliverable
			if prepare == nil {
				return reviewkit.PreparedReviewElementAdd{}, missing("review_element_not_found", "当前工作流版本中没有可用的共享评审要素")
			}
			create, err := prepare(ctx, tx, actor, projectID, scope.admin, scope.writing, scope.source, scope.flowConfigRevision, scope.workflowEpoch, scope.node, elementKey)
			if err != nil {
				return reviewkit.PreparedReviewElementAdd{}, err
			}
			return reviewkit.PreparedReviewElementAdd{CreateDeliverable: create}, nil
		},
		FinalizeReviewElementWrite: func(ctx context.Context, eventType, deliverableID string) (json.RawMessage, error) {
			source := scope.source
			var err error
			source.Revision, err = (recordCommandWriter{}).IncrementRecordRevisionTx(ctx, tx, tenantID, projectID, source.ID)
			if err != nil {
				return nil, err
			}
			if err := s.appendProjectEvent(ctx, tx, actor, projectID, eventType, recordResource(source), map[string]string{
				"workflowId": source.WorkflowID, "nodeId": scope.node.ID, "deliverableId": deliverableID,
			}); err != nil {
				return nil, err
			}
			if _, err := s.reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, source.ID, deliverableID); err != nil {
				return nil, err
			}
			source, err = findFullRecord(ctx, tx, tenantID, projectID, source.ID)
			if err != nil {
				return nil, err
			}
			state, err := loadRecordNodeState(ctx, tx, tenantID, projectID, source.ID, flow.NodeFlow.Nodes)
			if err != nil {
				return nil, err
			}
			projected, err := s.projectNodeFlowForAccess(ctx, scope.recordAccess, source, flow, state)
			if err != nil {
				return nil, err
			}
			return json.Marshal(projected)
		},
		PrepareIssueRecord: func(ctx context.Context, input reviewkit.CreateIssueRecordInput) (reviewkit.PreparedReviewIssueRecord, error) {
			createInput := CreateWorkItemInput{
				TypeID: input.TypeID, Title: input.Title, Values: input.Values, AssigneeIDs: input.AssigneeIDs,
				InitialLinks: []CreateRecordInitialLink{{RelationID: input.RelationID, Direction: input.Direction, RecordID: scope.source.ID}},
			}
			creation, err := s.prepareRecordCreation(ctx, tx, scope.recordAccess, actor, projectID, projectRevision, createInput, recordCreationOptions{}, true)
			if err != nil {
				return reviewkit.PreparedReviewIssueRecord{}, err
			}
			if creation.isTask {
				return reviewkit.PreparedReviewIssueRecord{}, conflict("review_issue_type_unavailable", "评审问题类型已不可用于独立工作项")
			}
			var staged recordCreation
			var initialLinks []Link
			return reviewkit.PreparedReviewIssueRecord{
				StageRecordAndLinks: func(ctx context.Context) (string, error) {
					var err error
					staged, err = s.stagePreparedRecordCreation(ctx, tx, scope.recordAccess, actor, projectID, projectRevision, createInput, recordCreationOptions{}, creation)
					if err != nil {
						return "", err
					}
					initialLinks, err = s.stageInitialRecordLinks(ctx, scope.recordAccess, projectRevision, staged, createInput.InitialLinks)
					if err != nil {
						return "", err
					}
					return staged.Record.ID, nil
				},
				FinishAndEmitEvent: func(ctx context.Context) error {
					if err := s.finishRecordWithInitialLinks(ctx, scope.recordAccess, staged, initialLinks); err != nil {
						return err
					}
					source := scope.source
					var err error
					source.Revision, err = (recordCommandWriter{}).IncrementRecordRevisionTx(ctx, tx, tenantID, projectID, source.ID)
					if err != nil {
						return err
					}
					if err := s.appendProjectEvent(ctx, tx, actor, projectID, eventkit.RecordReviewIssueRaisedEvent, recordResource(source), recordReviewIssueEventData{
						WorkflowID: source.WorkflowID, NodeID: scope.node.ID, IssueRecordID: staged.Record.ID,
					}); err != nil {
						return err
					}
					_, err = s.reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, staged.Record.ID)
					return err
				},
			}, nil
		},
	}
}

func (s *Service) authorizeReviewIssueReadTx(ctx context.Context, tx *sql.Tx, actor reviewkit.Actor,
	projectID, recordID string,
) (reviewkit.ReviewIssueReadScope, error) {
	workItemActor, err := reviewActor(actor)
	if err != nil {
		return reviewkit.ReviewIssueReadScope{}, err
	}
	access, revision, err := authorizeRecordResourceRead(ctx, tx, workItemActor, projectID, "review_issue.read")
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
			flow, err := recordNodeFlow(ctx, tx, workItemActor.TenantID(), projectID, recordID)
			if err != nil {
				return nil, err
			}
			if flow == nil || flow.NodeFlow == nil {
				return nil, nil
			}
			index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ID == nodeID })
			if index < 0 {
				return nil, nil
			}
			return json.Marshal(flow.NodeFlow.Nodes[index])
		},
		CanReadNodeJSON: func(ctx context.Context, rawNode []byte) (bool, error) {
			var node configmodel.ProjectWorkflowNode
			if err := json.Unmarshal(rawNode, &node); err != nil {
				return false, err
			}
			return memberNotificationNodeLinkVisible(ctx, access, recordID, node)
		},
	}, nil
}
