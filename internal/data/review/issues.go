package review

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const insertReviewIssueSQL = `INSERT INTO record_review_issues (
	tenant_id,project_id,issue_record_id,source_record_id,source_node_id,source_node_attempt,
	source_flow_config_revision,source_workflow_id,source_workflow_epoch,gate_node_id,gate_workflow_epoch,gate_from_attempt,
	relation_id,element_record_id,raised_by_member_id)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$5,$9,$6,$10,$11,$12)`

const selectAttachedReviewIssueElementSQL = `SELECT EXISTS(SELECT 1 FROM record_plan_generated_deliverables
	WHERE (tenant_id,project_id,source_id,source_node_id,source_config_revision,source_workflow_id,source_workflow_epoch,deliverable_id)
		=($1,$2,$3,$4,$5,$6,$7,$8) AND binding_state='attached')`

const selectRelationEndpointsSQL = `SELECT source_type_id,target_type_id FROM relation_defs
	WHERE (tenant_id,project_id,id)=($1,$2,$3)`

const reviewIssuesSelectPrefix = `SELECT issue.id,issue.type_id,issue.title,issue.status,
	COALESCE(issue_status.item->>'name',''),COALESCE(issue_status.item->>'category',''),
	COALESCE((SELECT jsonb_agg(assignee.member_id ORDER BY assignee.member_id) FROM record_assignees assignee
		WHERE (assignee.tenant_id,assignee.project_id,assignee.record_id)=(issue.tenant_id,issue.project_id,issue.id)), '[]'::jsonb),
	CASE WHEN q.element_record_id IS NOT NULL AND `

const reviewIssuesSelectSuffix = ` THEN element.id::text ELSE '' END,
	q.source_workflow_id,q.source_node_attempt,q.raised_at,
	issue.archived_at IS NOT NULL OR issue.terminated_at IS NOT NULL OR issue.deleted_at IS NOT NULL OR COALESCE(issue_status.item->>'category'='done',false)
	FROM record_review_issues q
	JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(q.tenant_id,q.project_id,q.issue_record_id)
	JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
		=(issue.tenant_id,issue.project_id,issue.flow_config_revision,issue.type_id,issue.flow_key)
	LEFT JOIN LATERAL (
		SELECT item FROM jsonb_array_elements(flow.snapshot->'statuses') AS configured(item)
		WHERE configured.item->>'id'=issue.status LIMIT 1
	) issue_status ON true
	LEFT JOIN records element ON (element.tenant_id,element.project_id,element.id)=(q.tenant_id,q.project_id,q.element_record_id)`

const selectPinnedReviewIssueNodePrefix = `SELECT configured.item FROM record_review_issues q
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=(q.tenant_id,q.project_id,q.source_record_id)
	JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(q.tenant_id,q.project_id,q.issue_record_id)
	JOIN project_record_flows origin ON (origin.tenant_id,origin.project_id,origin.type_id,origin.config_revision,origin.flow_key)
		=(q.tenant_id,q.project_id,r.type_id,q.source_flow_config_revision,q.source_workflow_id)
	CROSS JOIN LATERAL jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS configured(item)
	WHERE (q.tenant_id,q.project_id,q.source_record_id,q.source_node_id,q.source_node_attempt)=($1,$2,$3,$4,$5)
		AND configured.item->>'id'=q.source_node_id
		AND ($8::boolean OR `

// ReviewIssueCommand is an admitted request ready to acquire review locks.
type ReviewIssueCommand struct {
	service                     *Service
	actor                       reviewbiz.Actor
	projectID, recordID, nodeID string
	input                       reviewbiz.RaiseRecordReviewIssueInput
	title                       string
	assignees                   []string
}

func (s *Service) PrepareRaiseReviewIssue(actor reviewbiz.Actor, projectID, recordID, nodeID string,
	input reviewbiz.RaiseRecordReviewIssueInput,
) (ReviewIssueCommand, error) {
	if actor.IsApplication() {
		return ReviewIssueCommand{}, applicationOperationForbidden()
	}
	if !platformid.IsValidUUIDv7(recordID) || !configIdentifier.MatchString(nodeID) || !input.Revision.Valid() || input.Attempt < 1 ||
		(input.ElementRecordID != "" && !platformid.IsValidUUIDv7(input.ElementRecordID)) || len(input.Values) > 80 || len(input.AssigneeIDs) > 50 {
		return ReviewIssueCommand{}, errs.Invalid("invalid_review_issue", "请提供有效的评审工作项、节点轮次和问题内容")
	}
	if s.collaborators.BeginReviewIssueWrite == nil || s.collaborators.NormalizeTitle == nil || s.collaborators.NormalizeAssignees == nil {
		return ReviewIssueCommand{}, errCollaboratorsRequired
	}
	title, err := s.collaborators.NormalizeTitle(input.Title)
	if err != nil {
		return ReviewIssueCommand{}, err
	}
	assignees, err := s.collaborators.NormalizeAssignees(input.AssigneeIDs)
	if err != nil {
		return ReviewIssueCommand{}, err
	}
	return ReviewIssueCommand{
		service: s, actor: actor, projectID: projectID, recordID: recordID, nodeID: nodeID,
		input: input, title: title, assignees: assignees,
	}, nil
}

// ReviewIssueWrite holds the validated issue creation and gate binding.
type ReviewIssueWrite struct {
	Record  reviewmodel.PreparedReviewIssueRecord
	tx      *sql.Tx
	command ReviewIssueCommand
	scope   reviewmodel.ReviewNodeWriteScope
}

func (c ReviewIssueCommand) Begin(ctx context.Context, tx *sql.Tx, shared bool) (ReviewIssueWrite, error) {
	tenantID, projectID, nodeID, input := c.actor.TenantID(), c.projectID, c.nodeID, c.input
	scope, err := c.service.collaborators.BeginReviewIssueWrite(ctx, tx, c.actor, projectID, c.recordID, nodeID, input.Attempt, shared)
	if err != nil {
		return ReviewIssueWrite{}, err
	}
	config := scope.IssueConfig
	if config == nil {
		return ReviewIssueWrite{}, errs.Conflict("review_issues_not_configured", "当前节点未配置评审问题")
	}
	if input.ElementRecordID != "" {
		if err := requireReviewIssueElementTx(ctx, tx, scope, tenantID, projectID, nodeID, input.ElementRecordID); err != nil {
			return ReviewIssueWrite{}, err
		}
	}
	direction, err := reviewIssueLinkDirectionTx(ctx, tx, tenantID, projectID, scope.SourceTypeID, config)
	if err != nil {
		return ReviewIssueWrite{}, err
	}
	prepared, err := scope.PrepareIssueRecord(ctx, reviewmodel.CreateIssueRecordInput{
		TypeID: config.TypeID, Title: c.title, Values: input.Values, AssigneeIDs: c.assignees,
		RelationID: config.RelationID, Direction: direction,
	})
	if err != nil {
		return ReviewIssueWrite{}, err
	}
	if err := consumeReviewRevisionStampTx(ctx, tx, scope, tenantID, projectID, nodeID, input.Attempt, RevisionPurposeIssue, input.Revision); err != nil {
		return ReviewIssueWrite{}, err
	}
	return ReviewIssueWrite{Record: prepared, tx: tx, command: c, scope: scope}, nil
}

func (w ReviewIssueWrite) BindGate(ctx context.Context, issueID string) error {
	c, scope := w.command, w.scope
	_, err := w.tx.ExecContext(ctx, insertReviewIssueSQL,
		c.actor.TenantID(), c.projectID, issueID, scope.SourceID, c.nodeID, c.input.Attempt,
		scope.FlowConfigRevision, scope.SourceWorkflowID, scope.WorkflowEpoch, scope.IssueConfig.RelationID,
		sql.NullString{String: c.input.ElementRecordID, Valid: c.input.ElementRecordID != ""}, scope.MemberID)
	return err
}

func (w ReviewIssueWrite) Result(ctx context.Context, issueID string) (reviewbiz.RaisedRecordReviewIssue, error) {
	revision, err := w.scope.CurrentReviewRevision(ctx)
	if err != nil {
		return reviewbiz.RaisedRecordReviewIssue{}, err
	}
	selectOne := reviewIssuesSelectPrefix +
		authzsql.RowVisible(authzsql.Table("element"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted) +
		reviewIssuesSelectSuffix + `
		WHERE (q.tenant_id,q.project_id,q.source_record_id,q.source_node_id,q.issue_record_id)=($1,$2,$3,$4,$7)
			AND ` + authzsql.RowVisible(authzsql.Table("issue"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)
	c := w.command
	issue, err := scanRecordReviewIssue(w.tx.QueryRowContext(ctx, selectOne,
		c.actor.TenantID(), c.projectID, c.recordID, c.nodeID, w.scope.MemberID, w.scope.Admin, issueID))
	if errors.Is(err, sql.ErrNoRows) {
		return reviewbiz.RaisedRecordReviewIssue{}, invisibleRecord()
	}
	return reviewbiz.RaisedRecordReviewIssue{Issue: issue, SourceNodeRevision: revision}, err
}

func requireReviewIssueElementTx(ctx context.Context, tx *sql.Tx, scope reviewmodel.ReviewNodeWriteScope,
	tenantID, projectID, nodeID, elementID string,
) error {
	if err := scope.RequireRecordVisibility(ctx, elementID, true); err != nil {
		return err
	}
	var exists bool
	err := tx.QueryRowContext(ctx, selectAttachedReviewIssueElementSQL,
		tenantID, projectID, scope.SourceID, nodeID, scope.FlowConfigRevision, scope.SourceWorkflowID, scope.WorkflowEpoch, elementID).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return errs.Invalid("invalid_review_issue_element", "请选择当前评审节点已绑定的评审要素")
	}
	return nil
}

func reviewIssueLinkDirectionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, sourceTypeID string,
	config *reviewmodel.ReviewIssueConfig,
) (string, error) {
	var from, to string
	err := tx.QueryRowContext(ctx, selectRelationEndpointsSQL, tenantID, projectID, config.RelationID).Scan(&from, &to)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if from == sourceTypeID && to == config.TypeID {
		return "reverse", nil
	}
	if from == config.TypeID && to == sourceTypeID {
		return "forward", nil
	}
	return "", errs.Conflict("review_issue_relation_unavailable", "评审问题配置中的关联关系在当前项目已不可用")
}

func (s *Service) RecordReviewIssues(ctx context.Context, actor reviewbiz.Actor, projectID, recordID, nodeID string, attempt int,
	input reviewbiz.RecordReviewIssueQuery,
) (reviewbiz.RecordReviewIssuePage, error) {
	if !platformid.IsValidUUIDv7(recordID) || !configIdentifier.MatchString(nodeID) || attempt < 1 {
		return reviewbiz.RecordReviewIssuePage{}, errs.Invalid("invalid_review_issue_query", "请提供有效的工作项、节点和评审轮次")
	}
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return reviewbiz.RecordReviewIssuePage{}, err
	}
	hash := sha256.Sum256([]byte(strings.Join([]string{"review-issues", actor.TenantID(), projectID, recordID, nodeID, strconv.Itoa(attempt)}, "\x00")))
	scopeKey := base64.RawURLEncoding.EncodeToString(hash[:])
	position, err := decodeReviewIssueCursor(input.Cursor, scopeKey)
	if err != nil {
		return reviewbiz.RecordReviewIssuePage{}, err
	}
	if position.ID != "" && !platformid.IsValidUUIDv7(position.ID) {
		return reviewbiz.RecordReviewIssuePage{}, errs.Invalid("invalid_cursor", "评审问题分页标识无效")
	}
	if s.collaborators.AuthorizeReviewIssueRead == nil {
		return reviewbiz.RecordReviewIssuePage{}, errCollaboratorsRequired
	}
	var page reviewbiz.RecordReviewIssuePage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		readScope, err := s.collaborators.AuthorizeReviewIssueRead(ctx, tx, actor, projectID, recordID)
		if err != nil {
			return err
		}
		readable, err := canReadReviewIssueRoundTx(ctx, tx, readScope, actor.TenantID(), projectID, recordID, nodeID, attempt)
		if err != nil {
			return err
		}
		if !readable {
			// The current node is visible, but the historical issue round is private.
			page = reviewbiz.RecordReviewIssuePage{Items: []reviewbiz.RecordReviewIssue{}}
			return nil
		}
		selectPage := reviewIssuesSelectPrefix +
			authzsql.RowVisible(authzsql.Table("element"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted) +
			reviewIssuesSelectSuffix + `
			WHERE (q.tenant_id,q.project_id,q.source_record_id,q.source_node_id,q.source_node_attempt)=($1,$2,$3,$4,$7)
				AND ($8::timestamptz IS NULL OR (q.raised_at,q.issue_record_id)<($8,$9::uuid))
				AND ` + authzsql.RowVisible(authzsql.Table("issue"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted) + `
			ORDER BY q.raised_at DESC,q.issue_record_id DESC LIMIT $10`
		rows, err := tx.QueryContext(ctx, selectPage, actor.TenantID(), projectID, recordID, nodeID,
			readScope.MemberID, readScope.Admin, attempt, position.At,
			sql.NullString{String: position.ID, Valid: position.ID != ""}, limit+1)
		if err != nil {
			return err
		}
		items, err := platformdb.ScanRows(rows, scanRecordReviewIssue)
		if err != nil {
			return err
		}
		page = reviewbiz.RecordReviewIssuePage{Items: items}
		if len(items) > limit {
			page.Items = items[:limit]
			last := page.Items[limit-1]
			cursor, err := json.Marshal(reviewIssueCursor{Scope: scopeKey, At: &last.RaisedAt, ID: last.RecordID})
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(cursor)
		}
		return nil
	})
	if err != nil {
		return reviewbiz.RecordReviewIssuePage{}, err
	}
	return page, nil
}

func canReadReviewIssueRoundTx(ctx context.Context, tx *sql.Tx, readScope reviewmodel.ReviewIssueReadScope,
	tenantID, projectID, recordID, nodeID string, attempt int,
) (bool, error) {
	currentRaw, err := readScope.LoadCurrentNodeJSON(ctx, nodeID)
	if err != nil {
		return false, err
	}
	if len(currentRaw) > 0 {
		visible, err := readScope.CanReadNodeJSON(ctx, currentRaw)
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
	selectPinned := selectPinnedReviewIssueNodePrefix +
		authzsql.RowVisible(authzsql.Table("issue"), authzsql.Param(6), authzsql.Param(7), authzsql.NotDeleted) + `) LIMIT 1`
	err = tx.QueryRowContext(ctx, selectPinned,
		tenantID, projectID, recordID, nodeID, attempt, readScope.MemberID, readScope.Admin, len(currentRaw) > 0 || readScope.Admin).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		if len(currentRaw) == 0 {
			return false, missingReviewIssueNode()
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	readable, err := readScope.CanReadNodeJSON(ctx, raw)
	if err == nil && !readable && len(currentRaw) == 0 {
		return false, missingReviewIssueNode()
	}
	return readable, err
}

func missingReviewIssueNode() error {
	return errs.NotFound("node_not_found", "节点不存在")
}

type reviewIssueCursor struct {
	Scope string     `json:"scope"`
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
}

func decodeReviewIssueCursor(cursor, scope string) (reviewIssueCursor, error) {
	if cursor == "" {
		return reviewIssueCursor{}, nil
	}
	invalidCursor := errs.Invalid("invalid_cursor", "工作项动态分页标识无效")
	if len(cursor) > 512 {
		return reviewIssueCursor{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return reviewIssueCursor{}, invalidCursor
	}
	var position reviewIssueCursor
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope || position.At == nil || position.At.IsZero() ||
		!configIdentifier.MatchString(position.ID) {
		return reviewIssueCursor{}, invalidCursor
	}
	return position, nil
}

func recordPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, errs.Invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

func scanRecordReviewIssue(row platformdb.RowScanner) (reviewbiz.RecordReviewIssue, error) {
	var issue reviewbiz.RecordReviewIssue
	var assignees []byte
	err := row.Scan(&issue.RecordID, &issue.TypeID, &issue.Title, &issue.Status, &issue.StatusName, &issue.StatusCategory,
		&assignees, &issue.ElementRecordID, &issue.WorkflowID, &issue.Attempt, &issue.RaisedAt, &issue.Closed)
	if err != nil {
		return issue, err
	}
	issue.RaisedAt = issue.RaisedAt.UTC()
	return issue, json.Unmarshal(assignees, &issue.AssigneeIDs)
}
