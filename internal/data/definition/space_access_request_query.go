package definition

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (s *Service) SpaceAccessRequests(ctx context.Context, actor definitionbiz.Actor, spaceID string,
	query definitionbiz.SpaceAccessRequestQuery,
) (definitionbiz.SpaceAccessRequestPage, error) {
	if actor.Kind() != authz.Member {
		return definitionbiz.SpaceAccessRequestPage{}, applicationOperationForbidden()
	}
	query, err := normalizeSpaceAccessRequestQuery(query)
	if err != nil {
		return definitionbiz.SpaceAccessRequestPage{}, err
	}
	scope := spaceAccessRequestCursorScope(actor, spaceID, query)
	position, err := decodeSpaceAccessRequestPosition(query.Cursor, scope)
	if err != nil {
		return definitionbiz.SpaceAccessRequestPage{}, err
	}

	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceAccessRequestPage, error) {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.SpaceAccessRequestPage{}, err
		}
		var applicant any
		if query.View == "review" {
			if err := requireSpaceAccessRequestReviewer(ctx, tx, actor, spaceID); err != nil {
				return definitionbiz.SpaceAccessRequestPage{}, err
			}
		} else {
			applicant = actor.MemberID()
			if err := requireSpaceAccessRequestHistory(ctx, tx, actor, spaceID); err != nil {
				return definitionbiz.SpaceAccessRequestPage{}, err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceAccessRequestColumns+`
			FROM space_access_requests WHERE (tenant_id,space_id)=($1,$2)
				AND ($3::text IS NULL OR applicant_member_id=$3)
				AND ($4::text='' OR status=$4)
				AND ($5::timestamptz IS NULL OR (created_at,id)<($5,$6))
			ORDER BY created_at DESC,id DESC LIMIT $7`, actor.TenantID(), spaceID, applicant, query.Status,
			position.At, position.ID, query.Limit+1)
		items, err := querySpaceRows(rows, err, scanSpaceAccessRequest)
		if err != nil {
			return definitionbiz.SpaceAccessRequestPage{}, err
		}

		page := definitionbiz.SpaceAccessRequestPage{Items: items}
		if len(items) > query.Limit {
			page.Items = items[:query.Limit]
			last := page.Items[query.Limit-1]
			raw, err := json.Marshal(spaceAccessRequestPosition{Scope: scope, At: &last.CreatedAt, ID: last.ID})
			if err != nil {
				return definitionbiz.SpaceAccessRequestPage{}, err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		return page, nil
	})
}

func normalizeSpaceAccessRequestQuery(query definitionbiz.SpaceAccessRequestQuery) (definitionbiz.SpaceAccessRequestQuery, error) {
	if query.Limit == 0 {
		query.Limit = 50
	}
	if query.Limit < 1 || query.Limit > 100 {
		return definitionbiz.SpaceAccessRequestQuery{}, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	if query.View == "" {
		query.View = "mine"
	}
	if query.View != "mine" && query.View != "review" {
		return definitionbiz.SpaceAccessRequestQuery{}, invalid("invalid_space_access_request_filter", "请选择我的申请或待审批视图")
	}
	switch query.Status {
	case "":
		if query.View == "review" {
			query.Status = spaceAccessRequestPending
		}
	case spaceAccessRequestPending, spaceAccessRequestApproved, spaceAccessRequestRejected, spaceAccessRequestSuperseded:
	default:
		return definitionbiz.SpaceAccessRequestQuery{}, invalid("invalid_space_access_request_filter", "请选择有效的空间访问申请状态")
	}
	return query, nil
}

type spaceAccessRequestPosition struct {
	Scope string     `json:"scope"`
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
}

func decodeSpaceAccessRequestPosition(cursor, scope string) (spaceAccessRequestPosition, error) {
	if cursor == "" {
		return spaceAccessRequestPosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "空间访问申请的分页标识无效")
	if len(cursor) > 512 {
		return spaceAccessRequestPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return spaceAccessRequestPosition{}, invalidCursor
	}
	var position spaceAccessRequestPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope ||
		position.At == nil || position.At.IsZero() || !configIdentifier.MatchString(position.ID) {
		return spaceAccessRequestPosition{}, invalidCursor
	}
	return position, nil
}

func spaceAccessRequestCursorScope(actor definitionbiz.Actor, spaceID string, query definitionbiz.SpaceAccessRequestQuery) string {
	parts := []string{"space_access_requests", actor.TenantID(), spaceID, actor.MemberID(), query.View, query.Status}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func requireSpaceAccessRequestHistory(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID string) error {
	// Applicants retain access to their own requests when enrollment closes.
	// Other outsiders can only discover the target when it accepts requests.
	var visible bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM active_spaces WHERE (tenant_id,id)=($1,$2))
		AND (EXISTS (SELECT 1 FROM space_access_requests WHERE (tenant_id,space_id,applicant_member_id)=($1,$2,$3))
			OR EXISTS (SELECT 1 FROM space_effective_members WHERE (tenant_id,space_id,member_id)=($1,$2,$3)))`,
		actor.TenantID(), spaceID, actor.MemberID()).Scan(&visible)
	if err != nil || visible {
		return err
	}
	approvers, err := loadActiveSpaceAccessApprovers(ctx, tx, actor.TenantID(), spaceID)
	if err != nil {
		return err
	}
	if len(approvers) == 0 {
		return spaceAccessRequestUnavailable()
	}
	return nil
}
