package model

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

type SpaceAuditQuery struct {
	Limit         int
	Cursor        string
	EventType     string
	ActorMemberID string
	From          *time.Time
	To            *time.Time
}

type SpaceAuditActor struct {
	Kind     string `json:"kind"`
	MemberID string `json:"memberId,omitempty"`
	Name     string `json:"name,omitempty"`
}

// SpaceAuditResource has the name that the resource had when the event happened.
type SpaceAuditResource struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Revision int64  `json:"revision,omitempty"`
}

type SpaceAuditEntry struct {
	ID         string              `json:"id"`
	Type       string              `json:"type"`
	OccurredAt time.Time           `json:"occurredAt"`
	Actor      SpaceAuditActor     `json:"actor"`
	Resource   *SpaceAuditResource `json:"resource,omitempty"`
}

type SpaceAuditPage struct {
	Items      []SpaceAuditEntry `json:"items"`
	NextCursor string            `json:"nextCursor,omitempty"`
}

type SpaceAuditDetail struct {
	SpaceAuditEntry
	Details map[string]any `json:"details"`
}

var spaceIdentifier = validate.ConfigIdentifierPattern

func NormalizeSpaceAuditQuery(query SpaceAuditQuery) (SpaceAuditQuery, error) {
	if query.Limit == 0 {
		query.Limit = 50
	}
	if query.Limit < 1 || query.Limit > 100 {
		return SpaceAuditQuery{}, errs.Invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	if (query.EventType != "" && !spaceIdentifier.MatchString(query.EventType)) ||
		(query.ActorMemberID != "" && !spaceIdentifier.MatchString(query.ActorMemberID)) {
		return SpaceAuditQuery{}, errs.Invalid("invalid_space_audit_filter", "请选择有效的事件类型和操作者标识")
	}
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		return SpaceAuditQuery{}, errs.Invalid("invalid_space_audit_time_range", "日志的开始时间须早于结束时间")
	}
	query.From, query.To = spaceAuditSQLTime(query.From), spaceAuditSQLTime(query.To)
	return query, nil
}

func spaceAuditSQLTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	// Both inclusive lower bounds and exclusive upper bounds compare against
	// the first point at or above the input on PostgreSQL's microsecond grid.
	bound := value.UTC().Truncate(time.Microsecond)
	if bound.Before(*value) {
		bound = bound.Add(time.Microsecond)
	}
	return &bound
}

func SpaceAuditCursorScope(tenantID, resourceID, memberID string, query SpaceAuditQuery) string {
	date := func(value *time.Time) string {
		if value == nil {
			return ""
		}
		return value.Format(time.RFC3339Nano)
	}
	parts := []string{"space_audit", tenantID, resourceID, memberID,
		query.EventType, query.ActorMemberID, date(query.From), date(query.To)}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}
