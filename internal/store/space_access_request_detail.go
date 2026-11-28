package store

import (
	"context"
	"database/sql"
	"errors"
)

// SpaceAccessRequestDetail opens an inbox or review link under current request
// permissions, including after an applicant has lost ordinary space access.
func (s *Store) SpaceAccessRequestDetail(ctx context.Context, actor Principal, spaceID, requestID string) (SpaceAccessRequest, error) {
	if actor.IsApplication() {
		return SpaceAccessRequest{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceAccessRequest{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return SpaceAccessRequest{}, err
	}
	result, err := scanSpaceAccessRequest(tx.QueryRowContext(ctx, `SELECT `+spaceAccessRequestColumns+`
		FROM space_access_requests WHERE (tenant_id,space_id,id)=($1,$2,$3)
		AND (applicant_member_id=$4 OR EXISTS (SELECT 1`+activeSpaceAccessApproversSQL+` AND approver.member_id=$4))`,
		actor.TenantID, spaceID, requestID, actor.MemberID))
	if errors.Is(err, sql.ErrNoRows) {
		return SpaceAccessRequest{}, missing("space_access_request_not_found", "访问申请不存在或无法访问")
	}
	if err != nil {
		return SpaceAccessRequest{}, err
	}
	return result, tx.Commit()
}
