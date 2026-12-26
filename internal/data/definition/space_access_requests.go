package definition

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

const (
	spaceAccessRequestPending    = "pending"
	spaceAccessRequestApproved   = "approved"
	spaceAccessRequestRejected   = "rejected"
	spaceAccessRequestSuperseded = "superseded"
)

// Applicants are not in the space and reviewers may be unable to read the
// organization directory, so requests carry the names.
const spaceAccessRequestColumns = `id, applicant_member_id,
	(SELECT COALESCE(m.name,u.nickname,u.name) FROM tenant_members m LEFT JOIN users u ON u.id=m.user_id
		WHERE (m.tenant_id,m.id)=(space_access_requests.tenant_id,space_access_requests.applicant_member_id)),
	reason, status, COALESCE(replaces_request_id,''), COALESCE(decided_by_member_id,''),
	COALESCE((SELECT COALESCE(m.name,u.nickname,u.name) FROM tenant_members m LEFT JOIN users u ON u.id=m.user_id
		WHERE (m.tenant_id,m.id)=(space_access_requests.tenant_id,space_access_requests.decided_by_member_id)),''),
	created_at, decided_at`

func scanSpaceAccessRequest(row scanner) (definitionbiz.SpaceAccessRequest, error) {
	var result definitionbiz.SpaceAccessRequest
	var decidedAt sql.NullTime
	err := row.Scan(&result.ID, &result.ApplicantMemberID, &result.ApplicantName, &result.Reason, &result.Status, &result.ReplacesRequestID,
		&result.DecidedByMemberID, &result.DecidedByName, &result.CreatedAt, &decidedAt)
	if err == nil {
		result.CreatedAt = result.CreatedAt.UTC()
		if decidedAt.Valid {
			when := decidedAt.Time.UTC()
			result.DecidedAt = &when
		}
	}
	return result, err
}

func (s *Service) SubmitSpaceAccessRequest(ctx context.Context, actor definitionbiz.Actor, spaceID, idempotencyKey string,
	input definitionbiz.SubmitSpaceAccessRequestInput,
) (definitionbiz.SpaceAccessRequest, error) {
	if actor.Kind() != authz.Member {
		return definitionbiz.SpaceAccessRequest{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(idempotencyKey) {
		return definitionbiz.SpaceAccessRequest{}, invalid("invalid_idempotency_key", "请提供有效的幂等键")
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if !utf8.ValidString(input.Reason) || !configText(input.Reason, 500) ||
		(input.ReplacesRequestID != "" && !configIdentifier.MatchString(input.ReplacesRequestID)) {
		return definitionbiz.SpaceAccessRequest{}, invalid("invalid_space_access_request", "请填写 1 至 500 字的申请原因及有效的替换申请标识")
	}

	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceAccessRequest, error) {
		if err := lockSpaceAccessRequestScope(ctx, tx, actor, spaceID); err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}

		existing, err := scanSpaceAccessRequest(tx.QueryRowContext(ctx, `SELECT `+spaceAccessRequestColumns+`
			FROM space_access_requests WHERE (tenant_id,space_id,applicant_member_id,idempotency_key)=($1,$2,$3,$4)`,
			actor.TenantID(), spaceID, actor.MemberID(), idempotencyKey))
		if err == nil {
			if existing.Reason != input.Reason || existing.ReplacesRequestID != input.ReplacesRequestID {
				return definitionbiz.SpaceAccessRequest{}, conflict("idempotency_conflict", "该幂等键已用于不同的访问申请")
			}
			return existing, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.SpaceAccessRequest{}, err
		}

		recipients, err := loadActiveSpaceAccessApprovers(ctx, tx, actor.TenantID(), spaceID)
		if err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}
		if len(recipients) == 0 {
			return definitionbiz.SpaceAccessRequest{}, spaceAccessRequestUnavailable()
		}
		if member, err := hasEffectiveSpaceAccess(ctx, tx, actor, spaceID); err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		} else if member {
			return definitionbiz.SpaceAccessRequest{}, conflict("space_access_request_already_member", "当前身份已有该空间的访问权限")
		}
		if err := supersedeSpaceAccessRequest(ctx, tx, actor, spaceID, input.ReplacesRequestID); err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}

		return s.insertSpaceAccessRequest(ctx, tx, actor, spaceID, idempotencyKey, input, recipients)
	})
}

func supersedeSpaceAccessRequest(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID, replacesID string) error {
	if replacesID == "" {
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM space_access_requests
			WHERE (tenant_id,space_id,applicant_member_id)=($1,$2,$3) AND status='pending')`,
			actor.TenantID(), spaceID, actor.MemberID()).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return conflict("space_access_request_pending", "已有待审批的申请，替换时请指定原申请")
		}
		return nil
	}
	var supersededAt time.Time
	err := tx.QueryRowContext(ctx, `UPDATE space_access_requests SET status='superseded', decided_at=clock_timestamp()
		WHERE (tenant_id,space_id,applicant_member_id,id)=($1,$2,$3,$4) AND status='pending' RETURNING decided_at`,
		actor.TenantID(), spaceID, actor.MemberID(), replacesID).Scan(&supersededAt)
	if errors.Is(err, sql.ErrNoRows) {
		return staleSpaceAccessRequest()
	}
	if err != nil {
		return err
	}
	// Only the applicant replaces a request.
	name, err := spaceMemberName(ctx, tx, actor.TenantID(), actor.MemberID())
	if err != nil {
		return err
	}
	return appendSpaceAccessRequestEvent(ctx, tx, actor, spaceID, replacesID, name, "space.access_request_superseded",
		spaceAccessRequestSuperseded, supersededAt)
}

func (s *Service) insertSpaceAccessRequest(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID, idempotencyKey string,
	input definitionbiz.SubmitSpaceAccessRequestInput, recipients []string,
) (definitionbiz.SpaceAccessRequest, error) {
	id, err := platformid.NewString()
	if err != nil {
		return definitionbiz.SpaceAccessRequest{}, err
	}
	result, err := scanSpaceAccessRequest(tx.QueryRowContext(ctx, `INSERT INTO space_access_requests
		(tenant_id,space_id,id,applicant_member_id,reason,idempotency_key,replaces_request_id)
		VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,'')) RETURNING `+spaceAccessRequestColumns,
		actor.TenantID(), spaceID, id, actor.MemberID(), input.Reason, idempotencyKey, input.ReplacesRequestID))
	if err != nil {
		return definitionbiz.SpaceAccessRequest{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_access_request_recipients (tenant_id,space_id,request_id,member_id)
		SELECT $1,$2,$3,member_id FROM unnest($4::text[]) AS recipient(member_id)`,
		actor.TenantID(), spaceID, id, recipients); err != nil {
		return definitionbiz.SpaceAccessRequest{}, err
	}
	if err := s.appendSpaceAccessNotifications(ctx, tx, actor.TenantID(), spaceID, result,
		notificationmodel.SpaceAccessReviewNotification, result.CreatedAt, recipients); err != nil {
		return definitionbiz.SpaceAccessRequest{}, err
	}
	if err := appendSpaceAccessRequestEvent(ctx, tx, actor, spaceID, id, result.ApplicantName, "space.access_request_submitted",
		result.Status, result.CreatedAt); err != nil {
		return definitionbiz.SpaceAccessRequest{}, err
	}
	return result, nil
}

func (s *Service) DecideSpaceAccessRequest(ctx context.Context, actor definitionbiz.Actor, spaceID, requestID string,
	input definitionbiz.DecideSpaceAccessRequestInput,
) (definitionbiz.SpaceAccessRequest, error) {
	if actor.Kind() != authz.Member {
		return definitionbiz.SpaceAccessRequest{}, applicationOperationForbidden()
	}
	var decisionStatus string
	switch input.Decision {
	case "approve":
		decisionStatus = spaceAccessRequestApproved
	case "reject":
		decisionStatus = spaceAccessRequestRejected
	default:
		return definitionbiz.SpaceAccessRequest{}, invalid("invalid_space_access_request_decision", "请选择批准或拒绝")
	}

	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceAccessRequest, error) {
		if err := lockSpaceAccessRequestScope(ctx, tx, actor, spaceID); err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}
		if err := requireSpaceAccessRequestReviewer(ctx, tx, actor, spaceID); err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}

		existing, err := scanSpaceAccessRequest(tx.QueryRowContext(ctx, `SELECT `+spaceAccessRequestColumns+`
			FROM space_access_requests WHERE (tenant_id,space_id,id)=($1,$2,$3)`, actor.TenantID(), spaceID, requestID))
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.SpaceAccessRequest{}, missing("space_access_request_not_found", "访问申请不存在或无法访问")
		}
		if err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}
		switch existing.Status {
		case spaceAccessRequestSuperseded:
			return definitionbiz.SpaceAccessRequest{}, staleSpaceAccessRequest()
		case spaceAccessRequestApproved, spaceAccessRequestRejected:
			if existing.Status == decisionStatus && existing.DecidedByMemberID == actor.MemberID() {
				return existing, nil
			}
			return definitionbiz.SpaceAccessRequest{}, conflict("space_access_request_decision_conflict", "该访问申请已有审批结果")
		}
		if decisionStatus == spaceAccessRequestApproved {
			if err := grantRequestedSpaceMembership(ctx, tx, actor, spaceID, existing.ApplicantMemberID); err != nil {
				return definitionbiz.SpaceAccessRequest{}, err
			}
		}

		request, err := scanSpaceAccessRequest(tx.QueryRowContext(ctx, `UPDATE space_access_requests
			SET status=$4, decided_by_member_id=$5, decided_at=clock_timestamp()
			WHERE (tenant_id,space_id,id)=($1,$2,$3) AND status='pending' RETURNING `+spaceAccessRequestColumns,
			actor.TenantID(), spaceID, requestID, decisionStatus, actor.MemberID()))
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.SpaceAccessRequest{}, staleSpaceAccessRequest()
		}
		if err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}
		if err := s.appendSpaceAccessNotifications(ctx, tx, actor.TenantID(), spaceID, request,
			notificationmodel.SpaceAccessResultNotification, *request.DecidedAt, []string{request.ApplicantMemberID}); err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}
		if err := appendSpaceAccessRequestEvent(ctx, tx, actor, spaceID, requestID, request.ApplicantName, "space.access_request_decided",
			request.Status, *request.DecidedAt); err != nil {
			return definitionbiz.SpaceAccessRequest{}, err
		}
		return request, nil
	})
}

func (s *Service) appendSpaceAccessNotifications(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, request definitionbiz.SpaceAccessRequest,
	kind notificationmodel.SpaceAccessNotificationKind, occurredAt time.Time, recipients []string,
) error {
	if s.appendSpaceAccessNotification == nil {
		return errors.New("space access notification writer is required")
	}
	return s.appendSpaceAccessNotification(ctx, tx, notificationmodel.SpaceAccessNotificationWrite{
		TenantID: tenantID, SpaceID: spaceID, RequestID: request.ID, Kind: kind, Recipients: recipients, OccurredAt: occurredAt,
	})
}

func grantRequestedSpaceMembership(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID, applicantID string) error {
	active, err := tenantMemberActive(ctx, tx, actor.TenantID(), applicantID)
	if err != nil {
		return err
	}
	if !active {
		return conflict("space_access_request_applicant_inactive", "申请人已停用，无法开通空间访问权限")
	}
	// Directory and space locks stabilize both direct and inherited membership.
	inserted, err := tx.ExecContext(ctx, `INSERT INTO space_members (tenant_id,space_id,member_id,role)
		SELECT $1,$2,$3,'member' WHERE NOT EXISTS (SELECT 1 FROM space_effective_members
			WHERE (tenant_id,space_id,member_id)=($1,$2,$3))
		ON CONFLICT (tenant_id,space_id,member_id) DO NOTHING`, actor.TenantID(), spaceID, applicantID)
	if err != nil {
		return err
	}
	count, err := inserted.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	return appendSpaceMembershipChange(ctx, tx, actor, spaceID, applicantID, "", "member")
}

func lockSpaceAccessRequestScope(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID string) error {
	if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
		return err
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return err
	}
	// Applicants have no existing space role, so lock the scoped space row
	// directly. The policy and the applicant's eligibility are checked after it.
	var locked string
	err := tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE (tenant_id,id)=($1,$2) AND deleted_at IS NULL FOR UPDATE`,
		actor.TenantID(), spaceID).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return spaceAccessRequestUnavailable()
	}
	return err
}

func hasEffectiveSpaceAccess(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID string) (bool, error) {
	var member bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM space_effective_members m
		JOIN active_spaces s ON (s.tenant_id,s.id)=(m.tenant_id,m.space_id)
		WHERE (m.tenant_id,m.space_id,m.member_id)=($1,$2,$3))`, actor.TenantID(), spaceID, actor.MemberID()).Scan(&member)
	return member, err
}

func requireSpaceAccessRequestReviewer(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID string) error {
	allowed, err := isActiveSpaceAccessApprover(ctx, tx, actor.TenantID(), spaceID, actor.MemberID())
	if err != nil || allowed {
		return err
	}
	member, err := hasEffectiveSpaceAccess(ctx, tx, actor, spaceID)
	if err != nil {
		return err
	}
	if !member {
		return spaceAccessRequestUnavailable()
	}
	return forbidden("space_access_request_review_forbidden", "需要当前空间的访问申请审批权限")
}

func spaceAccessRequestUnavailable() error {
	return missing("space_access_request_unavailable", "空间访问申请不可用")
}

func staleSpaceAccessRequest() error {
	return conflict("stale_space_access_request", "待审批的访问申请已变更")
}

func appendSpaceAccessRequestEvent(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID, requestID, applicantName, eventType, status string,
	occurredAt time.Time,
) error {
	data := map[string]any{"status": status}
	return appendSpaceEvent(ctx, tx, actor, spaceID, eventType, eventResource{Type: "space_access_request", ID: requestID, Name: applicantName},
		occurredAt.UTC(), data, data)
}
