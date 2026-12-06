package store

import (
	"context"
	"database/sql"
	"time"
)

type SpaceAccessRequest struct {
	ID                string     `json:"id"`
	ApplicantMemberID string     `json:"applicantMemberId"`
	Reason            string     `json:"reason"`
	Status            string     `json:"status"`
	ReplacesRequestID string     `json:"replacesRequestId,omitempty"`
	DecidedByMemberID string     `json:"decidedByMemberId,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	DecidedAt         *time.Time `json:"decidedAt,omitempty"`
}

type SubmitSpaceAccessRequestInput struct {
	Reason            string `json:"reason"`
	ReplacesRequestID string `json:"replacesRequestId,omitempty"`
}

type DecideSpaceAccessRequestInput struct {
	Decision string `json:"decision"`
}

const (
	spaceAccessRequestPending    = "pending"
	spaceAccessRequestApproved   = "approved"
	spaceAccessRequestRejected   = "rejected"
	spaceAccessRequestSuperseded = "superseded"
)

const spaceAccessRequestColumns = `id, applicant_member_id, reason, status, COALESCE(replaces_request_id,''),
	COALESCE(decided_by_member_id,''), created_at, decided_at`

func scanSpaceAccessRequest(row scanner) (SpaceAccessRequest, error) {
	var result SpaceAccessRequest
	var decidedAt sql.NullTime
	err := row.Scan(&result.ID, &result.ApplicantMemberID, &result.Reason, &result.Status, &result.ReplacesRequestID,
		&result.DecidedByMemberID, &result.CreatedAt, &decidedAt)
	if err == nil {
		result.CreatedAt = result.CreatedAt.UTC()
		if decidedAt.Valid {
			when := decidedAt.Time.UTC()
			result.DecidedAt = &when
		}
	}
	return result, err
}

func hasEffectiveSpaceAccess(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string) (bool, error) {
	var member bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM space_effective_members m
		JOIN active_spaces s ON (s.tenant_id,s.id)=(m.tenant_id,m.space_id)
		WHERE (m.tenant_id,m.space_id,m.member_id)=($1,$2,$3))`, actor.TenantID, spaceID, actor.MemberID).Scan(&member)
	return member, err
}

func requireSpaceAccessRequestReviewer(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string) error {
	allowed, err := isActiveSpaceAccessApprover(ctx, tx, actor.TenantID, spaceID, actor.MemberID)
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
	return &Error{Code: "space_access_request_review_forbidden", Message: "需要当前空间的访问申请审批权限", Status: 403}
}

func spaceAccessRequestUnavailable() error {
	return missing("space_access_request_unavailable", "空间访问申请不可用")
}
