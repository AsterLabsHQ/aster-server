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

	"github.com/google/uuid"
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

type SpaceAuditResource struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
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

func (s *Store) SpaceAudit(ctx context.Context, actor Principal, spaceID string,
	query SpaceAuditQuery,
) (SpaceAuditPage, error) {
	if actor.IsApplication() {
		return SpaceAuditPage{}, applicationOperationForbidden()
	}
	query, err := normalizeSpaceAuditQuery(query)
	if err != nil {
		return SpaceAuditPage{}, err
	}
	scope := spaceAuditCursorScope(actor, spaceID, query)
	position, err := decodeRecordHistoryPosition(query.Cursor, scope)
	if err != nil {
		return SpaceAuditPage{}, invalid("invalid_cursor", "空间操作日志的分页标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceAuditPage{}, err
	}
	defer tx.Rollback()
	if _, err := requireScopedSpaceAdmin(ctx, tx, actor, spaceID, "configuration_audit.read_space", false); err != nil {
		return SpaceAuditPage{}, err
	}
	sqlQuery, args := spaceAuditListSQL(actor.TenantID, spaceID, query, position)
	items, err := queryRows(ctx, tx, func(row scanner) (SpaceAuditEntry, error) {
		var entry SpaceAuditEntry
		err := scanSpaceAuditEntry(row, &entry)
		return entry, err
	}, sqlQuery, args...)
	if err != nil {
		return SpaceAuditPage{}, err
	}
	page := SpaceAuditPage{Items: items}
	if len(items) > query.Limit {
		page.Items = items[:query.Limit]
		last := page.Items[query.Limit-1]
		raw, err := json.Marshal(recordHistoryPosition{Scope: scope, At: &last.OccurredAt, ID: last.ID})
		if err != nil {
			return SpaceAuditPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return page, tx.Commit()
}

func (s *Store) SpaceAuditEvent(ctx context.Context, actor Principal, spaceID, eventID string) (SpaceAuditDetail, error) {
	if actor.IsApplication() {
		return SpaceAuditDetail{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceAuditDetail{}, err
	}
	defer tx.Rollback()
	if _, err := requireScopedSpaceAdmin(ctx, tx, actor, spaceID, "configuration_audit.read_space", false); err != nil {
		return SpaceAuditDetail{}, err
	}
	if !configIdentifier.MatchString(eventID) {
		return SpaceAuditDetail{}, spaceAuditEventMissing()
	}
	var detail SpaceAuditDetail
	var raw []byte
	row := tx.QueryRowContext(ctx, `SELECT `+spaceAuditColumns+`, event.details`+spaceAuditFrom+`
		WHERE (event.tenant_id,event.space_id,event.id)=($1,$2,$3)`, actor.TenantID, spaceID, eventID)
	if err := scanSpaceAuditEntry(row, &detail.SpaceAuditEntry, &raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SpaceAuditDetail{}, spaceAuditEventMissing()
		}
		return SpaceAuditDetail{}, err
	}
	detail.Details, err = projectSpaceAuditDetails(detail.Type, raw)
	if err != nil {
		return SpaceAuditDetail{}, err
	}
	return detail, tx.Commit()
}

func spaceAuditEventMissing() error {
	return missing("space_audit_event_not_found", "空间操作日志不存在或无法访问")
}

func normalizeSpaceAuditQuery(query SpaceAuditQuery) (SpaceAuditQuery, error) {
	limit, err := recordPageLimit(query.Limit)
	if err != nil {
		return SpaceAuditQuery{}, err
	}
	if (query.EventType != "" && !configIdentifier.MatchString(query.EventType)) ||
		(query.ActorMemberID != "" && !configIdentifier.MatchString(query.ActorMemberID)) {
		return SpaceAuditQuery{}, invalid("invalid_space_audit_filter", "请选择有效的事件类型和操作者标识")
	}
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		return SpaceAuditQuery{}, invalid("invalid_space_audit_time_range", "日志的开始时间须早于结束时间")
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

func spaceAuditCursorScope(actor Principal, spaceID string, query SpaceAuditQuery) string {
	date := func(value *time.Time) string {
		if value == nil {
			return ""
		}
		return value.Format(time.RFC3339Nano)
	}
	parts := []string{"space_audit", actor.TenantID, spaceID, actor.MemberID,
		query.EventType, query.ActorMemberID, date(query.From), date(query.To)}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

const spaceAuditActorLocal = `space_audit_actor_is_local(event.details)`

const spaceAuditColumns = `event.id,event.event_type,event.occurred_at,
	CASE WHEN NOT ` + spaceAuditActorLocal + ` THEN 'cross_space'
		WHEN event.actor_member_id IS NOT NULL THEN 'member' ELSE 'system' END,
	COALESCE(member.id,''),COALESCE(member.name,actor_user.nickname, actor_user.name,''),
	COALESCE(event.resource_type,''),COALESCE(event.resource_id,''),COALESCE(event.resource_revision,0)`

const spaceAuditFrom = ` FROM space_audit_events event
	LEFT JOIN tenant_members member ON (member.tenant_id,member.id)=(event.tenant_id,event.actor_member_id)
		AND ` + spaceAuditActorLocal + `
	LEFT JOIN users actor_user ON actor_user.id=member.user_id`

func spaceAuditListSQL(tenantID, spaceID string, query SpaceAuditQuery, position recordHistoryPosition) (string, []any) {
	var statement strings.Builder
	statement.WriteString(`SELECT ` + spaceAuditColumns + spaceAuditFrom + `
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
		statement.WriteString(` AND event.actor_member_id=` + bind(query.ActorMemberID) + ` AND ` + spaceAuditActorLocal)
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

func scanSpaceAuditEntry(row scanner, entry *SpaceAuditEntry, extra ...any) error {
	var resource SpaceAuditResource
	fields := []any{&entry.ID, &entry.Type, &entry.OccurredAt, &entry.Actor.Kind, &entry.Actor.MemberID, &entry.Actor.Name,
		&resource.Type, &resource.ID, &resource.Revision}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return err
	}
	if resource.Type != "" {
		entry.Resource = &resource
	}
	entry.OccurredAt = entry.OccurredAt.UTC()
	return nil
}

// appendSpaceEvent records a space administration event in the space audit log and publishes it.
func appendSpaceEvent(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, eventType string, resource eventResource,
	occurredAt time.Time, data, auditDetails map[string]any) error {
	event := struct {
		EventID       string         `json:"event_id"`
		Type          string         `json:"type"`
		SchemaVersion int            `json:"schema_version"`
		OccurredAt    time.Time      `json:"occurred_at"`
		TenantID      string         `json:"tenant_id"`
		SpaceID       string         `json:"space_id"`
		Actor         eventActor     `json:"actor"`
		Resource      eventResource  `json:"resource"`
		Data          map[string]any `json:"data"`
	}{
		EventID: uuid.NewString(), Type: eventType, SchemaVersion: 1, OccurredAt: occurredAt,
		TenantID: actor.TenantID, SpaceID: spaceID, Actor: principalEventActor(actor),
		Resource: resource, Data: data,
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	details, err := json.Marshal(auditDetails)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_audit_events
		(id, tenant_id, space_id, actor_member_id, request_id, event_type, details, occurred_at, resource_type, resource_id, resource_revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''), NULLIF($10, ''), NULLIF($11::bigint, 0))`,
		event.EventID, actor.TenantID, spaceID, actor.MemberID, actor.RequestID, eventType, string(details), event.OccurredAt,
		resource.Type, resource.ID, resource.Revision); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO space_event_outbox
		(event_id, tenant_id, space_id, event_type, schema_version, payload, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, event.EventID, actor.TenantID, spaceID, eventType, event.SchemaVersion, string(payload), event.OccurredAt)
	return err
}
