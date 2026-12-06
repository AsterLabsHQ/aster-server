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
	crossSpaceLinkEventTypesSQL           = eventkit.CrossSpaceLinkEventTypesSQL
	customerSnapshotRequiredEventTypesSQL = eventkit.CustomerSnapshotRequiredEventTypesSQL
	subscriptionOutboxPayloadPrefixSQL    = `CASE WHEN o.customer_visible THEN subscription_customer_event(
        o.tenant_id, o.project_id, o.event_type, ` + eventkit.CustomerOutboxSnapshotSQL + `, `
	feedSubscriptionOutboxPayloadSQL    = subscriptionOutboxPayloadPrefixSQL + `$5) END`
	webhookSubscriptionOutboxPayloadSQL = subscriptionOutboxPayloadPrefixSQL + `s.installation_id) END`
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

func latestEventPosition(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (int64, error) {
	var position int64
	err := tx.QueryRowContext(ctx, `SELECT position FROM event_outbox WHERE tenant_id = $1 AND project_id = $2
		ORDER BY position DESC LIMIT 1`, tenantID, projectID).Scan(&position)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return position, err
}

func eventCursorHistoryChanged() error {
	return errs.New(410, "event_cursor_history_changed", "事件游标对应的历史已不存在，请获取新的检查点并核对项目数据")
}

func verifyDeliveredEvent(ctx context.Context, tx *sql.Tx, row eventSubscriptionRow, anchor eventCursorAnchor) error {
	if anchor.Position == 0 {
		return nil
	}
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM event_outbox
		WHERE (tenant_id, project_id, position, event_id) = ($1, $2, $3, $4))`,
		row.TenantID, row.ProjectID, anchor.Position, anchor.EventID).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return eventCursorHistoryChanged()
	}
	return nil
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
		tail, err := latestEventPosition(ctx, tx, row.TenantID, row.ProjectID)
		if err != nil {
			return err
		}
		state := eventFeedCursor{Floor: max(tail, row.StartPosition)}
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
		if err := verifyDeliveredEvent(ctx, tx, row, state.Delivered); err != nil {
			return err
		}
		const customerPayload = `CASE WHEN ` + crossSpaceFeedMemberAccessSQL + ` THEN ` + feedSubscriptionOutboxPayloadSQL + ` END`
		var expired bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM event_outbox o
		WHERE o.tenant_id = $1 AND o.project_id = $2 AND o.position > $3 AND o.customer_visible AND o.event_type = ANY($4::text[])
		AND o.occurred_at < CURRENT_TIMESTAMP - interval '7 days' AND (`+customerPayload+`) IS NOT NULL)`,
			row.TenantID, row.ProjectID, state.position(), row.EventTypes, row.InstallationID, actor.Subject.Kind() == authz.Installation, actor.Subject.MemberID()).Scan(&expired)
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
		rows, err := tx.QueryContext(ctx, `SELECT o.position, o.event_id, o.event_type, (`+customerPayload+`) FROM event_outbox o
		WHERE o.tenant_id = $1 AND o.project_id = $2 AND o.position > $3 AND o.customer_visible AND o.event_type = ANY($4::text[])
		AND (`+customerPayload+`) IS NOT NULL ORDER BY o.position LIMIT $8`,
			row.TenantID, row.ProjectID, state.position(), row.EventTypes, row.InstallationID, actor.Subject.Kind() == authz.Installation, actor.Subject.MemberID(), limit+1)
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
