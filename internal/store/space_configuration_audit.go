package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

type SpaceConfigurationAuditQuery struct {
	Limit         int
	Cursor        string
	EventType     string
	ActorMemberID string
	From          *time.Time
	To            *time.Time
}

type SpaceConfigurationAuditActor struct {
	Kind     string `json:"kind"`
	MemberID string `json:"memberId,omitempty"`
	Name     string `json:"name,omitempty"`
}

type SpaceConfigurationAuditResource struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Revision int64  `json:"revision,omitempty"`
}

type SpaceConfigurationAuditEntry struct {
	ID              string                           `json:"id"`
	Type            string                           `json:"type"`
	OccurredAt      time.Time                        `json:"occurredAt"`
	Actor           SpaceConfigurationAuditActor     `json:"actor"`
	ReleaseRevision int64                            `json:"releaseRevision,omitempty"`
	Resource        *SpaceConfigurationAuditResource `json:"resource,omitempty"`
}

type SpaceConfigurationAuditPage struct {
	Items      []SpaceConfigurationAuditEntry `json:"items"`
	NextCursor string                         `json:"nextCursor,omitempty"`
}

type SpaceConfigurationAuditDetail struct {
	SpaceConfigurationAuditEntry
	Details map[string]any `json:"details"`
}

func (s *Store) SpaceConfigurationAudit(ctx context.Context, actor Principal, spaceID string,
	query SpaceConfigurationAuditQuery,
) (SpaceConfigurationAuditPage, error) {
	if actor.IsApplication() {
		return SpaceConfigurationAuditPage{}, applicationOperationForbidden()
	}
	query, err := normalizeSpaceConfigurationAuditQuery(query)
	if err != nil {
		return SpaceConfigurationAuditPage{}, err
	}
	scope := spaceConfigurationAuditCursorScope(actor, spaceID, query)
	position, err := decodeRecordHistoryPosition(query.Cursor, scope)
	if err != nil {
		return SpaceConfigurationAuditPage{}, invalid("invalid_cursor", "空间配置操作日志的分页标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceConfigurationAuditPage{}, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return SpaceConfigurationAuditPage{}, err
	}
	sqlQuery, args := spaceConfigurationAuditListSQL(actor.TenantID, spaceID, query, position)
	items, err := queryRows(ctx, tx, func(row scanner) (SpaceConfigurationAuditEntry, error) {
		var entry SpaceConfigurationAuditEntry
		err := scanSpaceConfigurationAuditEntry(row, &entry)
		return entry, err
	}, sqlQuery, args...)
	if err != nil {
		return SpaceConfigurationAuditPage{}, err
	}
	page := SpaceConfigurationAuditPage{Items: items}
	if len(items) > query.Limit {
		page.Items = items[:query.Limit]
		last := page.Items[query.Limit-1]
		raw, err := json.Marshal(recordHistoryPosition{Scope: scope, At: &last.OccurredAt, ID: last.ID})
		if err != nil {
			return SpaceConfigurationAuditPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return page, tx.Commit()
}

func (s *Store) SpaceConfigurationAuditEvent(ctx context.Context, actor Principal, spaceID, eventID string) (SpaceConfigurationAuditDetail, error) {
	if actor.IsApplication() {
		return SpaceConfigurationAuditDetail{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceConfigurationAuditDetail{}, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return SpaceConfigurationAuditDetail{}, err
	}
	if !configIdentifier.MatchString(eventID) {
		return SpaceConfigurationAuditDetail{}, spaceConfigurationAuditEventMissing()
	}
	var detail SpaceConfigurationAuditDetail
	var raw []byte
	row := tx.QueryRowContext(ctx, `SELECT `+spaceConfigurationAuditColumns+`, event.details`+spaceConfigurationAuditFrom+`
		WHERE (event.tenant_id,event.space_id,event.id)=($1,$2,$3)`, actor.TenantID, spaceID, eventID)
	if err := scanSpaceConfigurationAuditEntry(row, &detail.SpaceConfigurationAuditEntry, &raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SpaceConfigurationAuditDetail{}, spaceConfigurationAuditEventMissing()
		}
		return SpaceConfigurationAuditDetail{}, err
	}
	detail.Details, err = projectSpaceConfigurationAuditDetails(detail.Type, raw)
	if err != nil {
		return SpaceConfigurationAuditDetail{}, err
	}
	return detail, tx.Commit()
}

func spaceConfigurationAuditEventMissing() error {
	return missing("space_configuration_audit_event_not_found", "空间配置操作日志不存在或无法访问")
}

func normalizeSpaceConfigurationAuditQuery(query SpaceConfigurationAuditQuery) (SpaceConfigurationAuditQuery, error) {
	limit, err := recordPageLimit(query.Limit)
	if err != nil {
		return SpaceConfigurationAuditQuery{}, err
	}
	if (query.EventType != "" && !configIdentifier.MatchString(query.EventType)) ||
		(query.ActorMemberID != "" && !configIdentifier.MatchString(query.ActorMemberID)) {
		return SpaceConfigurationAuditQuery{}, invalid("invalid_space_configuration_audit_filter", "请选择有效的事件类型和操作者标识")
	}
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		return SpaceConfigurationAuditQuery{}, invalid("invalid_space_configuration_audit_time_range", "日志的开始时间须早于结束时间")
	}
	query.Limit = limit
	query.From, query.To = spaceAuditSQLTime(query.From), spaceAuditSQLTime(query.To)
	return query, nil
}

func spaceAuditSQLTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	// Rows are on PostgreSQL's microsecond grid. Both >= from and < to are
	// equivalent against the first stored timestamp at or above the input.
	bound := value.UTC().Truncate(time.Microsecond)
	if bound.Before(*value) {
		bound = bound.Add(time.Microsecond)
	}
	return &bound
}

func spaceConfigurationAuditCursorScope(actor Principal, spaceID string, query SpaceConfigurationAuditQuery) string {
	date := func(value *time.Time) string {
		if value == nil {
			return ""
		}
		return value.Format(time.RFC3339Nano)
	}
	parts := []string{"space_configuration_audit", actor.TenantID, spaceID, actor.MemberID,
		query.EventType, query.ActorMemberID, date(query.From), date(query.To)}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

const spaceConfigurationAuditActorLocal = `space_config_audit_actor_is_local(event.event_type,event.space_id,event.details)`

const spaceConfigurationAuditColumns = `event.id,event.event_type,event.occurred_at,
	CASE WHEN NOT ` + spaceConfigurationAuditActorLocal + ` THEN 'cross_space'
		WHEN event.actor_member_id IS NOT NULL THEN 'member' ELSE 'system' END,
	COALESCE(member.id,''),COALESCE(member.name,actor_user.nickname, actor_user.name,''),COALESCE(event.release_revision,0),
	COALESCE(event.resource_type,''),COALESCE(event.resource_id,''),COALESCE(event.resource_revision,0)`

const spaceConfigurationAuditFrom = ` FROM space_config_audit_events event
	LEFT JOIN tenant_members member ON (member.tenant_id,member.id)=(event.tenant_id,event.actor_member_id)
		AND ` + spaceConfigurationAuditActorLocal + `
	LEFT JOIN users actor_user ON actor_user.id=member.user_id`

func spaceConfigurationAuditListSQL(tenantID, spaceID string, query SpaceConfigurationAuditQuery, position recordHistoryPosition) (string, []any) {
	var statement strings.Builder
	statement.WriteString(`SELECT ` + spaceConfigurationAuditColumns + spaceConfigurationAuditFrom + `
		WHERE (event.tenant_id,event.space_id)=($1,$2)`)
	args := []any{tenantID, spaceID}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if query.EventType != "" {
		statement.WriteString(` AND event.event_type=` + bind(query.EventType))
	}
	if query.ActorMemberID != "" {
		statement.WriteString(` AND event.actor_member_id=` + bind(query.ActorMemberID) + ` AND ` + spaceConfigurationAuditActorLocal)
	}
	if query.From != nil {
		statement.WriteString(` AND event.occurred_at>=` + bind(*query.From))
	}
	if query.To != nil {
		statement.WriteString(` AND event.occurred_at<` + bind(*query.To))
	}
	if position.At != nil {
		statement.WriteString(` AND (event.occurred_at,event.id)<(` + bind(*position.At) + `,` + bind(position.ID) + `)`)
	}
	statement.WriteString(` ORDER BY event.occurred_at DESC,event.id DESC LIMIT ` + bind(query.Limit+1))
	return statement.String(), args
}

func scanSpaceConfigurationAuditEntry(row scanner, entry *SpaceConfigurationAuditEntry, extra ...any) error {
	var resource SpaceConfigurationAuditResource
	fields := []any{&entry.ID, &entry.Type, &entry.OccurredAt, &entry.Actor.Kind, &entry.Actor.MemberID, &entry.Actor.Name,
		&entry.ReleaseRevision, &resource.Type, &resource.ID, &resource.Revision}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return err
	}
	if resource.Type != "" {
		entry.Resource = &resource
	}
	entry.OccurredAt = entry.OccurredAt.UTC()
	return nil
}
