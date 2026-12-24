package definition

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

// SpaceAccessAvailability answers only members of the space, people with a pending
// request and, while the space accepts requests, everybody in the organization.
// For anyone else the space does not exist.
func (s *Service) SpaceAccessAvailability(ctx context.Context, actor definitionbiz.Actor, spaceID string) (definitionbiz.SpaceAccessAvailability, error) {
	if actor.Kind() != authz.Member {
		return definitionbiz.SpaceAccessAvailability{}, applicationOperationForbidden()
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceAccessAvailability, error) {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.SpaceAccessAvailability{}, err
		}
		var result definitionbiz.SpaceAccessAvailability
		var open bool
		err := tx.QueryRowContext(ctx, `SELECT target.name,
			EXISTS (SELECT 1 FROM space_effective_members WHERE (tenant_id,space_id,member_id)=($1,$2,$3)),
			COALESCE((SELECT id FROM space_access_requests
				WHERE (tenant_id,space_id,applicant_member_id)=($1,$2,$3) AND status='pending'),''),
			EXISTS (SELECT 1`+activeSpaceAccessApproversSQL+`)
			FROM active_spaces target WHERE (target.tenant_id,target.id)=($1,$2)`, actor.TenantID(), spaceID, actor.MemberID()).
			Scan(&result.SpaceName, &result.Member, &result.PendingRequestID, &open)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !result.Member && !open && result.PendingRequestID == "" {
			return definitionbiz.SpaceAccessAvailability{}, spaceAccessRequestUnavailable()
		}
		if err != nil {
			return definitionbiz.SpaceAccessAvailability{}, err
		}
		result.CanRequest = open && !result.Member
		return result, nil
	})
}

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
