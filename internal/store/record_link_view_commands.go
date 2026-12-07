package store

import (
	"context"
	"strconv"

	"ones.local/backend/internal/authzsql"
)

func validRecordLinkAnchorGuard(formID string, anchorRevision WorkItemRevision) bool {
	return configIdentifier.MatchString(formID) && anchorRevision.Valid()
}

func (view *recordLinkView) checkAnchorGuard(formID string, anchorRevision WorkItemRevision) error {
	if view.formID != formID || view.anchorRevision != anchorRevision {
		return conflict("stale_record_link_view", "工作项或详情表单已更新，请重新打开关联视图")
	}
	return nil
}

func requireRecordLinkViewMatch(ctx context.Context, access recordAccess, view *recordLinkView, recordID string) error {
	matches, err := recordLinkViewMatches(ctx, access, view, recordID)
	if err == nil && !matches {
		return conflict("record_link_view_filter_mismatch", "工作项不符合此关联视图的筛选条件，或当前身份无权读取筛选字段")
	}
	return err
}

func recordLinkViewMatches(ctx context.Context, access recordAccess, view *recordLinkView, recordID string) (bool, error) {
	if err := requireRecordLinkViewWorkflow(ctx, access, view, recordID); err != nil {
		return false, err
	}
	if view.source.Filter == nil {
		return true, nil
	}
	args := []any{access.actor.TenantID, access.projectID, access.memberID(), access.admin, recordID}
	condition, err := view.fieldFilterPredicateWithReadAccess(func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}, authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4)))
	if err != nil {
		return false, err
	}
	var matches bool
	err = access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $5::uuid)
		AND $3::text IS NOT NULL AND $4::boolean IS NOT NULL`+condition+`)`, args...).Scan(&matches)
	return matches, err
}

func requireRecordLinkViewWorkflow(ctx context.Context, access recordAccess, view *recordLinkView, recordID string) error {
	if len(view.source.WorkflowIDs) == 0 {
		return nil
	}
	args := []any{access.actor.TenantID, access.projectID, recordID}
	clause := view.workflowPredicate(func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	})
	var matches bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3::uuid)`+clause+`)`, args...).Scan(&matches)
	if err == nil && !matches {
		return conflict("record_link_view_workflow_mismatch", "工作项的工作流不属于此关联来源的范围")
	}
	return err
}
