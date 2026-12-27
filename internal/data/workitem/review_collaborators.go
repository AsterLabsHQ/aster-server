package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// ReviewCollaborators binds review domain commands and reads directly to this
// workitem Service's project locks, node review authority, work-item creation,
// deliverable hooks, and event rules.
func (s *Service) ReviewCollaborators() reviewtx.Collaborators {
	return reviewtx.Collaborators{
		WithEventHooks: func(ctx context.Context) context.Context {
			ctx = workitemtx.WithWriter(ctx, s.Writer())
			if s.reviewWriter.HasOpenReviewIssues != nil || s.reviewWriter.ClosedIssueSources != nil || s.reviewWriter.MoveReviewIssueGates != nil {
				ctx = reviewtx.WithWriter(ctx, s.reviewWriter)
			}
			return ctx
		},
		NormalizeTitle:               workitemmodel.NormalizeTitle,
		NormalizeAssignees:           workitemmodel.NormalizeAssignees,
		BeginCompleteReviewNodeWrite: s.beginCompleteReviewNodeWriteTx,
		BeginReviewIssueWrite:        s.beginReviewIssueWriteTx,
		AuthorizeReviewIssueRead:     s.authorizeReviewIssueReadTx,
	}
}

func reviewActor(actor reviewmodel.Actor) (workitembiz.Actor, error) {
	switch actor.Kind() {
	case authz.Member:
		return workitembiz.Actor{Subject: actor.Subject, RequestID: actor.RequestID}, nil
	case authz.Installation:
		if actor.Bearer.Subject() != (authz.Subject{}) && actor.Bearer.Subject() != actor.Subject {
			return workitembiz.Actor{}, invalidApplicationToken()
		}
		return workitembiz.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}, nil
	default:
		return workitembiz.Actor{}, missing("project_not_found", "项目不存在或无法访问")
	}
}

func reviewElementAddAuthorityRequired() error {
	return forbidden("review_element_add_authority_required", "手动添加评审要素需要当前租户管理员及项目直接管理员权限")
}

type recordReviewNodeScope struct {
	service *Service
	recordAccess
	source             workitembiz.Record
	node               configmodel.ProjectWorkflowNode
	attempt            int
	purpose            recordNodeRevisionPurpose
	flowConfigRevision int64
	workflowEpoch      int64
	sharedProject      bool
}

func (s *Service) beginCompleteReviewNodeWriteTx(ctx context.Context, tx *sql.Tx, actor reviewmodel.Actor,
	projectID, recordID, nodeID string, attempt int, purpose reviewmodel.RevisionPurpose,
) (reviewmodel.ReviewNodeWriteScope, error) {
	workItemActor, err := reviewActor(actor)
	if err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	denied := recordLifecycleTopologyAuthorityRequired()
	if purpose == reviewmodel.RevisionPurposeAdd {
		denied = reviewElementAddAuthorityRequired()
	}
	if err := requireCompleteProjectTenantAdmin(ctx, tx, workItemActor, true, denied); err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	revision, err := requireCompleteProjectAdmin(ctx, tx, workItemActor, projectID, true, denied)
	if err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	access := newRecordAccess(tx, workItemActor, projectID)
	access.admin, access.writing = true, true
	if err := access.lockOrdinaryRecordWrite(ctx, recordID); err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	scope, flow, err := s.prepareReviewNodeWrite(ctx, access, recordID, nodeID, attempt, recordNodeRevisionPurpose(purpose))
	if err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	return s.bindReviewNodeWriteScope(scope, flow, revision), nil
}

func (s *Service) beginReviewIssueWriteTx(ctx context.Context, tx *sql.Tx, actor reviewmodel.Actor,
	projectID, recordID, nodeID string, attempt int, shared bool,
) (reviewmodel.ReviewNodeWriteScope, error) {
	workItemActor, err := reviewActor(actor)
	if err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	if err := lockTenantDirectory(ctx, tx, workItemActor.TenantID(), false); err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	if err := authzread.ShareMemberIdentities(ctx, tx, workItemActor.TenantID(), workItemActor.MemberID()); err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	var revision int64
	if shared {
		revision, err = lockSharedRecordCreationProjectRevision(ctx, tx, workItemActor, projectID)
	} else {
		revision, err = projectRevisionForScope(ctx, tx, workItemActor, projectID, "", true)
	}
	if err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	if revision == 0 {
		return reviewmodel.ReviewNodeWriteScope{}, conflict("project_unpublished", "项目配置尚未发布")
	}
	access, err := loadRecordWriteAccess(ctx, tx, workItemActor, projectID)
	if err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	// Node completion obtains the same source row before inspecting the
	// review gate. Recheck current visibility and node state after waiting.
	if err := access.lockOrdinaryRecordWrite(ctx, recordID); err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	scope, flow, err := s.prepareReviewNodeWrite(ctx, access, recordID, nodeID, attempt, recordNodeReviewIssueRevision)
	if err != nil {
		return reviewmodel.ReviewNodeWriteScope{}, err
	}
	scope.sharedProject = shared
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
	if err := requireRecordMutable(record); err != nil {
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
	err = tx.QueryRowContext(ctx, `SELECT r.flow_config_revision,`+workitemtx.RecordWorkflowEpochForRecordSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`,
		tenantID, projectID, recordID).Scan(&scope.flowConfigRevision, &scope.workflowEpoch)
	return scope, flow, err
}

func actorHasReviewNodeTrimRole(record workitembiz.Record, node configmodel.ProjectWorkflowNode, memberID string) bool {
	inactive := record.InactiveRoleIDs()
	return slices.ContainsFunc(node.TrimRoleIDs, func(role string) bool {
		return !slices.Contains(inactive, role) && slices.Contains(record.RoleAssignments[role], memberID)
	})
}

func (access recordAccess) requireReviewNodeAuthority(ctx context.Context, record workitembiz.Record, node configmodel.ProjectWorkflowNode, useTrimRoles bool) error {
	if access.admin || useTrimRoles && actorHasReviewNodeTrimRole(record, node, access.actor.MemberID()) {
		return nil
	}
	if node.Completion != automaticNodeCompletion {
		var explicit []string
		if node.AssigneeMode != nodeAssigneeModeRoleLinked {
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

func (s *Service) bindReviewNodeWriteScope(scope recordReviewNodeScope, flow recordFlowSnapshot, projectRevision int64) reviewmodel.ReviewNodeWriteScope {
	tx, actor, tenantID, projectID := scope.tx, scope.actor, scope.actor.TenantID(), scope.projectID
	var deliverable eventmodel.RecordFacts
	var elementBinding eventmodel.ReviewFacts
	reviewRows := func(source workitemmodel.Record, child eventmodel.RecordFacts, binding eventmodel.ReviewFacts) workitemtx.EventRecords {
		rows := writtenRecord(projectID, source)
		rows.Record.FlowRevision = scope.flowConfigRevision
		rows.Related = child
		rows.Binding = binding
		rows.ReviewNode = eventmodel.NodeFact{ID: scope.node.ID, Restricted: scope.node.Restricted}
		return rows
	}
	var issueConfig *reviewmodel.ReviewIssueConfig
	if scope.node.Issues != nil {
		issueConfig = &reviewmodel.ReviewIssueConfig{
			TypeID:     scope.node.Issues.TypeID,
			RelationID: scope.node.Issues.RelationID,
		}
	}
	return reviewmodel.ReviewNodeWriteScope{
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
		RequireReviewRevision: func(ctx context.Context, expected reviewmodel.RecordNodeRevision) error {
			request := nodeReviewRevisionRequest(scope.node.ID, scope.attempt, scope.purpose)
			return scope.requireRecordNodeRevision(ctx, scope.source, request, expected)
		},
		CurrentReviewRevision: func(ctx context.Context) (reviewmodel.RecordNodeRevision, error) {
			request := nodeReviewRevisionRequest(scope.node.ID, scope.attempt, scope.purpose)
			revisions, err := scope.loadRecordNodeRevisions(ctx, scope.source, []recordNodeRevisionRequest{request})
			return revisions[request.recordNodeRevisionKey], err
		},
		PrepareTrimDeliverable: func(ctx context.Context, deliverableID string) (reviewmodel.PreparedReviewElementTrim, error) {
			child, err := findFullRecordIncludingArchived(ctx, tx, tenantID, projectID, deliverableID)
			if err != nil {
				return reviewmodel.PreparedReviewElementTrim{}, err
			}
			return reviewmodel.PreparedReviewElementTrim{
				TrimBinding: func(ctx context.Context) error {
					trim := s.planningHooks.PlanDeliverableAndSchedule.TrimReviewElementDeliverableBinding
					if trim == nil {
						return errors.New("review element binding writer is required")
					}
					var err error
					elementBinding, err = trim(ctx, tx, tenantID, projectID, deliverableID, scope.attempt)
					return err
				},
				DeleteDeliverable: func(ctx context.Context) error {
					if err := s.checkRecordRecycleChange(ctx, scope.recordAccess, child, recordDeleteAction, nil, nil); err != nil {
						return err
					}
					var err error
					deliverable, err = s.writeRecordDeleted(ctx, scope.recordAccess, child)
					return err
				},
			}, nil
		},
		PrepareAddReviewElement: func(ctx context.Context, elementKey string) (reviewmodel.PreparedReviewElementAdd, error) {
			prepare := s.planningHooks.PlanDeliverableAndSchedule.PrepareAddReviewElementDeliverable
			if prepare == nil {
				return reviewmodel.PreparedReviewElementAdd{}, missing("review_element_not_found", "当前工作流版本中没有可用的共享评审要素")
			}
			create, err := prepare(ctx, tx, actor, projectID, scope.admin, scope.writing, scope.source, scope.flowConfigRevision, scope.workflowEpoch, scope.node, elementKey)
			if err != nil {
				return reviewmodel.PreparedReviewElementAdd{}, err
			}
			return reviewmodel.PreparedReviewElementAdd{CreateDeliverable: func(ctx context.Context) (string, error) {
				child, err := create(ctx)
				if err != nil {
					return "", err
				}
				elementBinding = child.Binding
				deliverable = eventRecord(projectID, child.Record)
				return child.Record.ID, nil
			}}, nil
		},
		FinalizeReviewElementWrite: func(ctx context.Context, eventType, deliverableID string) (json.RawMessage, error) {
			source := scope.source
			var err error
			source.Revision, err = (recordCommandWriter{}).IncrementRecordRevisionTx(ctx, tx, tenantID, projectID, source.ID)
			if err != nil {
				return nil, err
			}
			if err := s.writeEvent(ctx, tx, actor, projectID, eventType, recordResource(source), map[string]string{
				"workflowId": source.WorkflowID, "nodeId": scope.node.ID, "deliverableId": deliverableID,
			}, nil, nil, reviewRows(source, deliverable, elementBinding)); err != nil {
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
		PrepareIssueRecord: func(ctx context.Context, input reviewmodel.CreateIssueRecordInput) (reviewmodel.PreparedReviewIssueRecord, error) {
			createInput := workitembiz.CreateWorkItemInput{
				TypeID: input.TypeID, Title: input.Title, Values: input.Values, AssigneeIDs: input.AssigneeIDs,
				InitialLinks: []CreateRecordInitialLink{{RelationID: input.RelationID, Direction: input.Direction, RecordID: scope.source.ID}},
			}
			creation, err := s.prepareRecordCreation(ctx, tx, scope.recordAccess, actor, projectID, projectRevision, createInput, recordCreationOptions{}, true)
			if err != nil {
				return reviewmodel.PreparedReviewIssueRecord{}, err
			}
			if creation.isTask {
				return reviewmodel.PreparedReviewIssueRecord{}, conflict("review_issue_type_unavailable", "评审问题类型已不可用于独立工作项")
			}
			if scope.sharedProject {
				// The new issue can seed reconciliation of its existing review
				// source, which may in turn affect a wider deliverable graph.
				if slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
					return node.AutoCompleteOnDeliverables
				}) {
					return reviewmodel.PreparedReviewIssueRecord{}, reviewmodel.ErrReviewIssueNeedsExclusiveProject
				}
				if err := scope.requireLocalReviewIssue(ctx, creation, projectRevision, input.RelationID); err != nil {
					return reviewmodel.PreparedReviewIssueRecord{}, err
				}
			}
			var staged recordCreation
			var initialLinks []workitemmodel.LinkEvent
			return reviewmodel.PreparedReviewIssueRecord{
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
				FinishAndEmitEvent: func(ctx context.Context, binding eventmodel.ReviewFacts) error {
					if err := s.finishRecordWithInitialLinks(ctx, scope.recordAccess, staged, initialLinks); err != nil {
						return err
					}
					source := scope.source
					var err error
					source.Revision, err = (recordCommandWriter{}).IncrementRecordRevisionTx(ctx, tx, tenantID, projectID, source.ID)
					if err != nil {
						return err
					}
					if err := s.writeEvent(ctx, tx, actor, projectID, eventmodel.RecordReviewIssueRaisedEvent, recordResource(source), recordReviewIssueEventData{
						WorkflowID: source.WorkflowID, NodeID: scope.node.ID, IssueRecordID: staged.Record.ID,
					}, nil, nil, reviewRows(source, eventRecord(projectID, staged.Record), binding)); err != nil {
						return err
					}
					_, err = s.reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, staged.Record.ID)
					return err
				},
			}, nil
		},
	}
}

func (scope recordReviewNodeScope) requireLocalReviewIssue(ctx context.Context, creation recordCreation, projectRevision int64, relationID string) error {
	if creation.flow == nil || creation.flow.NodeFlow != nil {
		return reviewmodel.ErrReviewIssueNeedsExclusiveProject
	}
	if err := fenceRelatedFieldAudience(ctx, scope.recordAccess); err != nil {
		if errors.Is(err, errFieldsRequireExclusiveProject) {
			return reviewmodel.ErrReviewIssueNeedsExclusiveProject
		}
		return err
	}
	var hierarchy bool
	err := scope.tx.QueryRowContext(ctx, `SELECT hierarchy FROM relation_defs WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		scope.actor.TenantID(), scope.projectID, relationID).Scan(&hierarchy)
	if err != nil {
		return err
	}
	if hierarchy {
		return reviewmodel.ErrReviewIssueNeedsExclusiveProject
	}
	shared, err := canShareRecordCreationProjectTx(ctx, scope.tx, scope.actor.TenantID(), scope.projectID, projectRevision, creation.TypeID, true)
	if err == nil && !shared {
		return reviewmodel.ErrReviewIssueNeedsExclusiveProject
	}
	return err
}

func (s *Service) authorizeReviewIssueReadTx(ctx context.Context, tx *sql.Tx, actor reviewmodel.Actor,
	projectID, recordID string,
) (reviewmodel.ReviewIssueReadScope, error) {
	workItemActor, err := reviewActor(actor)
	if err != nil {
		return reviewmodel.ReviewIssueReadScope{}, err
	}
	access, revision, err := authorizeRecordResourceRead(ctx, tx, workItemActor, projectID, "review_issue.read")
	if err != nil {
		return reviewmodel.ReviewIssueReadScope{}, err
	}
	if revision == 0 {
		return reviewmodel.ReviewIssueReadScope{}, conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	if err := access.requireRecordVisibility(ctx, recordID, workItemActor.IsApplication()); err != nil {
		return reviewmodel.ReviewIssueReadScope{}, err
	}
	return reviewmodel.ReviewIssueReadScope{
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
