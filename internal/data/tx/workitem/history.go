package workitem

import (
	"context"
	"database/sql"
	"encoding/json"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// HistoryAccessReader binds field and link visibility to the caller's read snapshot.
type HistoryAccessReader func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string) (HistoryAccess, error)

type HistoryAccess struct {
	MemberID     string
	Admin        bool
	VisibleLinks func(ctx context.Context, eventIDs []string) (map[string]bool, error)
	Visible      func(ctx context.Context, recordID string, event workitemmodel.HistoryEvent) (bool, error)
	Project      func(ctx context.Context, recordID string, entries []workitemmodel.RecordHistoryEntry) error
}

const (
	CrossProjectNodeStartActorID = "cross-project-node-start"

	HistorySelectColumnsSQL = `event.id, event.event_type, event.occurred_at, COALESCE(event.actor_member_id, event.actor_installation_id,
	CASE WHEN event.actor_cross_space_sync_job_id IS NOT NULL THEN 'cross-space-sync'
		WHEN event.request_id = '` + workitemmodel.DeliverableAutomaticNodeActorID + `' THEN '` + workitemmodel.DeliverableAutomaticNodeActorID + `' ELSE '' END),
	COALESCE(member.name, actor.nickname, actor.name, app.name, ''), CASE
		WHEN event.actor_installation_id IS NOT NULL THEN 'application'
		WHEN event.actor_cross_space_sync_job_id IS NOT NULL THEN 'system'
		WHEN event.actor_member_id IS NULL AND event.event_type = 'work_item.node_activated'
			AND event.request_id = '` + CrossProjectNodeStartActorID + `' THEN 'system'
		WHEN event.actor_member_id IS NULL AND event.request_id = '` + workitemmodel.DeliverableAutomaticNodeActorID + `' THEN 'system'
		ELSE '' END,
	COALESCE(event.actor_application_id, ''), COALESCE(event.actor_installation_id, ''),
	COALESCE(event.actor_automation_run_id, ''),
	CASE WHEN event.resource_type = 'record_comment' THEN 0 ELSE COALESCE(event.resource_revision, 0) END,
	CASE WHEN event.resource_type = 'record_comment' THEN jsonb_build_object(
		'recordId', event.details->'recordId', 'commentId', event.resource_id, 'commentRevision', event.resource_revision)
		WHEN jsonb_typeof(event.details) = 'object' THEN event.details ELSE '{}'::jsonb END,
	event.private_changes,
	event.resource_type, event.resource_id,
	COALESCE(event.details->>'recordId', ''),
	COALESCE(event.details->>'sourceId', ''),
	COALESCE(event.details->>'targetId', '')`

	HistoryActorJoinsSQL = `
LEFT JOIN tenant_members member ON (member.tenant_id, member.id) = (event.tenant_id, event.actor_member_id)
LEFT JOIN users actor ON actor.id = member.user_id
LEFT JOIN applications app ON app.id = event.actor_application_id`

	MaxHistoryScanRows = 500

	// Filter by member and event type after each bounded index scan.
	recordHistoryWindowFilterSQL = `
	   AND (occurred_at, id) <= (COALESCE($4::timestamptz, 'infinity'::timestamptz), $5::text)
	   AND ($6::boolean OR (occurred_at, id) < (COALESCE($4::timestamptz, 'infinity'::timestamptz), $5::text))
	   AND occurred_at >= COALESCE($7::timestamptz, '-infinity'::timestamptz)
	   AND occurred_at <= COALESCE($8::timestamptz, 'infinity'::timestamptz)
	 ORDER BY occurred_at DESC, id DESC LIMIT $9`

	HistoryByRecordsSQL = `WITH candidates AS (
	SELECT item.id, item.occurred_at FROM unnest($3::text[]) AS rec(id)
	JOIN LATERAL (
		SELECT id, occurred_at FROM audit_events
		WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'work_item' AND resource_id = rec.id` +
		recordHistoryWindowFilterSQL + `
	) item ON true
	UNION ALL
	SELECT item.id, item.occurred_at FROM unnest($3::text[]) AS rec(id)
	JOIN LATERAL (
		SELECT id, occurred_at FROM audit_events
		WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'record_comment' AND details->>'recordId' = rec.id` +
		recordHistoryWindowFilterSQL + `
	) item ON true
	UNION ALL
	SELECT item.id, item.occurred_at FROM unnest($3::text[]) AS rec(id)
	JOIN LATERAL (
		SELECT id, occurred_at FROM audit_events
		WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'record_link'
		  AND event_type IN ('work_item.linked', 'work_item.unlinked') AND details->>'sourceId' = rec.id` +
		recordHistoryWindowFilterSQL + `
	) item ON true
	UNION ALL
	SELECT item.id, item.occurred_at FROM unnest($3::text[]) AS rec(id)
	JOIN LATERAL (
		SELECT id, occurred_at FROM audit_events
		WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'record_link'
		  AND event_type IN ('work_item.linked', 'work_item.unlinked') AND details->>'targetId' = rec.id` +
		recordHistoryWindowFilterSQL + `
	) item ON true
), dedup AS (
	SELECT DISTINCT id, occurred_at FROM candidates
), page AS (
	SELECT id, occurred_at FROM dedup ORDER BY occurred_at DESC, id DESC LIMIT $9
)
SELECT ` + HistorySelectColumnsSQL + `
FROM page JOIN audit_events event ON event.id = page.id` + HistoryActorJoinsSQL + `
ORDER BY page.occurred_at DESC, page.id DESC`
)

func ScanHistoryRow[R interface{ Scan(...any) error }](row R) (workitemmodel.HistoryEvent, error) {
	var item workitemmodel.HistoryEvent
	var revision int64
	var changes []byte
	if err := row.Scan(&item.Entry.ID, &item.Entry.Type, &item.Entry.OccurredAt, &item.Entry.Actor.ID, &item.Entry.Actor.Name,
		&item.Entry.Actor.Kind, &item.Entry.Actor.ApplicationID, &item.Entry.Actor.InstallationID, &item.Entry.Actor.AutomationRunID,
		&revision, &item.Entry.Data, &changes,
		&item.ResourceType, &item.ResourceID, &item.CommentRecordID, &item.LinkSourceID, &item.LinkTargetID); err != nil {
		return workitemmodel.HistoryEvent{}, err
	}
	item.Entry.SetRevision(revision)
	item.Entry.OccurredAt = item.Entry.OccurredAt.UTC()
	if item.Entry.Actor.Kind == "system" {
		if item.Entry.Actor.ID == "cross-space-sync" {
			item.Entry.Actor.Name = "跨空间字段同步"
			switch item.Entry.Type {
			case "work_item.status_changed", "work_item.node_completed", "work_item.node_activated":
				item.Entry.Actor.Name = "跨空间流程联动"
			}
		} else if item.Entry.Actor.ID == workitemmodel.DeliverableAutomaticNodeActorID {
			item.Entry.Actor.Name = "交付物自动完成"
		} else {
			item.Entry.Actor.ID = CrossProjectNodeStartActorID
			item.Entry.Actor.Name = "系统"
		}
	}
	if len(changes) > 0 {
		if err := json.Unmarshal(changes, &item.Entry.Changes); err != nil {
			return workitemmodel.HistoryEvent{}, err
		}
	}
	return item, nil
}
