package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"strings"
)

type SpaceAccessRequestQuery struct {
	View   string
	Status string
	Limit  int
	Cursor string
}

type SpaceAccessRequestPage struct {
	Items      []SpaceAccessRequest `json:"items"`
	NextCursor string               `json:"nextCursor,omitempty"`
}

func (s *Store) SpaceAccessRequests(ctx context.Context, actor Principal, spaceID string,
	query SpaceAccessRequestQuery,
) (SpaceAccessRequestPage, error) {
	if actor.IsApplication() {
		return SpaceAccessRequestPage{}, applicationOperationForbidden()
	}
	query, err := normalizeSpaceAccessRequestQuery(query)
	if err != nil {
		return SpaceAccessRequestPage{}, err
	}
	scope := spaceAccessRequestCursorScope(actor, spaceID, query)
	position, err := decodeRecordHistoryPosition(query.Cursor, scope)
	if err != nil {
		return SpaceAccessRequestPage{}, invalid("invalid_cursor", "空间访问申请的分页标识无效")
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceAccessRequestPage{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return SpaceAccessRequestPage{}, err
	}
	var applicant any
	if query.View == "review" {
		if err := requireSpaceAccessRequestReviewer(ctx, tx, actor, spaceID); err != nil {
			return SpaceAccessRequestPage{}, err
		}
	} else {
		applicant = actor.MemberID
		if err := requireSpaceAccessRequestHistory(ctx, tx, actor, spaceID); err != nil {
			return SpaceAccessRequestPage{}, err
		}
	}
	items, err := queryRows(ctx, tx, scanSpaceAccessRequest, `SELECT `+spaceAccessRequestColumns+`
		FROM space_access_requests WHERE (tenant_id,space_id)=($1,$2)
			AND ($3::text IS NULL OR applicant_member_id=$3)
			AND ($4::text='' OR status=$4)
			AND ($5::timestamptz IS NULL OR (created_at,id)<($5,$6))
		ORDER BY created_at DESC,id DESC LIMIT $7`, actor.TenantID, spaceID, applicant, query.Status,
		position.At, position.ID, query.Limit+1)
	if err != nil {
		return SpaceAccessRequestPage{}, err
	}

	page := SpaceAccessRequestPage{Items: items}
	if len(items) > query.Limit {
		page.Items = items[:query.Limit]
		last := page.Items[query.Limit-1]
		raw, err := json.Marshal(recordHistoryPosition{Scope: scope, At: &last.CreatedAt, ID: last.ID})
		if err != nil {
			return SpaceAccessRequestPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return page, tx.Commit()
}

func normalizeSpaceAccessRequestQuery(query SpaceAccessRequestQuery) (SpaceAccessRequestQuery, error) {
	limit, err := recordPageLimit(query.Limit)
	if err != nil {
		return SpaceAccessRequestQuery{}, err
	}
	query.Limit = limit
	if query.View == "" {
		query.View = "mine"
	}
	if query.View != "mine" && query.View != "review" {
		return SpaceAccessRequestQuery{}, invalid("invalid_space_access_request_filter", "请选择我的申请或待审批视图")
	}
	switch query.Status {
	case "":
		if query.View == "review" {
			query.Status = spaceAccessRequestPending
		}
	case spaceAccessRequestPending, spaceAccessRequestApproved, spaceAccessRequestRejected, spaceAccessRequestSuperseded:
	default:
		return SpaceAccessRequestQuery{}, invalid("invalid_space_access_request_filter", "请选择有效的空间访问申请状态")
	}
	return query, nil
}

func spaceAccessRequestCursorScope(actor Principal, spaceID string, query SpaceAccessRequestQuery) string {
	parts := []string{"space_access_requests", actor.TenantID, spaceID, actor.MemberID, query.View, query.Status}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func requireSpaceAccessRequestHistory(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string) error {
	// Applicants retain access to their own requests when enrollment closes.
	// Other outsiders can only discover the target when it accepts requests.
	var visible bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM active_spaces WHERE (tenant_id,id)=($1,$2))
		AND (EXISTS (SELECT 1 FROM space_access_requests WHERE (tenant_id,space_id,applicant_member_id)=($1,$2,$3))
			OR EXISTS (SELECT 1 FROM space_effective_members WHERE (tenant_id,space_id,member_id)=($1,$2,$3)))`,
		actor.TenantID, spaceID, actor.MemberID).Scan(&visible)
	if err != nil || visible {
		return err
	}
	approvers, err := loadActiveSpaceAccessApprovers(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return err
	}
	if len(approvers) == 0 {
		return spaceAccessRequestUnavailable()
	}
	return nil
}
