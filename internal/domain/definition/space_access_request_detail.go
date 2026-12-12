package definition

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/kernel/authz"
)

// SpaceAccessRequestDetail opens an inbox or review link under current request
// permissions, including after an applicant has lost ordinary space access.
func (s *Service) SpaceAccessRequestDetail(ctx context.Context, actor Actor, spaceID, requestID string) (SpaceAccessRequest, error) {
	if actor.Kind() != authz.Member {
		return SpaceAccessRequest{}, applicationOperationForbidden()
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (SpaceAccessRequest, error) {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return SpaceAccessRequest{}, err
		}
		request, err := scanSpaceAccessRequest(tx.QueryRowContext(ctx, `SELECT `+spaceAccessRequestColumns+`
			FROM space_access_requests WHERE (tenant_id,space_id,id)=($1,$2,$3)
			AND (applicant_member_id=$4 OR EXISTS (SELECT 1`+activeSpaceAccessApproversSQL+` AND approver.member_id=$4))`,
			actor.TenantID(), spaceID, requestID, actor.MemberID()))
		if errors.Is(err, sql.ErrNoRows) {
			return SpaceAccessRequest{}, missing("space_access_request_not_found", "访问申请不存在或无法访问")
		}
		if err != nil {
			return SpaceAccessRequest{}, err
		}
		return request, nil
	})
}
