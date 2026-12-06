package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"ones.local/backend/internal/authzsql"
)

type RaiseRecordReviewIssueInput struct {
	Revision        RecordNodeRevision         `json:"revision"`
	Attempt         int                        `json:"attempt"`
	Title           string                     `json:"title"`
	Values          map[string]json.RawMessage `json:"values,omitempty"`
	AssigneeIDs     []string                   `json:"assigneeIds,omitempty"`
	ElementRecordID string                     `json:"elementRecordId,omitempty"`
}

type RaisedRecordReviewIssue struct {
	SourceNodeRevision RecordNodeRevision `json:"sourceNodeRevision,omitempty"`
	Issue              RecordReviewIssue  `json:"issue"`
}

type RecordReviewIssue struct {
	RecordID        string    `json:"recordId"`
	TypeID          string    `json:"typeId"`
	Title           string    `json:"title"`
	Status          string    `json:"status"`
	StatusName      string    `json:"statusName"`
	StatusCategory  string    `json:"statusCategory"`
	AssigneeIDs     []string  `json:"assigneeIds"`
	ElementRecordID string    `json:"elementRecordId,omitempty"`
	WorkflowID      string    `json:"workflowId"`
	Attempt         int       `json:"attempt"`
	RaisedAt        time.Time `json:"raisedAt"`
	Closed          bool      `json:"closed"`
}

type RecordReviewIssuePage struct {
	Items      []RecordReviewIssue `json:"items"`
	NextCursor string              `json:"nextCursor,omitempty"`
}

func (s *Store) RaiseRecordReviewIssue(ctx context.Context, actor Principal, projectID, recordID, nodeID string,
	input RaiseRecordReviewIssueInput) (RaisedRecordReviewIssue, error) {
	ctx = s.withNotificationWriter(ctx)
	if actor.IsApplication() {
		return RaisedRecordReviewIssue{}, applicationOperationForbidden()
	}
	if !ValidWorkItemID(recordID) || !configIdentifier.MatchString(nodeID) || !input.Revision.Valid() || input.Attempt < 1 ||
		(input.ElementRecordID != "" && !ValidWorkItemID(input.ElementRecordID)) || len(input.Values) > 80 || len(input.AssigneeIDs) > 50 {
		return RaisedRecordReviewIssue{}, invalid("invalid_review_issue", "请提供有效的评审工作项、节点轮次和问题内容")
	}
	title, err := normalizeTitle(input.Title)
	if err != nil {
		return RaisedRecordReviewIssue{}, err
	}
	assignees, err := normalizeAssignees(input.AssigneeIDs)
	if err != nil {
		return RaisedRecordReviewIssue{}, err
	}
	var result RaisedRecordReviewIssue
	err = s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		scope, _, err := access.prepareReviewNodeWrite(ctx, recordID, nodeID, input.Revision, input.Attempt, recordNodeReviewIssueRevision)
		if err != nil {
			return err
		}
		issueID, err := scope.raiseReviewIssue(ctx, revision, title, assignees, input)
		if err != nil {
			return err
		}
		result.SourceNodeRevision, err = scope.currentReviewRevision(ctx)
		if err != nil {
			return err
		}
		result.Issue, err = scanRecordReviewIssue(tx.QueryRowContext(ctx, recordReviewIssuesSelect+`
			WHERE (q.tenant_id,q.project_id,q.source_record_id,q.source_node_id,q.issue_record_id)=($1,$2,$3,$4,$7)
				AND `+authzsql.RowVisible(authzsql.Table("issue"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted), actor.TenantID, projectID, recordID, nodeID,
			access.memberID(), access.admin, issueID))
		if errors.Is(err, sql.ErrNoRows) {
			return invisibleRecord()
		}
		return err
	})
	if err != nil {
		return RaisedRecordReviewIssue{}, err
	}
	return result, nil
}

func (scope recordReviewNodeScope) raiseReviewIssue(ctx context.Context, projectRevision int64, title string, assignees []string,
	input RaiseRecordReviewIssueInput) (string, error) {
	config := scope.node.Issues
	if config == nil {
		return "", conflict("review_issues_not_configured", "当前节点未配置评审问题")
	}
	tx, actor, projectID := scope.tx, scope.actor, scope.projectID
	if input.ElementRecordID != "" {
		if err := scope.requireReviewIssueElement(ctx, input.ElementRecordID); err != nil {
			return "", err
		}
	}
	direction, err := scope.reviewIssueLinkDirection(ctx, config)
	if err != nil {
		return "", err
	}
	issue := CreateRecordInput{
		TypeID: config.TypeID, Title: title, Values: input.Values, AssigneeIDs: assignees,
		InitialLinks: []CreateRecordInitialLink{{RelationID: config.RelationID, Direction: direction, RecordID: scope.source.ID}},
	}
	creation, err := prepareRecordCreation(ctx, tx, scope.recordAccess, actor, projectID, projectRevision, issue, true)
	if err != nil {
		return "", err
	}
	if creation.isTask {
		return "", conflict("review_issue_type_unavailable", "评审问题类型已不可用于独立工作项")
	}
	if err := scope.consumeReviewRevision(ctx); err != nil {
		return "", err
	}
	creation, err = stagePreparedRecordCreation(ctx, tx, scope.recordAccess, actor, projectID, projectRevision, issue, creation)
	if err != nil {
		return "", err
	}
	links, err := stageInitialRecordLinks(ctx, scope.recordAccess, projectRevision, creation, issue.InitialLinks)
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO record_review_issues (
		tenant_id,project_id,issue_record_id,source_record_id,source_node_id,source_node_attempt,
		source_flow_config_revision,source_workflow_id,source_workflow_epoch,gate_node_id,gate_workflow_epoch,gate_from_attempt,
		relation_id,element_record_id,raised_by_member_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$5,$9,$6,$10,$11,$12)`, actor.TenantID, projectID, creation.ID,
		scope.source.ID, scope.node.ID, scope.attempt, scope.flowConfigRevision, scope.source.WorkflowID, scope.workflowEpoch, config.RelationID,
		sql.NullString{String: input.ElementRecordID, Valid: input.ElementRecordID != ""}, actor.MemberID); err != nil {
		return "", err
	}
	if err := finishRecordWithInitialLinks(ctx, scope.recordAccess, creation, links); err != nil {
		return "", err
	}
	source := scope.source
	if err := tx.QueryRowContext(ctx, `UPDATE records SET revision=revision+1
		WHERE (tenant_id,project_id,id)=($1,$2,$3) RETURNING revision`, actor.TenantID, projectID, source.ID).Scan(&source.Revision); err != nil {
		return "", err
	}
	if err := appendEvent(ctx, tx, actor, projectID, recordReviewIssueRaisedEvent, recordResource(source), recordReviewIssueEventData{
		WorkflowID: source.WorkflowID, NodeID: scope.node.ID, IssueRecordID: creation.ID,
	}); err != nil {
		return "", err
	}
	_, err = reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, creation.ID)
	return creation.ID, err
}

func (scope recordReviewNodeScope) requireReviewIssueElement(ctx context.Context, id string) error {
	if err := scope.requireRecordVisibility(ctx, id, true); err != nil {
		return err
	}
	var exists bool
	err := scope.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM record_plan_generated_deliverables
		WHERE (tenant_id,project_id,source_id,source_node_id,source_config_revision,source_workflow_id,source_workflow_epoch,deliverable_id)
			=($1,$2,$3,$4,$5,$6,$7,$8) AND binding_state='attached')`, scope.actor.TenantID, scope.projectID, scope.source.ID,
		scope.node.ID, scope.flowConfigRevision, scope.source.WorkflowID, scope.workflowEpoch, id).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return invalid("invalid_review_issue_element", "请选择当前评审节点已绑定的评审要素")
	}
	return nil
}

func (scope recordReviewNodeScope) reviewIssueLinkDirection(ctx context.Context, config *ProjectNodeReviewIssues) (string, error) {
	var from, to string
	err := scope.tx.QueryRowContext(ctx, `SELECT source_type_id,target_type_id FROM relation_defs
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, scope.actor.TenantID, scope.projectID, config.RelationID).Scan(&from, &to)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if from == scope.source.TypeID && to == config.TypeID {
		return "reverse", nil
	}
	if from == config.TypeID && to == scope.source.TypeID {
		return "forward", nil
	}
	return "", conflict("review_issue_relation_unavailable", "评审问题配置中的关联关系在当前项目已不可用")
}

func (s *Store) RecordReviewIssues(ctx context.Context, actor Principal, projectID, recordID, nodeID string, attempt int,
	input RecordPageQuery) (RecordReviewIssuePage, error) {
	if !ValidWorkItemID(recordID) || !configIdentifier.MatchString(nodeID) || attempt < 1 {
		return RecordReviewIssuePage{}, invalid("invalid_review_issue_query", "请提供有效的工作项、节点和评审轮次")
	}
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return RecordReviewIssuePage{}, err
	}
	hash := sha256.Sum256([]byte(strings.Join([]string{"review-issues", actor.TenantID, projectID, recordID, nodeID, strconv.Itoa(attempt)}, "\x00")))
	scope := base64.RawURLEncoding.EncodeToString(hash[:])
	position, err := decodeRecordHistoryPosition(input.Cursor, scope)
	if err != nil {
		return RecordReviewIssuePage{}, err
	}
	if position.ID != "" && !ValidWorkItemID(position.ID) {
		return RecordReviewIssuePage{}, invalid("invalid_cursor", "评审问题分页标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordReviewIssuePage{}, err
	}
	defer tx.Rollback()
	access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "review_issue.read")
	if err != nil {
		return RecordReviewIssuePage{}, err
	}
	if revision == 0 {
		return RecordReviewIssuePage{}, conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return RecordReviewIssuePage{}, err
	}
	readable, err := access.canReadReviewIssueRound(ctx, recordID, nodeID, attempt)
	if err != nil {
		return RecordReviewIssuePage{}, err
	}
	if !readable {
		// The current node is visible, but the historical issue round is private.
		return RecordReviewIssuePage{Items: []RecordReviewIssue{}}, tx.Commit()
	}
	items, err := queryRows(ctx, tx, scanRecordReviewIssue, recordReviewIssuesSelect+`
		WHERE (q.tenant_id,q.project_id,q.source_record_id,q.source_node_id,q.source_node_attempt)=($1,$2,$3,$4,$7)
			AND ($8::timestamptz IS NULL OR (q.raised_at,q.issue_record_id)<($8,$9::uuid))
			AND `+authzsql.RowVisible(authzsql.Table("issue"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)+`
		ORDER BY q.raised_at DESC,q.issue_record_id DESC LIMIT $10`, actor.TenantID, projectID, recordID, nodeID, access.memberID(), access.admin,
		attempt, position.At, sql.NullString{String: position.ID, Valid: position.ID != ""}, limit+1)
	if err != nil {
		return RecordReviewIssuePage{}, err
	}
	page := RecordReviewIssuePage{Items: sliceOrEmpty(items)}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		cursor, err := json.Marshal(recordHistoryPosition{Scope: scope, At: &last.RaisedAt, ID: last.RecordID})
		if err != nil {
			return RecordReviewIssuePage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(cursor)
	}
	return page, tx.Commit()
}

func (access recordAccess) canReadReviewIssueRound(ctx context.Context, recordID, nodeID string, attempt int) (bool, error) {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return false, err
	}
	var current *ProjectWorkflowNode
	if flow != nil && flow.NodeFlow != nil {
		index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == nodeID })
		if index >= 0 {
			current = &flow.NodeFlow.Nodes[index]
		}
	}
	if current != nil {
		visible, err := memberNotificationNodeLinkVisible(ctx, access, recordID, *current)
		if err != nil {
			return false, err
		}
		if !visible {
			return false, missingReviewIssueNode()
		}
	}

	// Issues in this exact round share the same original workflow pin.
	// When the node has been removed, an outsider cannot establish access to
	// its historical route solely through an unreadable issue.
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT configured.item FROM record_review_issues q
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(q.tenant_id,q.project_id,q.source_record_id)
		JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(q.tenant_id,q.project_id,q.issue_record_id)
		JOIN project_record_flows origin ON (origin.tenant_id,origin.project_id,origin.type_id,origin.config_revision,origin.flow_key)
			=(q.tenant_id,q.project_id,r.type_id,q.source_flow_config_revision,q.source_workflow_id)
		CROSS JOIN LATERAL jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS configured(item)
		WHERE (q.tenant_id,q.project_id,q.source_record_id,q.source_node_id,q.source_node_attempt)=($1,$2,$3,$4,$5)
			AND configured.item->>'id'=q.source_node_id
			AND ($8::boolean OR `+authzsql.RowVisible(authzsql.Table("issue"), authzsql.Param(6), authzsql.Param(7), authzsql.NotDeleted)+`) LIMIT 1`,
		tenantID, projectID, recordID, nodeID, attempt, access.memberID(), access.admin, current != nil || access.admin).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		if current == nil {
			return false, missingReviewIssueNode()
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var pinned ProjectWorkflowNode
	if err := json.Unmarshal(raw, &pinned); err != nil {
		return false, err
	}
	readable, err := memberNotificationNodeLinkVisible(ctx, access, recordID, pinned)
	if err == nil && !readable && current == nil {
		return false, missingReviewIssueNode()
	}
	return readable, err
}

func missingReviewIssueNode() error {
	return missing("node_not_found", "节点不存在")
}

var recordReviewIssuesSelect = `SELECT issue.id,issue.type_id,issue.title,issue.status,
	COALESCE(issue_status.item->>'name',''),COALESCE(issue_status.item->>'category',''),
	COALESCE((SELECT jsonb_agg(assignee.member_id ORDER BY assignee.member_id) FROM record_assignees assignee
		WHERE (assignee.tenant_id,assignee.project_id,assignee.record_id)=(issue.tenant_id,issue.project_id,issue.id)), '[]'::jsonb),
	CASE WHEN q.element_record_id IS NOT NULL AND ` + authzsql.RowVisible(authzsql.Table("element"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted) + ` THEN element.id::text ELSE '' END,
	q.source_workflow_id,q.source_node_attempt,q.raised_at,
	issue.archived_at IS NOT NULL OR issue.deleted_at IS NOT NULL OR COALESCE(issue_status.item->>'category'='done',false)
	FROM record_review_issues q
	JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(q.tenant_id,q.project_id,q.issue_record_id)
	JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
		=(issue.tenant_id,issue.project_id,issue.flow_config_revision,issue.type_id,issue.flow_key)
	LEFT JOIN LATERAL (
		SELECT item FROM jsonb_array_elements(flow.snapshot->'statuses') AS configured(item)
		WHERE configured.item->>'id'=issue.status LIMIT 1
	) issue_status ON true
	LEFT JOIN records element ON (element.tenant_id,element.project_id,element.id)=(q.tenant_id,q.project_id,q.element_record_id)`

func scanRecordReviewIssue(row scanner) (RecordReviewIssue, error) {
	var issue RecordReviewIssue
	var assignees []byte
	err := row.Scan(&issue.RecordID, &issue.TypeID, &issue.Title, &issue.Status, &issue.StatusName, &issue.StatusCategory,
		&assignees, &issue.ElementRecordID, &issue.WorkflowID, &issue.Attempt, &issue.RaisedAt, &issue.Closed)
	if err != nil {
		return issue, err
	}
	issue.RaisedAt = issue.RaisedAt.UTC()
	return issue, json.Unmarshal(assignees, &issue.AssigneeIDs)
}
