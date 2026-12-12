package definition

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/events"
	platformdb "ones.local/backend/internal/platform/db"
)

type (
	SpaceAuditQuery    = definitioncontract.SpaceAuditQuery
	SpaceAuditActor    = definitioncontract.SpaceAuditActor
	SpaceAuditResource = definitioncontract.SpaceAuditResource
	SpaceAuditEntry    = definitioncontract.SpaceAuditEntry
	SpaceAuditPage     = definitioncontract.SpaceAuditPage
	SpaceAuditDetail   = definitioncontract.SpaceAuditDetail
	eventResource      = definitioncontract.SpaceEventResource
)

type spaceAuditPosition struct {
	Scope string     `json:"scope"`
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
}

func (s *Service) SpaceAudit(ctx context.Context, actor Actor, spaceID string, query SpaceAuditQuery) (SpaceAuditPage, error) {
	if actor.IsApplication() {
		return SpaceAuditPage{}, applicationOperationForbidden()
	}
	query, err := definitioncontract.NormalizeSpaceAuditQuery(query)
	if err != nil {
		return SpaceAuditPage{}, err
	}
	scope := definitioncontract.SpaceAuditCursorScope(actor.TenantID(), spaceID, actor.MemberID(), query)
	position, err := decodeSpaceAuditPosition(query.Cursor, scope)
	if err != nil {
		return SpaceAuditPage{}, err
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (SpaceAuditPage, error) {
		if _, err := requireScopedSpaceAdmin(ctx, tx, actor, spaceID, "configuration_audit.read_space", false); err != nil {
			return SpaceAuditPage{}, err
		}
		rows, err := tx.QueryContext(ctx, spaceAuditListSQL,
			actor.TenantID(), spaceID, query.EventType, query.ActorMemberID, query.From,
			query.To, position.At, position.ID, query.Limit+1)
		if err != nil {
			return SpaceAuditPage{}, err
		}
		items, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (SpaceAuditEntry, error) {
			var entry SpaceAuditEntry
			err := scanSpaceAuditEntry(row, &entry)
			return entry, err
		})
		if err != nil {
			return SpaceAuditPage{}, err
		}

		page := SpaceAuditPage{Items: items}
		if len(items) > query.Limit {
			page.Items = items[:query.Limit]
			last := page.Items[query.Limit-1]
			raw, err := json.Marshal(spaceAuditPosition{Scope: scope, At: &last.OccurredAt, ID: last.ID})
			if err != nil {
				return SpaceAuditPage{}, err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		return page, nil
	})
}

func (s *Service) SpaceAuditEvent(ctx context.Context, actor Actor, spaceID, eventID string) (SpaceAuditDetail, error) {
	if actor.IsApplication() {
		return SpaceAuditDetail{}, applicationOperationForbidden()
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (SpaceAuditDetail, error) {
		if _, err := requireScopedSpaceAdmin(ctx, tx, actor, spaceID, "configuration_audit.read_space", false); err != nil {
			return SpaceAuditDetail{}, err
		}
		if !configIdentifier.MatchString(eventID) {
			return SpaceAuditDetail{}, spaceAuditEventMissing()
		}
		var detail SpaceAuditDetail
		var raw []byte
		row := tx.QueryRowContext(ctx, `SELECT `+spaceAuditColumns+`, event.details`+spaceAuditFrom+`
			WHERE (event.tenant_id,event.space_id,event.id)=($1,$2,$3)`, actor.TenantID(), spaceID, eventID)
		if err := scanSpaceAuditEntry(row, &detail.SpaceAuditEntry, &raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return SpaceAuditDetail{}, spaceAuditEventMissing()
			}
			return SpaceAuditDetail{}, err
		}
		details, err := definitioncontract.ProjectSpaceAuditDetails(detail.Type, raw)
		detail.Details = details
		return detail, err
	})
}

func spaceAuditEventMissing() error {
	return missing("space_audit_event_not_found", "空间操作日志不存在或无法访问")
}

func decodeSpaceAuditPosition(cursor, scope string) (spaceAuditPosition, error) {
	if cursor == "" {
		return spaceAuditPosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "空间操作日志的分页标识无效")
	if len(cursor) > 512 {
		return spaceAuditPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return spaceAuditPosition{}, invalidCursor
	}
	var position spaceAuditPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope || position.At == nil ||
		position.At.IsZero() || !configIdentifier.MatchString(position.ID) {
		return spaceAuditPosition{}, invalidCursor
	}
	return position, nil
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

const spaceAuditListSQL = `SELECT ` + spaceAuditColumns + spaceAuditFrom + `
	WHERE (event.tenant_id,event.space_id)=($1,$2)
		AND ($3::text='' OR event.event_type=$3)
		AND ($4::text='' OR (event.actor_member_id=$4 AND ` + spaceAuditActorLocal + `))
		AND ($5::timestamptz IS NULL OR event.occurred_at>=$5)
		AND ($6::timestamptz IS NULL OR event.occurred_at<$6)
		AND ($7::timestamptz IS NULL OR (event.occurred_at,event.id)<($7,$8))
	ORDER BY event.occurred_at DESC,event.id DESC LIMIT $9`

func scanSpaceAuditEntry(row platformdb.RowScanner, entry *SpaceAuditEntry, extra ...any) error {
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

func appendSpaceEvent(ctx context.Context, tx *sql.Tx, actor Actor, spaceID, eventType string, resource eventResource,
	occurredAt time.Time, data, auditDetails map[string]any) error {
	eventActor := definitioncontract.SpaceEventActor{Kind: "member", MemberID: actor.MemberID()}
	if actor.Kind() == authz.Installation || actor.Kind() == authz.Delegated {
		eventActor = definitioncontract.SpaceEventActor{Kind: "application", ApplicationID: actor.ApplicationID(), InstallationID: actor.InstallationID()}
	}
	return AppendSpaceEventTx(ctx, tx, definitioncontract.SpaceEvent{
		TenantID: actor.TenantID(), SpaceID: spaceID, Type: eventType, RequestID: actor.RequestID,
		Actor: eventActor, Resource: resource, OccurredAt: occurredAt, Data: data, AuditDetails: auditDetails,
	})
}

// AppendSpaceEventTx appends the space audit and outbox rows atomically in the
// caller's transaction. The caller has already authorized the space mutation.
func AppendSpaceEventTx(ctx context.Context, tx *sql.Tx, input definitioncontract.SpaceEvent) error {
	event := struct {
		EventID       string                                `json:"event_id"`
		Type          string                                `json:"type"`
		SchemaVersion int                                   `json:"schema_version"`
		OccurredAt    time.Time                             `json:"occurred_at"`
		TenantID      string                                `json:"tenant_id"`
		SpaceID       string                                `json:"space_id"`
		Actor         definitioncontract.SpaceEventActor    `json:"actor"`
		Resource      definitioncontract.SpaceEventResource `json:"resource"`
		Data          map[string]any                        `json:"data"`
	}{
		EventID: uuid.NewString(), Type: input.Type, SchemaVersion: 1, OccurredAt: input.OccurredAt,
		TenantID: input.TenantID, SpaceID: input.SpaceID, Actor: input.Actor, Resource: input.Resource, Data: input.Data,
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	details, err := json.Marshal(input.AuditDetails)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_audit_events
		(id, tenant_id, space_id, actor_member_id, request_id, event_type, details, occurred_at, resource_type, resource_id, resource_revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''), NULLIF($10, ''), NULLIF($11::bigint, 0))`,
		event.EventID, input.TenantID, input.SpaceID, input.Actor.MemberID, input.RequestID, input.Type, string(details), input.OccurredAt,
		input.Resource.Type, input.Resource.ID, input.Resource.Revision); err != nil {
		return err
	}
	return events.AppendSpaceEventOutbox(ctx, tx, events.SpaceOutboxEntry{
		EventID: event.EventID, TenantID: input.TenantID, SpaceID: input.SpaceID, EventType: input.Type,
		SchemaVersion: event.SchemaVersion, Payload: payload, OccurredAt: input.OccurredAt,
	})
}
