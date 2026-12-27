package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const createWorkTimeEntryOperation = "create_work_time_entry"

// AuthorizeWorkTimeRecordReadTx checks visibility of active or archived records.
func AuthorizeWorkTimeRecordReadTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) error {
	if subject.Kind() != authz.Member {
		return applicationOperationForbidden()
	}
	access, err := loadRecordAccess(ctx, tx, workitembiz.Actor{Subject: subject}, projectID)
	if err != nil {
		return err
	}
	return access.requireVisible(ctx, recordID)
}

// AuthorizeWorkTimeSummaryReadTx verifies the explicit team read policy and optional node access.
func AuthorizeWorkTimeSummaryReadTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID, nodeID string) (string, error) {
	if subject.Kind() != authz.Member {
		return "", applicationOperationForbidden()
	}
	actor := workitembiz.Actor{Subject: subject}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return "", err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return "", err
	}
	record, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, recordID)
	if err != nil {
		return "", err
	}
	action, err := access.loadCurrentRecordActionAccess(ctx, recordID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", workTimeSummaryForbidden()
	}
	if err != nil {
		return "", err
	}
	if action.policy.TeamWorkTime == nil {
		return "", workTimeSummaryForbidden()
	}
	allowed, err := action.allowsAction(ctx, access, record, action.policy.TeamWorkTime, false, true)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", workTimeSummaryForbidden()
	}
	if nodeID != "" {
		if _, err := loadRecordManualNodeAccess(ctx, access, recordID, nodeID, true); err != nil {
			return "", workTimeEntryNodeError(err)
		}
	}
	return record.TypeID, nil
}

// ReadableWorkTimeNodesTx reports for each node whether the caller may see the
// time on it. An unknown or restricted node of an earlier workflow has no
// roster any more, so only node administrators see it.
func ReadableWorkTimeNodesTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string, nodes []planningmodel.WorkTimeNode) ([]bool, error) {
	readable := make([]bool, len(nodes))
	if len(nodes) == 0 {
		return readable, nil
	}
	access, err := loadRecordAccess(ctx, tx, workitembiz.Actor{Subject: subject}, projectID)
	if err != nil {
		return nil, err
	}
	revisions := make([]int64, len(nodes))
	types, flows, ids := make([]string, len(nodes)), make([]string, len(nodes)), make([]string, len(nodes))
	for i, node := range nodes {
		revisions[i], types[i], flows[i], ids[i] = node.ConfigRevision, node.TypeID, node.WorkflowID, node.NodeID
	}
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE((SELECT NOT COALESCE((node.def->>'restricted')::boolean,false)
			FROM project_record_flows f CROSS JOIN LATERAL jsonb_array_elements(f.snapshot #> '{nodeFlow,nodes}') node(def)
			WHERE (f.tenant_id,f.project_id,f.config_revision,f.type_id,f.flow_key)=($1,$2,wanted.revision,wanted.type_id,wanted.flow_key)
			AND node.def->>'id'=wanted.node_id LIMIT 1),false)
		FROM unnest($3::bigint[],$4::text[],$5::text[],$6::text[]) WITH ORDINALITY wanted(revision,type_id,flow_key,node_id,position)
		ORDER BY wanted.position`, subject.TenantID(), projectID, revisions, types, flows, ids)
	open, err := scanRows(rows, err, func(row scanner) (bool, error) {
		var value bool
		err := row.Scan(&value)
		return value, err
	})
	if err != nil {
		return nil, err
	}
	for i, node := range nodes {
		switch {
		case open[i] || access.admin:
			readable[i] = true
		case node.Current:
			_, err := loadRecordManualNodeAccess(ctx, access, recordID, node.NodeID, true)
			if err != nil && !errs.HasCode(err, "node_personal_plan_not_found") {
				return nil, err
			}
			readable[i] = err == nil
		}
	}
	return readable, nil
}

// AuthorizeWorkTimeWriteTx locks the tenant directory and project before
// verifying record write authority. The returned check runs after receipt lookup.
func AuthorizeWorkTimeWriteTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) (func(context.Context, string) error, error) {
	if subject.Kind() != authz.Member {
		return nil, applicationOperationForbidden()
	}
	actor := workitembiz.Actor{Subject: subject}
	if _, err := lockProjectWriteRevision(ctx, tx, actor, projectID, "", true); err != nil {
		return nil, err
	}
	scope, err := recordAuthorizationContext(tx, actor, projectID, "work_time.write_own")
	if err != nil {
		return nil, err
	}
	access, err := loadRecordWriteAccess(ctx, scope.Transaction(), actor, scope.ProjectID())
	if err != nil {
		return nil, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return nil, err
	}
	record, err := findFullRecord(ctx, scope.Transaction(), scope.Subject().TenantID(), scope.ProjectID(), recordID)
	if err != nil {
		return nil, err
	}
	action, err := access.loadRecordActionAccess(ctx, recordID)
	if err != nil {
		return nil, err
	}
	if err := action.require(ctx, access, record, action.policy.Update, true); err != nil {
		return nil, err
	}
	return func(ctx context.Context, nodeID string) error {
		if err := access.requireWorkTimeTracking(ctx, recordID, nodeID); err != nil {
			return err
		}
		if nodeID == "" {
			return nil
		}
		node, err := loadRecordManualNodeAccess(ctx, access, recordID, nodeID, false)
		if err != nil {
			return workTimeEntryNodeError(err)
		}
		if !node.eligible[actor.MemberID()] {
			return forbidden("work_time_entry_node_forbidden", "只有当前节点负责人可以登记实际工时")
		}
		if node.node.TimeTrackingDisabled {
			return workTimeTrackingForbidden()
		}
		return nil
	}, nil
}

func (access recordAccess) requireWorkTimeTracking(ctx context.Context, recordID, nodeID string) error {
	var mode string
	err := access.tx.QueryRowContext(ctx, `SELECT kind.work_time_tracking FROM records r
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, access.actor.TenantID(), access.projectID, recordID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return workTimeTrackingForbidden()
	}
	if err != nil {
		return err
	}
	switch configengine.EffectiveWorkTimeTracking(mode) {
	case configengine.WorkTimeTrackingAll:
		return nil
	case configengine.WorkTimeTrackingWorkItem:
		if nodeID == "" {
			return nil
		}
	case configengine.WorkTimeTrackingNode:
		if nodeID != "" {
			return nil
		}
	}
	return workTimeTrackingForbidden()
}

func workTimeTrackingForbidden() error {
	return forbidden("work_time_tracking_disabled", "当前工作项类型或流程节点不允许此类工时登记")
}

func workTimeEntryNodeError(err error) error {
	if errs.HasCode(err, "node_personal_plan_not_found") || errs.HasCode(err, "record_node_flow_not_found") {
		return missing("work_time_entry_node_not_found", "流程节点不存在或无法访问")
	}
	return err
}

func workTimeSummaryForbidden() error {
	return forbidden("work_time_summary_forbidden", "当前成员没有查看团队工时的权限")
}

// LookupWorkTimeIdempotencyTx verifies the digest of a project-level work-time receipt.
func LookupWorkTimeIdempotencyTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte) ([]byte, bool, error) {
	scope := workitemmodel.NewIdempotencyReceiptScope(workitembiz.Actor{Subject: subject}, projectID, createWorkTimeEntryOperation, key)
	receipt, err := lookupIdempotencyReceipt(ctx, tx, scope)
	if err != nil || receipt == nil {
		return nil, false, err
	}
	if err := receipt.RequireHash(digest, "该幂等键已用于不同的登记请求"); err != nil {
		return nil, false, err
	}
	return receipt.Response, true, nil
}

// SaveWorkTimeIdempotencyTx records the accepted work-time registration inside tx.
func SaveWorkTimeIdempotencyTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte, response any) error {
	scope := workitemmodel.NewIdempotencyReceiptScope(workitembiz.Actor{Subject: subject}, projectID, createWorkTimeEntryOperation, key)
	return saveIdempotencyReceipt(ctx, tx, scope, digest, response)
}
