package store

import (
	"context"
	"strconv"
)

// The caller has already authorized the work item and holds the target
// project lock. Use the same predicate as the view and candidate queries.
func requireCrossSpaceRelatedViewFilterMatch(ctx context.Context, access recordAccess,
	filter *CrossSpaceRelatedViewFilter, recordID string) error {
	matches, err := crossSpaceRelatedViewFilterMatches(ctx, access, filter, recordID)
	if err == nil && !matches {
		return conflict("cross_space_related_view_filter_mismatch", "工作项不符合此跨空间关联视图的筛选条件，或当前身份无权读取筛选字段")
	}
	return err
}

func crossSpaceRelatedViewFilterMatches(ctx context.Context, access recordAccess,
	filter *CrossSpaceRelatedViewFilter, recordID string) (bool, error) {
	if filter == nil {
		return true, nil
	}
	args := []any{access.actor.TenantID, access.projectID, access.memberID(), access.admin, recordID}
	predicate, err := crossSpaceRelatedViewFilterPredicate(filter, func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}, "$3", "$4")
	if err != nil {
		return false, err
	}
	var matches bool
	err = access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id,r.project_id,r.id) = ($1,$2,$5::uuid)
		AND $3::text IS NOT NULL AND $4::boolean IS NOT NULL
		AND r.archived_at IS NULL AND r.deleted_at IS NULL AND (`+predicate+`))`, args...).Scan(&matches)
	return matches, err
}
