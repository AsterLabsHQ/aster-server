package openplatform

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/eventkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

type EventFeedQuery struct {
	Cursor string
	Limit  int
}

type EventFeedPage struct {
	Items      []SubscriptionEvent `json:"items"`
	NextCursor string              `json:"nextCursor"`
	HasMore    bool                `json:"hasMore"`
}

type EventCheckpoint struct {
	Cursor string `json:"cursor"`
}

const (
	crossSpaceLinkEventTypesSQL        = eventkit.CrossSpaceLinkEventTypesSQL
	subscriptionOutboxPayloadPrefixSQL = `CASE WHEN o.customer_visible THEN subscription_customer_event(
        o.tenant_id, o.project_id, o.event_type, ` + eventkit.CustomerOutboxSnapshotSQL + `, `
	feedSubscriptionOutboxPayloadSQL    = subscriptionOutboxPayloadPrefixSQL + `$5) END`
	webhookSubscriptionOutboxPayloadSQL = subscriptionOutboxPayloadPrefixSQL + `s.installation_id) END`
	projectRelayOutboxSQL               = `event_relay_queue q JOIN event_outbox o
		ON (o.tenant_id, o.project_id, o.event_id) = (q.tenant_id, q.scope_id, q.event_id)`
)

func projectScopedSubscriptionEvent(payload []byte, tenantID, projectID, id, eventType string) (SubscriptionEvent, error) {
	return eventkit.ProjectScopedSubscriptionEvent(payload, tenantID, projectID, id, eventType)
}

func projectCustomerSubscriptionEvent(payload []byte, tenantID, projectID, id, eventType string) (SubscriptionEvent, error) {
	return eventkit.ProjectCustomerSubscriptionEvent(payload, tenantID, projectID, id, eventType)
}

// A member inspecting a subscription must not inherit its installation's access
// to the other project.
const crossSpaceFeedMemberAccessSQL = `o.event_type NOT IN ` + crossSpaceLinkEventTypesSQL + ` OR $6::boolean OR EXISTS (
	SELECT 1 FROM project_members source_member JOIN project_members target_member
	ON (target_member.tenant_id, target_member.member_id) = (source_member.tenant_id, source_member.member_id)
	WHERE (source_member.tenant_id, source_member.member_id, source_member.project_id) =
		(o.tenant_id, $7, o.customer_payload #>> '{data,sourceProjectId}')
	AND target_member.project_id = o.customer_payload #>> '{data,targetProjectId}')`

func lockSubscriptionStart(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (position, sequence int64, err error) {
	sequence, err = eventkit.LockProjectStream(ctx, tx, tenantID, projectID)
	if err != nil || sequence == 0 {
		return 0, sequence, err
	}
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT outbox_position FROM event_relay_queue
		WHERE (tenant_id, scope_kind, scope_id, stream_sequence) = ($1, 'project', $2, $3)), 0)`,
		tenantID, projectID, sequence).Scan(&position)
	return position, sequence, err
}

func eventCursorHistoryChanged() error {
	return errs.New(410, "event_cursor_history_changed", "事件游标对应的历史已不存在，请获取新的检查点并核对项目数据")
}

// Upgrade only authenticated v4 cursors. A surviving delivered event remains
// a precise anchor even when a legacy checkpoint's raw floor was pruned.
func upgradeEventFeedCursor(ctx context.Context, tx *sql.Tx, row eventSubscriptionRow, legacy eventFeedCursor) (eventFeedCursor, error) {
	cursor := row.startFeedCursor()
	if legacy.Floor != row.StartPosition {
		err := tx.QueryRowContext(ctx, `SELECT stream_sequence FROM event_relay_queue
			WHERE (tenant_id, scope_kind, scope_id, outbox_position) = ($1, 'project', $2, $3)`,
			row.TenantID, row.ProjectID, legacy.Floor).Scan(&cursor.Floor)
		if errors.Is(err, sql.ErrNoRows) {
			if legacy.Delivered.Position == 0 {
				return eventFeedCursor{}, eventCursorHistoryChanged()
			}
		} else if err != nil {
			return eventFeedCursor{}, err
		}
	}
	if legacy.Delivered.Position != 0 {
		cursor.Delivered.EventID = legacy.Delivered.EventID
		err := tx.QueryRowContext(ctx, `SELECT q.stream_sequence FROM `+projectRelayOutboxSQL+`
			WHERE (q.tenant_id, q.scope_kind, q.scope_id, o.position, o.event_id) = ($1, 'project', $2, $3, $4)`,
			row.TenantID, row.ProjectID, legacy.Delivered.Position, legacy.Delivered.EventID).Scan(&cursor.Delivered.Position)
		if errors.Is(err, sql.ErrNoRows) {
			return eventFeedCursor{}, eventCursorHistoryChanged()
		}
		if err != nil {
			return eventFeedCursor{}, err
		}
	}
	if !cursor.valid(row.StartSequence) {
		return eventFeedCursor{}, eventCursorHistoryChanged()
	}
	return cursor, nil
}

func verifyDeliveredEvent(ctx context.Context, tx *sql.Tx, row eventSubscriptionRow, anchor eventCursorAnchor) error {
	if anchor.Position == 0 {
		return nil
	}
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+projectRelayOutboxSQL+`
		WHERE (q.tenant_id, q.scope_kind, q.scope_id, q.stream_sequence, o.event_id) = ($1, 'project', $2, $3, $4))`,
		row.TenantID, row.ProjectID, anchor.Position, anchor.EventID).Scan(&exists)
	if err == nil && !exists {
		return eventCursorHistoryChanged()
	}
	return err
}

func (s *Service) EventSubscriptionCheckpoint(ctx context.Context, actor EventActor, subscriptionID string) (EventCheckpoint, error) {
	var checkpoint EventCheckpoint
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		row, err := eventSubscriptionAccess(ctx, tx, actor, subscriptionID, eventFeedReadPermission, true)
		if err != nil {
			return err
		}
		if err := requireActiveEventSubscription(row); err != nil {
			return err
		}
		var tail int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT last_sequence FROM event_relay_streams
			WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2)), 0)`, row.TenantID, row.ProjectID).Scan(&tail); err != nil {
			return err
		}
		state := eventFeedCursor{Floor: max(tail, row.StartSequence)}
		cursor, err := encodeEventCursor(row, state, eventFeedReader(actor))
		if err != nil {
			return err
		}
		checkpoint = EventCheckpoint{Cursor: cursor}
		return nil
	})
	if err != nil {
		return EventCheckpoint{}, err
	}
	return checkpoint, nil
}

func (s *Service) EventSubscriptionEvents(ctx context.Context, actor EventActor, subscriptionID string, input EventFeedQuery) (EventFeedPage, error) {
	limit := input.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return EventFeedPage{}, errs.Invalid("invalid_limit", "每页事件数量须为 1 至 100")
	}
	var page EventFeedPage
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		row, err := eventSubscriptionAccess(ctx, tx, actor, subscriptionID, eventFeedReadPermission, false)
		if err != nil {
			return err
		}
		if err := requireActiveEventSubscription(row); err != nil {
			return err
		}
		reader := eventFeedReader(actor)
		state, err := decodeEventCursor(row, input.Cursor, reader)
		if err != nil {
			return err
		}
		if state.legacy {
			state, err = upgradeEventFeedCursor(ctx, tx, row, state)
			if err != nil {
				return err
			}
		} else if err := verifyDeliveredEvent(ctx, tx, row, state.Delivered); err != nil {
			return err
		}
		after := state.position()
		const customerPayload = `CASE WHEN ` + crossSpaceFeedMemberAccessSQL + ` THEN ` + feedSubscriptionOutboxPayloadSQL + ` END`
		var expired bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+projectRelayOutboxSQL+`
		WHERE (q.tenant_id, q.scope_kind, q.scope_id) = ($1, 'project', $2)
		AND q.stream_sequence > $3 AND o.customer_visible AND o.event_type = ANY($4::text[])
		AND o.occurred_at < CURRENT_TIMESTAMP - interval '7 days' AND (`+customerPayload+`) IS NOT NULL)`,
			row.TenantID, row.ProjectID, after, row.EventTypes, row.InstallationID, actor.Subject.Kind() == authz.Installation, actor.Subject.MemberID()).Scan(&expired)
		if err != nil {
			return err
		}
		if expired {
			return errs.New(410, "event_cursor_expired", "部分事件已超出七天回放期限，请取得新的检查点")
		}
		type positionedSubscriptionEvent struct {
			position int64
			event    SubscriptionEvent
		}
		rows, err := tx.QueryContext(ctx, `SELECT q.stream_sequence, o.event_id, o.event_type, (`+customerPayload+`) FROM `+projectRelayOutboxSQL+`
		WHERE (q.tenant_id, q.scope_kind, q.scope_id) = ($1, 'project', $2)
		AND q.stream_sequence > $3 AND o.customer_visible AND o.event_type = ANY($4::text[])
		AND (`+customerPayload+`) IS NOT NULL ORDER BY q.stream_sequence LIMIT $8`,
			row.TenantID, row.ProjectID, after, row.EventTypes, row.InstallationID, actor.Subject.Kind() == authz.Installation, actor.Subject.MemberID(), limit+1)
		if err != nil {
			return err
		}
		events, err := platformdb.ScanRows(rows, func(dbRow platformdb.RowScanner) (positionedSubscriptionEvent, error) {
			var candidate positionedSubscriptionEvent
			var id, eventType string
			var payload []byte
			if err := dbRow.Scan(&candidate.position, &id, &eventType, &payload); err != nil {
				return candidate, err
			}
			event, err := projectCustomerSubscriptionEvent(payload, row.TenantID, row.ProjectID, id, eventType)
			candidate.event = event
			return candidate, err
		})
		if err != nil {
			return err
		}
		page = EventFeedPage{HasMore: len(events) > limit, Items: make([]SubscriptionEvent, 0, min(len(events), limit))}
		for _, item := range events[:min(len(events), limit)] {
			page.Items = append(page.Items, item.event)
			state.Delivered = eventCursorAnchor{Position: item.position, EventID: item.event.ID}
		}
		// Ordinary pulls advance only on an event this reader actually sees.
		// A filtered tail may be lost and its positions reused after restoration.
		page.NextCursor, err = encodeEventCursor(row, state, reader)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return EventFeedPage{}, err
	}
	return page, nil
}
