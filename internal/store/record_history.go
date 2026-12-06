package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/eventkit"
)

type RecordHistoryChange struct {
	Field   string          `json:"field"`
	FieldID string          `json:"fieldId,omitempty"`
	Before  json.RawMessage `json:"before"`
	After   json.RawMessage `json:"after"`
}

type RecordHistoryActor struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Kind            string `json:"kind,omitempty"`
	ApplicationID   string `json:"applicationId,omitempty"`
	InstallationID  string `json:"installationId,omitempty"`
	AutomationRunID string `json:"automationRunId,omitempty"`
}

type RecordHistoryEntry struct {
	ID         string             `json:"id"`
	Type       string             `json:"type"`
	OccurredAt time.Time          `json:"occurredAt"`
	Actor      RecordHistoryActor `json:"actor"`
	revision   int64
	Data       json.RawMessage       `json:"data"`
	Changes    []RecordHistoryChange `json:"changes,omitempty"`
}

type RecordHistoryPage struct {
	Items      []RecordHistoryEntry `json:"items"`
	NextCursor string               `json:"nextCursor,omitempty"`
}

type recordHistoryPosition struct {
	Scope string     `json:"scope"`
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
}

func (s *Store) RecordHistory(ctx context.Context, actor Principal, projectID, recordID string, input RecordPageQuery) (RecordHistoryPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return RecordHistoryPage{}, err
	}
	scopeHash := sha256.Sum256([]byte(actor.TenantID + "\x00" + projectID + "\x00" + recordID))
	scope := base64.RawURLEncoding.EncodeToString(scopeHash[:])
	position, err := decodeRecordHistoryPosition(input.Cursor, scope)
	if err != nil {
		return RecordHistoryPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordHistoryPage{}, err
	}
	defer tx.Rollback()
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_history.read")
	if err != nil {
		return RecordHistoryPage{}, err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return RecordHistoryPage{}, err
	}
	record, err := findRecordIncludingArchived(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordHistoryPage{}, err
	}
	readable, err := access.readableFieldIDs(ctx, record)
	if err != nil {
		return RecordHistoryPage{}, err
	}
	readableIDs := make([]string, 0, len(readable))
	for id, allowed := range readable {
		if allowed {
			readableIDs = append(readableIDs, id)
		}
	}
	items, err := queryRows(ctx, tx, scanRecordHistoryEntry, recordHistoryQuery,
		actor.TenantID, projectID, recordID, position.At, position.ID, limit+1, actor.MemberID, access.admin, readable == nil, readableIDs)
	if err != nil {
		return RecordHistoryPage{}, err
	}
	page := RecordHistoryPage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		cursor, err := json.Marshal(recordHistoryPosition{Scope: scope, At: &last.OccurredAt, ID: last.ID})
		if err != nil {
			return RecordHistoryPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(cursor)
	}
	var pinnedHiddenFields map[int64]map[string]bool
	if readable != nil {
		pinnedHiddenFields, err = recordHistoryPinnedHiddenFields(ctx, access, record, page.Items)
		if err != nil {
			return RecordHistoryPage{}, err
		}
	}
	for i := range page.Items {
		if err := projectRecordHistoryEntry(ctx, access, record, readable, pinnedHiddenFields[page.Items[i].revision], &page.Items[i]); err != nil {
			return RecordHistoryPage{}, err
		}
	}
	return page, tx.Commit()
}

// Audit details are JSON strings. Reject an invalid endpoint before casting it
// so a malformed historical row cannot make the whole history page fail.
func recordHistoryEndpointUUIDSQL(key string) string {
	endpoint := "(audit_events.details->>'" + key + "')"
	return `CASE WHEN ` + endpoint + ` COLLATE "C" ~ '^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
		THEN ` + endpoint + `::uuid END`
}

// The link itself might have been removed. Read the two current endpoint rows
// and apply the same selector permission as the live link list.
func recordHistoryLinkVisibleSQL(peerAlias string) string {
	return `EXISTS (
		SELECT 1 FROM records source
		JOIN records target ON (target.tenant_id, target.project_id) = (source.tenant_id, source.project_id)
		WHERE (source.tenant_id, source.project_id) = (audit_events.tenant_id, audit_events.project_id)
		AND source.id = ` + recordHistoryEndpointUUIDSQL("sourceId") + `
		AND target.id = ` + recordHistoryEndpointUUIDSQL("targetId") + `
		AND ` + authzsql.RowVisible(authzsql.Table(peerAlias), authzsql.Param(7), authzsql.Param(8), authzsql.NotDeleted) + `
		AND ($8::boolean OR EXISTS (
			SELECT 1 FROM relation_defs definition
			WHERE (definition.tenant_id, definition.project_id, definition.id) =
				(source.tenant_id, source.project_id, audit_events.details->>'relationId')
			AND definition.source_type_id = source.type_id AND definition.target_type_id = target.type_id
			AND ` + recordLinkSelectorReadableSQL("definition", "target", "$7", "false") + `
		))
	)`
}

// Each branch can use a separate history index and returns enough rows to fill the page.
// Follow activity is private. Cross-project rule edits need a separate source-plan grant.
var recordHistoryQuery = `WITH candidates AS (
	(SELECT id, occurred_at FROM audit_events
	 WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'work_item' AND resource_id = $3
	   AND event_type NOT IN ('` + recordFollowedEvent + `', '` + recordUnfollowedEvent + `', '` + crossProjectPlanDateRuleUpdatedEvent + `')
	   AND (occurred_at, id) < (COALESCE($4::timestamptz, 'infinity'::timestamptz), $5)
	   AND ($9::boolean OR event_type <> 'work_item.updated' OR details->>'titleChanged' IS DISTINCT FROM 'false'
	     OR EXISTS (SELECT 1 FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(details->'fieldIds') = 'array'
	         THEN details->'fieldIds' ELSE '[]'::jsonb END) AS fields(id)
	       WHERE id = ANY($10::text[])))
	 ORDER BY occurred_at DESC, id DESC LIMIT $6)
	UNION ALL
	(SELECT id, occurred_at FROM audit_events
	 WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'record_comment' AND details->>'recordId' = $3
	   AND event_type IN ('work_item.comment_created', 'work_item.comment_updated', 'work_item.comment_deleted')
	   AND (occurred_at, id) < (COALESCE($4::timestamptz, 'infinity'::timestamptz), $5)
	 ORDER BY occurred_at DESC, id DESC LIMIT $6)
	UNION ALL
	(SELECT id, occurred_at FROM audit_events
	 WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'record_link'
	   AND event_type IN ('work_item.linked', 'work_item.unlinked') AND details->>'sourceId' = $3
	   AND (occurred_at, id) < (COALESCE($4::timestamptz, 'infinity'::timestamptz), $5)
	   AND ` + recordHistoryLinkVisibleSQL("target") + `
	 ORDER BY occurred_at DESC, id DESC LIMIT $6)
	UNION ALL
	(SELECT id, occurred_at FROM audit_events
	 WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'record_link'
	   AND event_type IN ('work_item.linked', 'work_item.unlinked') AND details->>'targetId' = $3
	   AND (details->>'sourceId') IS DISTINCT FROM $3
	   AND (occurred_at, id) < (COALESCE($4::timestamptz, 'infinity'::timestamptz), $5)
	   AND ` + recordHistoryLinkVisibleSQL("source") + `
	 ORDER BY occurred_at DESC, id DESC LIMIT $6)
), page AS (
	SELECT id, occurred_at FROM candidates ORDER BY occurred_at DESC, id DESC LIMIT $6
)
SELECT event.id, event.event_type, event.occurred_at, COALESCE(event.actor_member_id, event.actor_installation_id,
	CASE WHEN event.actor_cross_space_sync_job_id IS NOT NULL THEN 'cross-space-sync'
		WHEN event.request_id = '` + deliverableAutomaticNodeActorID + `' THEN '` + deliverableAutomaticNodeActorID + `' ELSE '' END),
	COALESCE(member.name, actor.nickname, actor.name, app.name, ''), CASE
		WHEN event.actor_installation_id IS NOT NULL THEN 'application'
		WHEN event.actor_cross_space_sync_job_id IS NOT NULL THEN 'system'
		WHEN event.actor_member_id IS NULL AND event.event_type = 'work_item.node_activated'
			AND event.request_id = '` + crossProjectNodeStartActorID + `' THEN 'system'
		WHEN event.actor_member_id IS NULL AND event.request_id = '` + deliverableAutomaticNodeActorID + `' THEN 'system'
		ELSE '' END,
	COALESCE(event.actor_application_id, ''), COALESCE(event.actor_installation_id, ''),
	COALESCE(event.actor_automation_run_id, ''),
	CASE WHEN event.resource_type = 'record_comment' THEN 0 ELSE COALESCE(event.resource_revision, 0) END,
	CASE WHEN event.resource_type = 'record_comment' THEN jsonb_build_object(
		'recordId', event.details->'recordId', 'commentId', event.resource_id, 'commentRevision', event.resource_revision)
		WHEN jsonb_typeof(event.details) = 'object' THEN event.details ELSE '{}'::jsonb END,
	event.private_changes
FROM page JOIN audit_events event ON event.id = page.id
LEFT JOIN tenant_members member ON (member.tenant_id, member.id) = (event.tenant_id, event.actor_member_id)
LEFT JOIN users actor ON actor.id = member.user_id
LEFT JOIN applications app ON app.id = event.actor_application_id
ORDER BY page.occurred_at DESC, page.id DESC`

func recordHistoryPinnedHiddenFields(ctx context.Context, access recordAccess, record Record, items []RecordHistoryEntry) (map[int64]map[string]bool, error) {
	var revisions []int64
	for _, entry := range items {
		if (entry.Type == "work_item.status_changed" || entry.Type == "work_item.node_completed") && len(entry.Changes) != 0 {
			revisions = append(revisions, entry.revision)
		}
	}
	if len(revisions) == 0 {
		return nil, nil
	}
	_, current, err := recordWorkflowMigrationOrigin(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
	if err != nil {
		return nil, err
	}
	currentHidden, err := recordHistoryFlowHiddenFields(ctx, access, record, current)
	if err != nil {
		return nil, err
	}
	hidden := make(map[int64]map[string]bool, len(revisions))
	for _, revision := range revisions {
		hidden[revision] = currentHidden
	}
	// The first subsequent migration records which snapshot governed an entry.
	// Old form values must stay protected when the replacement flow opens or drops that field.
	type historyEpoch struct {
		Revisions []int64
		Flow      recordFlowSnapshot
	}
	epochs, err := queryRows(ctx, access.tx, func(row scanner) (historyEpoch, error) {
		var epoch historyEpoch
		var encodedRevisions, encodedFlow []byte
		if err := row.Scan(&encodedRevisions, &encodedFlow); err != nil {
			return historyEpoch{}, err
		}
		if err := json.Unmarshal(encodedRevisions, &epoch.Revisions); err != nil {
			return historyEpoch{}, err
		}
		return epoch, json.Unmarshal(encodedFlow, &epoch.Flow)
	}, `SELECT to_jsonb(array_agg(DISTINCT revision.id)), flow.snapshot
		FROM unnest($4::bigint[]) revision(id)
		JOIN LATERAL (
			SELECT m.source_config_revision, m.source_workflow_id, m.type_id
			FROM record_workflow_migrations m
			WHERE (m.tenant_id, m.project_id, m.record_id) = ($1, $2, $3)
			  AND m.record_revision > revision.id
			ORDER BY m.record_revision LIMIT 1
		) origin ON true
		JOIN project_record_flows flow
		  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		   = ($1, $2, origin.source_config_revision, origin.type_id, origin.source_workflow_id)
		GROUP BY flow.config_revision, flow.type_id, flow.flow_key, flow.snapshot`,
		access.actor.TenantID, access.projectID, record.ID, revisions)
	if err != nil {
		return nil, err
	}
	for _, epoch := range epochs {
		fields, err := recordHistoryFlowHiddenFields(ctx, access, record, &epoch.Flow)
		if err != nil {
			return nil, err
		}
		for id := range currentHidden {
			fields[id] = true
		}
		for _, revision := range epoch.Revisions {
			hidden[revision] = fields
		}
	}
	return hidden, nil
}

func recordHistoryFlowHiddenFields(ctx context.Context, access recordAccess, record Record, flow *recordFlowSnapshot) (map[string]bool, error) {
	hidden := map[string]bool{}
	if flow == nil {
		return hidden, nil
	}
	for _, form := range flow.Forms {
		for _, field := range form.Fields {
			allowed, err := access.allowsField(ctx, record, fieldDefinitionAccess(field).read, false)
			if err != nil {
				return nil, err
			}
			if !allowed {
				hidden[field.ID] = true
			}
		}
	}
	return hidden, nil
}

func projectRecordHistoryEntry(ctx context.Context, access recordAccess, record Record, readable map[string]bool, pinnedHiddenFields map[string]bool, entry *RecordHistoryEntry) error {
	memberID := access.memberID()
	if !access.admin && (memberID == "" || entry.Actor.ID != memberID) {
		entry.Changes = slices.DeleteFunc(entry.Changes, func(change RecordHistoryChange) bool {
			return change.Field == nodeReviewOpinionHistoryField || change.Field == nodeConfirmationOverrideReasonField
		})
	}
	if entry.Type == recordCommentMentionedEvent {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	if eventkit.IsRecordReviewElementEvent(entry.Type) {
		return projectRecordReviewElementHistory(ctx, access, record, entry)
	}
	if entry.Type == recordReviewIssueRaisedEvent {
		return projectRecordReviewIssueHistory(ctx, access, record, entry)
	}
	if entry.Type == recordNodeAssigneesChangedEvent {
		var step struct {
			NodeID     string `json:"nodeId"`
			WorkflowID string `json:"workflowId"`
		}
		if err := json.Unmarshal(entry.Data, &step); err != nil {
			return err
		}
		var err error
		entry.Data, err = json.Marshal(step)
		return err
	}
	if readable == nil {
		return nil
	}
	entry.Changes = slices.DeleteFunc(entry.Changes, func(change RecordHistoryChange) bool {
		if change.FieldID == "" {
			return false
		}
		if !readable[change.FieldID] {
			return true
		}
		switch entry.Type {
		case "work_item.status_changed", "work_item.node_completed":
			return pinnedHiddenFields[change.FieldID]
		default:
			return false
		}
	})
	if entry.Type != "work_item.created" && entry.Type != "work_item.updated" {
		return nil
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(entry.Data, &data); err != nil {
		return err
	}
	if fieldIDs := data["fieldIds"]; len(fieldIDs) > 0 {
		var ids []string
		if err := json.Unmarshal(fieldIDs, &ids); err != nil {
			return err
		}
		ids = slices.DeleteFunc(ids, func(id string) bool { return !readable[id] })
		data["fieldIds"], _ = json.Marshal(ids)
	}
	if rawID := data["ownerId"]; len(rawID) > 0 {
		var ownerID string
		if err := json.Unmarshal(rawID, &ownerID); err != nil {
			return err
		}
		if ownerID != "" {
			if err := access.requireVisible(ctx, ownerID); err != nil {
				var domain *Error
				if !errors.As(err, &domain) || domain.Code != "record_not_found" {
					return err
				}
				delete(data, "ownerId")
			}
		}
	}
	var err error
	entry.Data, err = json.Marshal(data)
	return err
}

func decodeRecordHistoryPosition(cursor, scope string) (recordHistoryPosition, error) {
	if cursor == "" {
		return recordHistoryPosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "工作项动态分页标识无效")
	if len(cursor) > 512 {
		return recordHistoryPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return recordHistoryPosition{}, invalidCursor
	}
	var position recordHistoryPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope || position.At == nil || position.At.IsZero() ||
		!configIdentifier.MatchString(position.ID) {
		return recordHistoryPosition{}, invalidCursor
	}
	return position, nil
}

func scanRecordHistoryEntry(row scanner) (RecordHistoryEntry, error) {
	var entry RecordHistoryEntry
	var changes []byte
	if err := row.Scan(&entry.ID, &entry.Type, &entry.OccurredAt, &entry.Actor.ID, &entry.Actor.Name,
		&entry.Actor.Kind, &entry.Actor.ApplicationID, &entry.Actor.InstallationID, &entry.Actor.AutomationRunID,
		&entry.revision, &entry.Data, &changes); err != nil {
		return RecordHistoryEntry{}, err
	}
	entry.OccurredAt = entry.OccurredAt.UTC()
	if entry.Actor.Kind == "system" {
		if entry.Actor.ID == "cross-space-sync" {
			entry.Actor.Name = "跨空间字段同步"
			switch entry.Type {
			case "work_item.status_changed", "work_item.node_completed", "work_item.node_activated":
				entry.Actor.Name = "跨空间流程联动"
			}
		} else if entry.Actor.ID == deliverableAutomaticNodeActorID {
			entry.Actor.Name = "交付物自动完成"
		} else {
			entry.Actor.ID = crossProjectNodeStartActorID
			entry.Actor.Name = "系统"
		}
	}
	if len(changes) > 0 {
		if err := json.Unmarshal(changes, &entry.Changes); err != nil {
			return RecordHistoryEntry{}, err
		}
	}
	return entry, nil
}

func recordContentChanges(before, after Record, fieldIDs []string) []RecordHistoryChange {
	changes := make([]RecordHistoryChange, 0, len(fieldIDs)+1)
	if before.Title != after.Title {
		var previous json.RawMessage
		if before.ID != "" {
			previous, _ = json.Marshal(before.Title)
		}
		current, _ := json.Marshal(after.Title)
		changes = append(changes, RecordHistoryChange{Field: "title", Before: previous, After: current})
	}
	for _, id := range fieldIDs {
		changes = append(changes, RecordHistoryChange{Field: "value", FieldID: id, Before: before.Values[id], After: after.Values[id]})
	}
	return changes
}
