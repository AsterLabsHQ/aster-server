package definition

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

// SpaceAccessRequestDetail opens an inbox or review link under current request
// permissions, including after an applicant has lost ordinary space access.
func (s *Service) SpaceAccessRequestDetail(ctx context.Context, actor definitionbiz.Actor, spaceID, requestID string) (definitionbiz.SpaceAccessRequest, error) {
	if actor.Kind() != authz.Member {
		return definitionbiz.SpaceAccessRequest{}, applicationOperationForbidden()
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceAccessRequest, error) {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}
		request, err := scanSpaceAccessRequest(tx.QueryRowContext(ctx, `SELECT `+spaceAccessRequestColumns+`
			FROM space_access_requests WHERE (tenant_id,space_id,id)=($1,$2,$3)
			AND (applicant_member_id=$4 OR EXISTS (SELECT 1`+activeSpaceAccessApproversSQL+` AND approver.member_id=$4))`,
			actor.TenantID(), spaceID, requestID, actor.MemberID()))
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.SpaceAccessRequest{}, missing("space_access_request_not_found", "访问申请不存在或无法访问")
		}
		if err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}
		return request, nil
	})
}
