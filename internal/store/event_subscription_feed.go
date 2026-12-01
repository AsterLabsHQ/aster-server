package store

import (
	"context"
	"database/sql"
	"errors"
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

const crossSpaceLinkEventTypesSQL = `('work_item.cross_space_linked', 'work_item.cross_space_unlinked')`

const customerSnapshotRequiredEventTypesSQL = `('project.config_published',
	'work_item.linked', 'work_item.unlinked', 'work_item.cross_space_linked', 'work_item.cross_space_unlinked',
	'` + recordBusinessLineChangedEvent + `', '` + recordNodeAssigneesChangedEvent + `', '` + recordAssigneesChangedEvent + `', '` + recordRolesChangedEvent + `',
	'` + recordFollowedEvent + `', '` + recordUnfollowedEvent + `', '` + recordCommentMentionedEvent + `',
	'` + recordDeletedEvent + `', '` + recordRecoveredEvent + `',
	'` + recordReviewElementTrimmedEvent + `', '` + recordReviewElementAddedEvent + `', '` + recordReviewIssueRaisedEvent + `')`

// New configuration, link, and work item signals require an emit-time customer snapshot.
// Earlier public work-item events retain their fallback to the original outbox envelope.
const customerOutboxSnapshotSQL = `CASE WHEN o.event_type IN ` + customerSnapshotRequiredEventTypesSQL + ` THEN
	CASE WHEN o.customer_payload->'event_id' = to_jsonb(o.event_id) THEN o.customer_payload END
	ELSE COALESCE(o.customer_payload, o.payload) END`

// Automation is project-scoped and does not consume cross-space link signals.
const customerOutboxPayloadSQL = `CASE WHEN o.customer_visible AND o.event_type NOT IN ` + crossSpaceLinkEventTypesSQL + ` THEN
	project_customer_event(o.tenant_id, o.project_id, o.event_type, ` + customerOutboxSnapshotSQL + `) END`

// installationSQL is a query parameter or a column on the scoped subscription row.
func subscriptionOutboxPayloadSQL(installationSQL string) string {
	return `CASE WHEN o.customer_visible THEN subscription_customer_event(o.tenant_id, o.project_id, o.event_type, ` +
		customerOutboxSnapshotSQL + `, ` + installationSQL + `) END`
}

// A member inspecting a subscription must not inherit its installation's access
// to the other project.
const crossSpaceFeedMemberAccessSQL = `o.event_type NOT IN ` + crossSpaceLinkEventTypesSQL + ` OR $6::boolean OR EXISTS (
	SELECT 1 FROM project_members source_member JOIN project_members target_member
	ON (target_member.tenant_id, target_member.member_id) = (source_member.tenant_id, source_member.member_id)
	WHERE (source_member.tenant_id, source_member.member_id, source_member.project_id) =
		(o.tenant_id, $7, o.customer_payload #>> '{data,sourceProjectId}')
	AND target_member.project_id = o.customer_payload #>> '{data,targetProjectId}')`

func latestEventCursorAnchor(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (eventCursorAnchor, error) {
	var anchor eventCursorAnchor
	err := tx.QueryRowContext(ctx, `SELECT position, event_id FROM event_outbox WHERE tenant_id = $1 AND project_id = $2
		ORDER BY position DESC LIMIT 1`, tenantID, projectID).Scan(&anchor.Position, &anchor.EventID)
	if errors.Is(err, sql.ErrNoRows) {
		return eventCursorAnchor{}, nil
	}
	return anchor, err
}

func eventCursorHistoryChanged() error {
	return &Error{Code: "event_cursor_history_changed", Message: "事件游标对应的历史已不存在，请获取新的检查点并核对项目数据", Status: 410}
}

func verifyEventCursorAnchor(ctx context.Context, tx *sql.Tx, row eventSubscriptionRow, anchor eventCursorAnchor) error {
	if !anchor.valid() {
		return eventCursorHistoryChanged()
	}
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

func (s *Store) EventSubscriptionCheckpoint(ctx context.Context, actor Principal, subscriptionID string) (EventCheckpoint, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return EventCheckpoint{}, err
	}
	defer tx.Rollback()
	row, err := eventSubscriptionAccess(ctx, tx, actor, subscriptionID, ApplicationScopeEventsRead, true)
	if err != nil {
		return EventCheckpoint{}, err
	}
	if err := requireActiveEventSubscription(row); err != nil {
		return EventCheckpoint{}, err
	}
	anchor, err := latestEventCursorAnchor(ctx, tx, row.TenantID, row.ProjectID)
	if err != nil {
		return EventCheckpoint{}, err
	}
	if anchor.Position < row.StartPosition {
		return EventCheckpoint{}, eventCursorHistoryChanged()
	}
	cursor, err := encodeEventCursor(row, anchor)
	if err != nil {
		return EventCheckpoint{}, err
	}
	return EventCheckpoint{Cursor: cursor}, tx.Commit()
}

func (s *Store) EventSubscriptionEvents(ctx context.Context, actor Principal, subscriptionID string, input EventFeedQuery) (EventFeedPage, error) {
	limit := input.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return EventFeedPage{}, invalid("invalid_limit", "每页事件数量须为 1 至 100")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return EventFeedPage{}, err
	}
	defer tx.Rollback()
	row, err := eventSubscriptionAccess(ctx, tx, actor, subscriptionID, ApplicationScopeEventsRead, false)
	if err != nil {
		return EventFeedPage{}, err
	}
	if err := requireActiveEventSubscription(row); err != nil {
		return EventFeedPage{}, err
	}
	anchor, err := decodeEventCursor(row, input.Cursor)
	if err != nil {
		return EventFeedPage{}, err
	}
	if err := verifyEventCursorAnchor(ctx, tx, row, anchor); err != nil {
		return EventFeedPage{}, err
	}
	customerPayload := `CASE WHEN ` + crossSpaceFeedMemberAccessSQL + ` THEN ` + subscriptionOutboxPayloadSQL("$5") + ` END`
	var expired bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM event_outbox o
		WHERE o.tenant_id = $1 AND o.project_id = $2 AND o.position > $3 AND o.event_type = ANY($4::text[])
		AND o.occurred_at < CURRENT_TIMESTAMP - interval '7 days' AND (`+customerPayload+`) IS NOT NULL)`,
		row.TenantID, row.ProjectID, anchor.Position, row.EventTypes, row.InstallationID, actor.IsApplication(), actor.MemberID).Scan(&expired)
	if err != nil {
		return EventFeedPage{}, err
	}
	if expired {
		return EventFeedPage{}, &Error{Code: "event_cursor_expired", Message: "部分事件已超出七天回放期限，请取得新的检查点", Status: 410}
	}
	type positionedSubscriptionEvent struct {
		position int64
		event    SubscriptionEvent
	}
	events, err := queryRows(ctx, tx, func(dbRow scanner) (positionedSubscriptionEvent, error) {
		var candidate positionedSubscriptionEvent
		var id, eventType string
		var payload []byte
		if err := dbRow.Scan(&candidate.position, &id, &eventType, &payload); err != nil {
			return candidate, err
		}
		event, err := projectScopedSubscriptionEvent(payload, row.TenantID, row.ProjectID, id, eventType)
		candidate.event = event
		return candidate, err
	}, `SELECT o.position, o.event_id, o.event_type, (`+customerPayload+`) FROM event_outbox o
		WHERE o.tenant_id = $1 AND o.project_id = $2 AND o.position > $3 AND o.event_type = ANY($4::text[])
		AND (`+customerPayload+`) IS NOT NULL ORDER BY o.position LIMIT $8`,
		row.TenantID, row.ProjectID, anchor.Position, row.EventTypes, row.InstallationID, actor.IsApplication(), actor.MemberID, limit+1)
	if err != nil {
		return EventFeedPage{}, err
	}
	page := EventFeedPage{HasMore: len(events) > limit, Items: make([]SubscriptionEvent, 0, min(len(events), limit))}
	for _, item := range events[:min(len(events), limit)] {
		page.Items = append(page.Items, item.event)
		anchor = eventCursorAnchor{Position: item.position, EventID: item.event.ID}
	}
	if !page.HasMore {
		// The final page acknowledges the whole transaction snapshot, including filtered rows after the last visible event.
		anchor, err = latestEventCursorAnchor(ctx, tx, row.TenantID, row.ProjectID)
		if err != nil {
			return EventFeedPage{}, err
		}
	}
	page.NextCursor, err = encodeEventCursor(row, anchor)
	if err != nil {
		return EventFeedPage{}, err
	}
	return page, tx.Commit()
}
