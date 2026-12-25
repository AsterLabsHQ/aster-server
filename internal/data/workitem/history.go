package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
	crossProjectPlanDateRuleUpdatedEvent = "work_item.cross_project_plan_date_rule_updated"
	deliverableAutomaticNodeActorID      = workitemmodel.DeliverableAutomaticNodeActorID
	crossProjectNodeStartActorID         = "cross-project-node-start"
	nodeReviewOpinionHistoryField        = workitemmodel.NodeReviewOpinionHistoryField
	nodeConfirmationOverrideReasonField  = workitemmodel.NodeConfirmationOverrideReasonField
	businessLineNodeSuperAdmin           = "super_admin"
	automaticNodeCompletion              = "automatic"
	recordRecoverAction                  = "recover"
)

type recordReviewIssueEventData = workitemmodel.RecordReviewIssueEventData

// RecordHistory returns one cursor-paginated page of audit history entries
// visible to actor for one work item, with privacy and field-level redaction.
func (s *Service) RecordHistory(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.RecordPageQuery) (workitembiz.RecordHistoryPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return workitembiz.RecordHistoryPage{}, err
	}
	scopeHash := sha256.Sum256([]byte(actor.TenantID() + "\x00" + projectID + "\x00" + recordID))
	scope := base64.RawURLEncoding.EncodeToString(scopeHash[:])
	position, err := decodeRecordHistoryPosition(input.Cursor, scope)
	if err != nil {
		return workitembiz.RecordHistoryPage{}, err
	}
	var page workitembiz.RecordHistoryPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_history.read")
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		record, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		readable, err := access.readableAllRecordFieldIDs(ctx, record)
		if err != nil {
			return err
		}
		readableIDs := make([]string, 0, len(readable))
		for id, allowed := range readable {
			if allowed {
				readableIDs = append(readableIDs, id)
			}
		}
		selectorReadable := `(definition.target_field_id IS NULL OR false::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
				(target.tenant_id, target.project_id, target.type_id, definition.target_field_id)
			AND ` + authzsql.FieldReadable(authzsql.Table("target"), authzsql.Table("selector"), authzsql.Param(7), authzsql.Ref("false")) + `))`
		targetLinkVisible := `EXISTS (
			SELECT 1 FROM records source
			JOIN records target ON (target.tenant_id, target.project_id) = (source.tenant_id, source.project_id)
			WHERE (source.tenant_id, source.project_id) = (audit_events.tenant_id, audit_events.project_id)
			AND source.id = ` + recordHistorySourceIDSQL + `
			AND target.id = ` + recordHistoryTargetIDSQL + `
			AND ` + authzsql.RowVisible(authzsql.Table("target"), authzsql.Param(7), authzsql.Param(8), authzsql.NotDeleted) + `
			AND ($8::boolean OR EXISTS (
				SELECT 1 FROM relation_defs definition
				WHERE (definition.tenant_id, definition.project_id, definition.id) =
					(source.tenant_id, source.project_id, audit_events.details->>'relationId')
				AND definition.source_type_id = source.type_id AND definition.target_type_id = target.type_id
				AND ` + selectorReadable + `
			))
		)`
		sourceLinkVisible := `EXISTS (
			SELECT 1 FROM records source
			JOIN records target ON (target.tenant_id, target.project_id) = (source.tenant_id, source.project_id)
			WHERE (source.tenant_id, source.project_id) = (audit_events.tenant_id, audit_events.project_id)
			AND source.id = ` + recordHistorySourceIDSQL + `
			AND target.id = ` + recordHistoryTargetIDSQL + `
			AND ` + authzsql.RowVisible(authzsql.Table("source"), authzsql.Param(7), authzsql.Param(8), authzsql.NotDeleted) + `
			AND ($8::boolean OR EXISTS (
				SELECT 1 FROM relation_defs definition
				WHERE (definition.tenant_id, definition.project_id, definition.id) =
					(source.tenant_id, source.project_id, audit_events.details->>'relationId')
				AND definition.source_type_id = source.type_id AND definition.target_type_id = target.type_id
				AND ` + selectorReadable + `
			))
		)`
		historyQuery := recordHistoryQueryHead + targetLinkVisible + recordHistoryQueryMiddle + sourceLinkVisible + recordHistoryQueryTail
		rows, err := tx.QueryContext(ctx, historyQuery,
			actor.TenantID(), projectID, recordID, position.At, position.ID, limit+1, actor.MemberID(), access.admin, readable == nil, readableIDs)
		items, err := scanRows(rows, err, scanRecordHistoryEntry)
		if err != nil {
			return err
		}
		page = workitembiz.RecordHistoryPage{Items: items}
		if len(items) > limit {
			page.Items = items[:limit]
			last := page.Items[limit-1]
			cursor, err := json.Marshal(recordHistoryPosition{Scope: scope, At: &last.OccurredAt, ID: last.ID})
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(cursor)
		}
		var pinnedHiddenFields map[int64]map[string]bool
		var historyTypes *recordHistoryTypeScope
		if readable != nil {
			pinnedHiddenFields, err = recordHistoryPinnedHiddenFields(ctx, access, record, page.Items)
			if err != nil {
				return err
			}
			historyTypes, err = loadRecordHistoryTypeScope(ctx, access, record, readable)
			if err != nil {
				return err
			}
		}
		readableComments, err := recordHistoryReadableComments(ctx, access, record.ID, page.Items)
		if err != nil {
			return err
		}
		for i := range page.Items {
			if err := projectRecordHistoryEntry(ctx, access, record, readable, historyTypes, pinnedHiddenFields[page.Items[i].Revision()], readableComments, &page.Items[i]); err != nil {
				return err
			}
		}
		return nil
	})
	return page, err
}

const (
	recordHistorySourceIDSQL = `CASE WHEN (audit_events.details->>'sourceId') COLLATE "C" ~ '^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
		THEN (audit_events.details->>'sourceId')::uuid END`
	recordHistoryTargetIDSQL = `CASE WHEN (audit_events.details->>'targetId') COLLATE "C" ~ '^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
		THEN (audit_events.details->>'targetId')::uuid END`
	recordHistoryQueryHead = `WITH candidates AS (
	(SELECT id, occurred_at FROM audit_events
	 WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'work_item' AND resource_id = $3
	   AND event_type NOT IN ('` + eventmodel.RecordFollowedEvent + `', '` + eventmodel.RecordUnfollowedEvent + `', '` + crossProjectPlanDateRuleUpdatedEvent + `')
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
	   AND `
	recordHistoryQueryMiddle = `
	 ORDER BY occurred_at DESC, id DESC LIMIT $6)
	UNION ALL
	(SELECT id, occurred_at FROM audit_events
	 WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'record_link'
	   AND event_type IN ('work_item.linked', 'work_item.unlinked') AND details->>'targetId' = $3
	   AND (details->>'sourceId') IS DISTINCT FROM $3
	   AND (occurred_at, id) < (COALESCE($4::timestamptz, 'infinity'::timestamptz), $5)
	   AND `
	recordHistoryQueryTail = `
	 ORDER BY occurred_at DESC, id DESC LIMIT $6)
), page AS (
	SELECT id, occurred_at FROM candidates ORDER BY occurred_at DESC, id DESC LIMIT $6
)
SELECT ` + recordHistorySelectColumnsSQL + `
FROM page JOIN audit_events event ON event.id = page.id` + recordHistoryActorJoinsSQL + `
ORDER BY page.occurred_at DESC, page.id DESC`

	recordHistorySelectColumnsSQL = `event.id, event.event_type, event.occurred_at, COALESCE(event.actor_member_id, event.actor_installation_id,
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
	event.private_changes`

	recordHistoryActorJoinsSQL = `
LEFT JOIN tenant_members member ON (member.tenant_id, member.id) = (event.tenant_id, event.actor_member_id)
LEFT JOIN users actor ON actor.id = member.user_id
LEFT JOIN applications app ON app.id = event.actor_application_id`

	maxRecordHistoryScanRows = 500

	recordHistoryMultiCursorAndFilterSQL = `
	   AND (occurred_at, id) <= (COALESCE($4::timestamptz, 'infinity'::timestamptz), $5::text)
	   AND ($6::boolean OR (occurred_at, id) < (COALESCE($4::timestamptz, 'infinity'::timestamptz), $5::text))
	   AND ($7::timestamptz IS NULL OR occurred_at >= $7::timestamptz)
	   AND ($8::timestamptz IS NULL OR occurred_at <= $8::timestamptz)
	   AND (COALESCE(cardinality($9::text[]), 0) = 0 OR actor_member_id = ANY($9::text[]))
	   AND (COALESCE(cardinality($10::text[]), 0) = 0 OR event_type = ANY($10::text[]))`

	recordHistoryMultiByRecordsSQL = `WITH candidates AS (
	(SELECT id, occurred_at FROM audit_events
	 WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'work_item' AND resource_id = ANY($3::text[])
	   AND event_type NOT IN ('` + eventmodel.RecordFollowedEvent + `', '` + eventmodel.RecordUnfollowedEvent + `', '` + crossProjectPlanDateRuleUpdatedEvent + `')` +
		recordHistoryMultiCursorAndFilterSQL + `
	 ORDER BY occurred_at DESC, id DESC LIMIT $11)
	UNION ALL
	(SELECT id, occurred_at FROM audit_events
	 WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'record_comment' AND details->>'recordId' = ANY($3::text[])
	   AND event_type IN ('work_item.comment_created', 'work_item.comment_updated', 'work_item.comment_deleted')` +
		recordHistoryMultiCursorAndFilterSQL + `
	 ORDER BY occurred_at DESC, id DESC LIMIT $11)
	UNION ALL
	(SELECT id, occurred_at FROM audit_events
	 WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'record_link'
	   AND event_type IN ('work_item.linked', 'work_item.unlinked') AND details->>'sourceId' = ANY($3::text[])` +
		recordHistoryMultiCursorAndFilterSQL + `
	 ORDER BY occurred_at DESC, id DESC LIMIT $11)
	UNION ALL
	(SELECT id, occurred_at FROM audit_events
	 WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'record_link'
	   AND event_type IN ('work_item.linked', 'work_item.unlinked') AND details->>'targetId' = ANY($3::text[])
	   AND NOT (COALESCE(details->>'sourceId', '') = ANY($3::text[]))` +
		recordHistoryMultiCursorAndFilterSQL + `
	 ORDER BY occurred_at DESC, id DESC LIMIT $11)
), page AS (
	SELECT id, occurred_at FROM candidates ORDER BY occurred_at DESC, id DESC LIMIT $11
)
SELECT ` + recordHistorySelectColumnsSQL + `,
	event.resource_type, event.resource_id,
	COALESCE(event.details->>'recordId', ''),
	COALESCE(event.details->>'sourceId', ''),
	COALESCE(event.details->>'targetId', '')
FROM page JOIN audit_events event ON event.id = page.id` + recordHistoryActorJoinsSQL + `
ORDER BY page.occurred_at DESC, page.id DESC`

	recordHistoryMultiByProjectSQL = `WITH page AS (
	SELECT id, occurred_at FROM audit_events
	WHERE tenant_id = $1 AND project_id = $2
	  AND resource_type IN ('work_item', 'record_comment', 'record_link')
	  AND (
		(resource_type = 'work_item' AND event_type NOT IN ('` + eventmodel.RecordFollowedEvent + `', '` + eventmodel.RecordUnfollowedEvent + `', '` + crossProjectPlanDateRuleUpdatedEvent + `'))
		OR (resource_type = 'record_comment' AND event_type IN ('work_item.comment_created', 'work_item.comment_updated', 'work_item.comment_deleted'))
		OR (resource_type = 'record_link' AND event_type IN ('work_item.linked', 'work_item.unlinked'))
	  )
	  AND (occurred_at, id) <= (COALESCE($3::timestamptz, 'infinity'::timestamptz), $4::text)
	  AND ($5::boolean OR (occurred_at, id) < (COALESCE($3::timestamptz, 'infinity'::timestamptz), $4::text))
	  AND ($6::timestamptz IS NULL OR occurred_at >= $6::timestamptz)
	  AND ($7::timestamptz IS NULL OR occurred_at <= $7::timestamptz)
	  AND (COALESCE(cardinality($8::text[]), 0) = 0 OR actor_member_id = ANY($8::text[]))
	  AND (COALESCE(cardinality($9::text[]), 0) = 0 OR event_type = ANY($9::text[]))
	ORDER BY occurred_at DESC, id DESC LIMIT $10
)
SELECT ` + recordHistorySelectColumnsSQL + `,
	event.resource_type, event.resource_id,
	COALESCE(event.details->>'recordId', ''),
	COALESCE(event.details->>'sourceId', ''),
	COALESCE(event.details->>'targetId', '')
FROM page JOIN audit_events event ON event.id = page.id` + recordHistoryActorJoinsSQL + `
ORDER BY page.occurred_at DESC, page.id DESC`

	recordHistoryLinkCheckHead = `SELECT audit_events.id FROM audit_events
	WHERE audit_events.tenant_id = $1 AND audit_events.project_id = $2 AND audit_events.id = ANY($5::text[])
	  AND EXISTS (
		SELECT 1 FROM records source
		JOIN records target ON (target.tenant_id, target.project_id) = (source.tenant_id, source.project_id)
		WHERE (source.tenant_id, source.project_id) = (audit_events.tenant_id, audit_events.project_id)
		  AND source.id = ` + recordHistorySourceIDSQL + `
		  AND target.id = ` + recordHistoryTargetIDSQL + `
		  AND `

	recordHistoryLinkCheckMid = `
		  AND ($4::boolean OR EXISTS (
			SELECT 1 FROM relation_defs definition
			WHERE (definition.tenant_id, definition.project_id, definition.id) =
				(source.tenant_id, source.project_id, audit_events.details->>'relationId')
			  AND definition.source_type_id = source.type_id AND definition.target_type_id = target.type_id
			  AND (definition.target_field_id IS NULL OR false::boolean OR EXISTS (
				SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
					(target.tenant_id, target.project_id, target.type_id, definition.target_field_id)
				  AND `

	recordHistoryLinkCheckTail = `))
		  ))
	  )`
)

func recordWorkflowMigrationOrigin(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (int64, *recordFlowSnapshot, error) {
	var revision int64
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT r.flow_config_revision, flow.snapshot
		FROM records r JOIN project_record_flows flow
		  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		   = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`, tenantID, projectID, recordID).Scan(&revision, &snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, missing("record_not_found", "工作项不存在或无法访问")
	}
	if err != nil {
		return 0, nil, err
	}
	var flow recordFlowSnapshot
	if err := json.Unmarshal(snapshot, &flow); err != nil {
		return 0, nil, err
	}
	return revision, &flow, nil
}

func recordHistoryPinnedHiddenFields(ctx context.Context, access recordAccess, record workitembiz.Record, items []workitembiz.RecordHistoryEntry) (map[int64]map[string]bool, error) {
	var revisions []int64
	for _, entry := range items {
		if (entry.Type == "work_item.status_changed" || entry.Type == "work_item.node_completed") && len(entry.Changes) != 0 {
			revisions = append(revisions, entry.Revision())
		}
	}
	if len(revisions) == 0 {
		return nil, nil
	}
	_, current, err := recordWorkflowMigrationOrigin(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID)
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
	type historyEpoch struct {
		Revisions []int64
		Flow      recordFlowSnapshot
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT to_jsonb(array_agg(DISTINCT revision.id)), flow.snapshot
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
		access.actor.TenantID(), access.projectID, record.ID, revisions)
	epochs, err := scanRows(rows, err, func(row scanner) (historyEpoch, error) {
		var epoch historyEpoch
		var encodedRevisions, encodedFlow []byte
		if err := row.Scan(&encodedRevisions, &encodedFlow); err != nil {
			return historyEpoch{}, err
		}
		if err := json.Unmarshal(encodedRevisions, &epoch.Revisions); err != nil {
			return historyEpoch{}, err
		}
		return epoch, json.Unmarshal(encodedFlow, &epoch.Flow)
	})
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

func recordHistoryFlowHiddenFields(ctx context.Context, access recordAccess, record workitembiz.Record, flow *recordFlowSnapshot) (map[string]bool, error) {
	hidden := map[string]bool{}
	if flow == nil {
		return hidden, nil
	}
	for _, form := range flow.Forms {
		for _, field := range form.Fields {
			allowed, err := access.allowsRecordField(ctx, record, fieldDefinitionAccess(field).read, false)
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

// Batch-check which mentioned comments remain readable so deleted comments do
// not disclose mention recipients through history.
func recordHistoryReadableComments(ctx context.Context, access recordAccess, recordID string, items []workitembiz.RecordHistoryEntry) (map[string]bool, error) {
	if access.actor.IsApplication() {
		return nil, nil
	}
	var commentIDs []string
	seen := map[string]bool{}
	for _, entry := range items {
		if entry.Type != eventmodel.RecordCommentMentionedEvent || len(entry.Data) == 0 {
			continue
		}
		var details struct {
			CommentID string `json:"commentId"`
		}
		if json.Unmarshal(entry.Data, &details) != nil || !workitembiz.ValidRecordCommentID(details.CommentID) || seen[details.CommentID] {
			continue
		}
		seen[details.CommentID] = true
		commentIDs = append(commentIDs, details.CommentID)
	}
	if len(commentIDs) == 0 {
		return nil, nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT id::text FROM record_comments
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND id=ANY($4::uuid[]) AND deleted_at IS NULL`,
		access.actor.TenantID(), access.projectID, recordID, commentIDs)
	ids, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool, len(ids))
	for _, id := range ids {
		readable[id] = true
	}
	return readable, nil
}

type recordHistoryTypeTransition struct {
	revision       int64
	previousTypeID string
	typeID         string
}

type recordHistoryTypeReadability struct {
	readable bool
	fields   map[string]bool
}

// Tracks past types of one work item so history entries are redacted using the
// type in effect at that revision rather than the current type.
type recordHistoryTypeScope struct {
	currentTypeID string
	transitions   []recordHistoryTypeTransition
	cache         map[string]recordHistoryTypeReadability
}

func loadRecordHistoryTypeScope(ctx context.Context, access recordAccess, record workitembiz.Record, currentReadable map[string]bool) (*recordHistoryTypeScope, error) {
	rows, err := access.tx.QueryContext(ctx, `SELECT COALESCE(resource_revision, 0), COALESCE(details->>'previousTypeId', ''), COALESCE(details->>'typeId', '')
		FROM audit_events
		WHERE (tenant_id, project_id, resource_type, resource_id) = ($1, $2, 'work_item', $3)
		  AND event_type = $4
		ORDER BY COALESCE(resource_revision, 0) ASC, occurred_at ASC, id ASC`,
		access.actor.TenantID(), access.projectID, record.ID, eventmodel.RecordTypeChangedEvent)
	transitions, err := scanRows(rows, err, func(row scanner) (recordHistoryTypeTransition, error) {
		var item recordHistoryTypeTransition
		err := row.Scan(&item.revision, &item.previousTypeID, &item.typeID)
		return item, err
	})
	if err != nil || len(transitions) == 0 {
		return nil, err
	}
	return &recordHistoryTypeScope{
		currentTypeID: record.TypeID,
		transitions:   transitions,
		cache: map[string]recordHistoryTypeReadability{
			record.TypeID: {readable: true, fields: currentReadable},
		},
	}, nil
}

func (scope *recordHistoryTypeScope) typeAt(revision int64) string {
	current := scope.currentTypeID
	for _, tr := range scope.transitions {
		if tr.previousTypeID != "" {
			current = tr.previousTypeID
			break
		}
	}
	for _, tr := range scope.transitions {
		if tr.revision < 1 || tr.typeID == "" {
			continue
		}
		if revision < tr.revision {
			break
		}
		current = tr.typeID
	}
	return current
}

func (scope *recordHistoryTypeScope) readability(ctx context.Context, access recordAccess, record workitembiz.Record, typeID string) (recordHistoryTypeReadability, error) {
	if typeID == "" {
		return recordHistoryTypeReadability{}, nil
	}
	if cached, ok := scope.cache[typeID]; ok {
		return cached, nil
	}
	var visibility string
	var rawGroups, rawRules []byte
	err := access.tx.QueryRowContext(ctx, `SELECT visibility, to_jsonb(read_group_ids), visibility_rules FROM entity_types
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		access.actor.TenantID(), access.projectID, typeID).Scan(&visibility, &rawGroups, &rawRules)
	if errors.Is(err, sql.ErrNoRows) {
		result := recordHistoryTypeReadability{}
		scope.cache[typeID] = result
		return result, nil
	}
	if err != nil {
		return recordHistoryTypeReadability{}, err
	}
	var rules []json.RawMessage
	if err := json.Unmarshal(rawRules, &rules); err != nil {
		return recordHistoryTypeReadability{}, err
	}
	// Historical participant or rule-scoped audiences cannot be reconstructed
	// after field and link changes, so non-admins only see project-wide past types.
	if visibility != "project" || len(rules) > 0 {
		result := recordHistoryTypeReadability{readable: false, fields: map[string]bool{}}
		scope.cache[typeID] = result
		return result, nil
	}
	var groups []string
	if err := json.Unmarshal(rawGroups, &groups); err != nil {
		return recordHistoryTypeReadability{}, err
	}
	canReadType, err := access.canReadTypeGroups(ctx, groups, false)
	if err != nil {
		return recordHistoryTypeReadability{}, err
	}
	if !canReadType {
		result := recordHistoryTypeReadability{readable: false, fields: map[string]bool{}}
		scope.cache[typeID] = result
		return result, nil
	}
	probe := record
	probe.TypeID = typeID
	fields, err := access.readableAllRecordFieldIDs(ctx, probe)
	if err != nil {
		return recordHistoryTypeReadability{}, err
	}
	result := recordHistoryTypeReadability{readable: true, fields: fields}
	scope.cache[typeID] = result
	return result, nil
}

func projectRecordHistoryEntry(ctx context.Context, access recordAccess, record workitembiz.Record, readable map[string]bool,
	historyTypes *recordHistoryTypeScope, pinnedHiddenFields map[string]bool, readableComments map[string]bool, entry *workitembiz.RecordHistoryEntry,
) error {
	memberID := access.memberID()
	redactPersonalOpinion := !access.admin && (memberID == "" || entry.Actor.ID != memberID)
	if redactPersonalOpinion {
		entry.Changes = slices.DeleteFunc(entry.Changes, func(change RecordHistoryChange) bool {
			return change.Field == nodeReviewOpinionHistoryField || change.Field == nodeConfirmationOverrideReasonField
		})
	}
	if eventmodel.IsRecordReviewElementEvent(entry.Type) {
		return projectRecordReviewElementHistory(ctx, access, record, entry)
	}
	if entry.Type == eventmodel.RecordReviewIssueRaisedEvent {
		return projectRecordReviewIssueHistory(ctx, access, record, entry)
	}
	entryReadable := readable
	eventTypeReadable := true
	if readable != nil && historyTypes != nil && entry.Type != eventmodel.RecordTypeChangedEvent {
		eventTypeID := historyTypes.typeAt(entry.Revision())
		if eventTypeID != record.TypeID {
			state, err := historyTypes.readability(ctx, access, record, eventTypeID)
			if err != nil {
				return err
			}
			eventTypeReadable, entryReadable = state.readable, state.fields
		}
	}
	if readable != nil && entry.Type != eventmodel.RecordTypeChangedEvent {
		entry.Changes = slices.DeleteFunc(entry.Changes, func(change RecordHistoryChange) bool {
			if change.FieldID == "" {
				return false
			}
			if !eventTypeReadable || !entryReadable[change.FieldID] {
				return true
			}
			switch entry.Type {
			case "work_item.status_changed", "work_item.node_completed":
				return pinnedHiddenFields[change.FieldID]
			default:
				return false
			}
		})
	}
	return projectRecordHistoryData(ctx, access, record, entryReadable, eventTypeReadable, historyTypes, readableComments, redactPersonalOpinion, entry)
}

// History is a display projection. Audit details may acquire additional fields
// independently of the history API, so only display fields can cross this boundary.
var recordHistoryFields = map[string][]string{
	"work_item.created":                               {"typeId", "ownerId", "workflowId", "businessLineId", "displayCode", "origin", "importId"},
	"work_item.updated":                               {"titleChanged", "fieldIds"},
	"work_item.status_changed":                        {"previousStatus", "status"},
	"work_item.workflow_migrated":                     {"previousWorkflowId", "workflowId", "previousStatus", "status", "previousProjectRevision", "projectRevision", "previousSpaceReleaseRevision", "spaceReleaseRevision", "previousDefinitionSource", "definitionTemplateRevision"},
	eventmodel.RecordTypeChangedEvent:                 {"previousTypeId", "typeId", "previousStatus", "status", "statusCategory", "previousWorkflowId", "workflowId", "fieldIds", "droppedFieldIds"},
	"work_item.schedule_changed":                      {"previousSchedule", "schedule"},
	"work_item.assignees_changed":                     {"previousAssigneeIds", "assigneeIds"},
	"task.assignees_changed":                          {"previousAssigneeIds", "assigneeIds"},
	eventmodel.RecordBusinessLineChangedEvent:         {"previousBusinessLineId", "businessLineId"},
	eventmodel.RecordRolesChangedEvent:                {"roleIds"},
	eventmodel.RecordRoleAppearanceChangedEvent:       {"activatedRoleIds", "deactivatedRoleIds"},
	"work_item.archived":                              {"archivedAt"},
	"work_item.restored":                              {"previousArchivedAt"},
	eventmodel.RecordTerminatedEvent:                  {"terminatedAt", "reasonId", "note"},
	eventmodel.RecordResumedEvent:                     {"previousTerminatedAt", "note"},
	eventmodel.RecordFrozenEvent:                      {"frozenAt", "note"},
	eventmodel.RecordUnfrozenEvent:                    {"previousFrozenAt", "note"},
	eventmodel.RecordDeletedEvent:                     {"deletedAt"},
	eventmodel.RecordRecoveredEvent:                   {"previousDeletedAt"},
	eventmodel.RecordPlanBaselineCreatedEvent:         {"baselineId"},
	eventmodel.RecordPlanBaselineDeletedEvent:         {"baselineId"},
	"work_item.linked":                                {"relationId", "sourceId", "targetId"},
	"work_item.unlinked":                              {"relationId", "sourceId", "targetId"},
	"work_item.comment_created":                       {"recordId", "commentId", "commentRevision"},
	"work_item.comment_updated":                       {"recordId", "commentId", "commentRevision"},
	"work_item.comment_deleted":                       {"recordId", "commentId", "commentRevision"},
	eventmodel.RecordCommentMentionedEvent:            {"commentId", "commentRevision", "mentionMemberIds"},
	"work_item.node_activated":                        {"nodeId", "attempt", "workflowId"},
	"work_item.node_confirmed":                        {"nodeId", "attempt", "workflowId", "completed", "conclusionId", "conclusionRevised", "conclusionBlocked"},
	"work_item.node_completed":                        {"nodeId", "attempt", "workflowId", "selectedSuccessorIds", "confirmationOverridden", "completionTrigger", "conclusionId", "conclusionOutcome", "conclusionSource"},
	"work_item.node_returned":                         {"nodeId", "attempt", "workflowId", "targetNodeId", "targetAttempt", "delegated"},
	eventmodel.RecordNodeAssigneesChangedEvent:        {"nodeId", "workflowId"},
	workitemmodel.RecordNodeConfirmationOverrideEvent: {"nodeId", "attempt", "workflowId"},
	"work_item.node_confirmations_revoked":            {"attempts"},
	"work_item.plan_activity_dependencies_updated":    {"setCount", "removeCount"},
	"work_item.task_dependencies_updated":             {"setCount", "removeCount"},
	"work_item.cross_project_plan_dependency_updated": {"operation", "kind"},
}

func projectRecordHistoryData(ctx context.Context, access recordAccess, record workitembiz.Record, readable map[string]bool,
	eventTypeReadable bool, historyTypes *recordHistoryTypeScope, readableComments map[string]bool, redactPersonalOpinion bool, entry *workitembiz.RecordHistoryEntry,
) error {
	fields := recordHistoryFields[entry.Type]
	if len(fields) == 0 || len(entry.Data) == 0 {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	data, err := selectRecordHistoryFields(entry.Data, fields)
	if err != nil {
		return err
	}
	switch entry.Type {
	case "work_item.schedule_changed":
		for _, name := range []string{"previousSchedule", "schedule"} {
			if err := projectRecordHistoryObject(data, name, "startDate", "dueDate", "estimateMinutes"); err != nil {
				return err
			}
		}
	case "work_item.workflow_migrated":
		if err := projectRecordHistoryObject(data, "previousDefinitionSource", "templateRevision"); err != nil {
			return err
		}
	case "work_item.node_confirmed":
		if redactPersonalOpinion {
			delete(data, "conclusionId")
			delete(data, "conclusionRevised")
			delete(data, "conclusionBlocked")
		}
	case "work_item.node_confirmations_revoked":
		if err := projectRecordHistoryObjectSlice(data, "attempts", "nodeId", "attempt"); err != nil {
			return err
		}
	case eventmodel.RecordCommentMentionedEvent:
		var commentID string
		if rawID := data["commentId"]; len(rawID) > 0 {
			if err := json.Unmarshal(rawID, &commentID); err != nil {
				return err
			}
		}
		if commentID == "" || !readableComments[commentID] {
			delete(data, "mentionMemberIds")
		}
	case eventmodel.RecordTypeChangedEvent:
		if readable != nil {
			if err := projectTypeChangedHistoryEntry(ctx, access, record, historyTypes, readable, data, entry); err != nil {
				return err
			}
		}
	case "work_item.created", "work_item.updated":
		if readable != nil {
			if entry.Type == "work_item.created" && !eventTypeReadable {
				delete(data, "typeId")
				delete(data, "workflowId")
			}
			if fieldIDs := data["fieldIds"]; len(fieldIDs) > 0 {
				var ids []string
				if err := json.Unmarshal(fieldIDs, &ids); err != nil {
					return err
				}
				if !eventTypeReadable {
					ids = []string{}
				} else {
					ids = slices.DeleteFunc(ids, func(id string) bool { return !readable[id] })
				}
				data["fieldIds"], _ = json.Marshal(sliceOrEmpty(ids))
			}
			if rawID := data["ownerId"]; len(rawID) > 0 {
				var ownerID string
				if err := json.Unmarshal(rawID, &ownerID); err != nil {
					return err
				}
				if ownerID != "" {
					if err := access.requireVisible(ctx, ownerID); err != nil {
						var domain *errs.Error
						if !errors.As(err, &domain) || domain.Code != "record_not_found" {
							return err
						}
						delete(data, "ownerId")
					}
				}
			}
		}
	}
	entry.Data, err = json.Marshal(data)
	return err
}

func projectTypeChangedHistoryEntry(ctx context.Context, access recordAccess, record workitembiz.Record,
	historyTypes *recordHistoryTypeScope, currentReadable map[string]bool, data map[string]json.RawMessage,
	entry *workitembiz.RecordHistoryEntry,
) error {
	lookup := func(typeKey string) (recordHistoryTypeReadability, error) {
		var typeID string
		if raw := data[typeKey]; len(raw) > 0 {
			_ = json.Unmarshal(raw, &typeID)
		}
		if historyTypes != nil {
			return historyTypes.readability(ctx, access, record, typeID)
		}
		if typeID == record.TypeID {
			return recordHistoryTypeReadability{readable: true, fields: currentReadable}, nil
		}
		probe := &recordHistoryTypeScope{
			currentTypeID: record.TypeID,
			cache:         map[string]recordHistoryTypeReadability{record.TypeID: {readable: true, fields: currentReadable}},
		}
		return probe.readability(ctx, access, record, typeID)
	}
	targetState, err := lookup("typeId")
	if err != nil {
		return err
	}
	prevState, err := lookup("previousTypeId")
	if err != nil {
		return err
	}
	if err := filterHistoryFieldIDsMap(data, "fieldIds", targetState); err != nil {
		return err
	}
	if err := filterHistoryFieldIDsMap(data, "droppedFieldIds", prevState); err != nil {
		return err
	}
	if !prevState.readable {
		delete(data, "previousTypeId")
		delete(data, "previousWorkflowId")
		delete(data, "previousStatus")
	}
	if !targetState.readable {
		delete(data, "typeId")
		delete(data, "workflowId")
		delete(data, "status")
		delete(data, "statusCategory")
	}
	filtered := entry.Changes[:0]
	for _, change := range entry.Changes {
		if change.FieldID != "" {
			if !targetState.readable || !targetState.fields[change.FieldID] {
				continue
			}
			if !prevState.readable || !prevState.fields[change.FieldID] {
				change.Before = nil
			}
		}
		filtered = append(filtered, change)
	}
	entry.Changes = filtered
	return nil
}

func filterHistoryFieldIDsMap(data map[string]json.RawMessage, fieldKey string, state recordHistoryTypeReadability) error {
	rawIDs := data[fieldKey]
	if len(rawIDs) == 0 {
		return nil
	}
	var ids []string
	if err := json.Unmarshal(rawIDs, &ids); err != nil {
		return err
	}
	if !state.readable {
		ids = []string{}
	} else if state.fields != nil {
		ids = slices.DeleteFunc(ids, func(id string) bool { return !state.fields[id] })
	}
	data[fieldKey], _ = json.Marshal(sliceOrEmpty(ids))
	return nil
}

func selectRecordHistoryFields(raw json.RawMessage, fields []string) (map[string]json.RawMessage, error) {
	var details map[string]json.RawMessage
	if err := json.Unmarshal(raw, &details); err != nil {
		return nil, err
	}
	data := make(map[string]json.RawMessage, len(fields))
	for _, field := range fields {
		if value, ok := details[field]; ok {
			data[field] = value
		}
	}
	return data, nil
}

func projectRecordHistoryObject(data map[string]json.RawMessage, field string, allowed ...string) error {
	raw, ok := data[field]
	if !ok || string(raw) == "null" {
		return nil
	}
	item, err := selectRecordHistoryFields(raw, allowed)
	if err != nil {
		return err
	}
	data[field], err = json.Marshal(item)
	return err
}

func projectRecordHistoryObjectSlice(data map[string]json.RawMessage, field string, allowed ...string) error {
	raw, ok := data[field]
	if !ok || string(raw) == "null" {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	projected := make([]map[string]json.RawMessage, 0, len(items))
	for _, item := range items {
		fields, err := selectRecordHistoryFields(item, allowed)
		if err != nil {
			return err
		}
		projected = append(projected, fields)
	}
	var err error
	data[field], err = json.Marshal(projected)
	return err
}

func scanRecordHistoryEntry(row scanner) (workitembiz.RecordHistoryEntry, error) {
	var entry workitembiz.RecordHistoryEntry
	var revision int64
	var changes []byte
	if err := row.Scan(&entry.ID, &entry.Type, &entry.OccurredAt, &entry.Actor.ID, &entry.Actor.Name,
		&entry.Actor.Kind, &entry.Actor.ApplicationID, &entry.Actor.InstallationID, &entry.Actor.AutomationRunID,
		&revision, &entry.Data, &changes); err != nil {
		return workitembiz.RecordHistoryEntry{}, err
	}
	return finishRecordHistoryEntry(entry, revision, changes)
}

func finishRecordHistoryEntry(entry workitembiz.RecordHistoryEntry, revision int64, changes []byte) (workitembiz.RecordHistoryEntry, error) {
	entry.SetRevision(revision)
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
			return workitembiz.RecordHistoryEntry{}, err
		}
	}
	return entry, nil
}

type scannedMultiHistoryRow struct {
	entry           workitembiz.RecordHistoryEntry
	resourceType    string
	resourceID      string
	commentRecordID string
	linkSourceID    string
	linkTargetID    string
}

func scanMultiHistoryRow(row scanner) (scannedMultiHistoryRow, error) {
	var item scannedMultiHistoryRow
	var revision int64
	var changes []byte
	if err := row.Scan(&item.entry.ID, &item.entry.Type, &item.entry.OccurredAt, &item.entry.Actor.ID, &item.entry.Actor.Name,
		&item.entry.Actor.Kind, &item.entry.Actor.ApplicationID, &item.entry.Actor.InstallationID, &item.entry.Actor.AutomationRunID,
		&revision, &item.entry.Data, &changes,
		&item.resourceType, &item.resourceID, &item.commentRecordID, &item.linkSourceID, &item.linkTargetID); err != nil {
		return scannedMultiHistoryRow{}, err
	}
	var err error
	item.entry, err = finishRecordHistoryEntry(item.entry, revision, changes)
	return item, err
}

func isAllowedRecordHistoryEventType(eventType string) bool {
	if _, ok := recordHistoryFields[eventType]; ok {
		return true
	}
	return eventmodel.IsRecordReviewElementEvent(eventType) || eventType == eventmodel.RecordReviewIssueRaisedEvent
}

type recordHistoryQueryPosition struct {
	Scope    string     `json:"scope"`
	At       *time.Time `json:"at,omitempty"`
	ID       string     `json:"id,omitempty"`
	RecordID string     `json:"recordId,omitempty"`
}

func normalizeRecordHistoryQuery(input *workitembiz.RecordHistoryQueryInput) (int, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return 0, err
	}
	if input.RecordIDs != nil {
		if len(input.RecordIDs) == 0 || len(input.RecordIDs) > workitemmodel.MaxRecordHistoryQueryRecords {
			return 0, invalid("invalid_record_history_query", "工作项标识列表须包含 1 至 50 个不重复的有效标识")
		}
		seen := make(map[string]bool, len(input.RecordIDs))
		for _, id := range input.RecordIDs {
			if !workitembiz.ValidWorkItemID(id) || seen[id] {
				return 0, invalid("invalid_record_history_query", "工作项标识列表须包含 1 至 50 个不重复的有效标识")
			}
			seen[id] = true
		}
		input.RecordIDs = slices.Sorted(slices.Values(input.RecordIDs))
	}
	if input.MemberIDs != nil {
		if len(input.MemberIDs) == 0 || len(input.MemberIDs) > workitemmodel.MaxRecordHistoryQueryMembers {
			return 0, invalid("invalid_record_history_query", "成员标识列表须包含 1 至 20 个不重复的有效标识")
		}
		seen := make(map[string]bool, len(input.MemberIDs))
		for _, id := range input.MemberIDs {
			if !workitembiz.ConfigIdentifier.MatchString(id) || seen[id] {
				return 0, invalid("invalid_record_history_query", "成员标识列表须包含 1 至 20 个不重复的有效标识")
			}
			seen[id] = true
		}
		input.MemberIDs = slices.Sorted(slices.Values(input.MemberIDs))
	}
	if input.EventTypes != nil {
		if len(input.EventTypes) == 0 || len(input.EventTypes) > workitemmodel.MaxRecordHistoryQueryEventTypes {
			return 0, invalid("invalid_record_history_query", "事件类型列表须包含 1 至 50 个不重复的有效类型")
		}
		seen := make(map[string]bool, len(input.EventTypes))
		for _, eventType := range input.EventTypes {
			if !isAllowedRecordHistoryEventType(eventType) || seen[eventType] {
				return 0, invalid("invalid_record_history_query", "包含不支持或重复的工作项历史事件类型")
			}
			seen[eventType] = true
		}
		input.EventTypes = slices.Sorted(slices.Values(input.EventTypes))
	}
	if input.From != nil {
		from := input.From.UTC()
		input.From = &from
	}
	if input.To != nil {
		to := input.To.UTC()
		input.To = &to
	}
	if input.From != nil && input.To != nil {
		if input.To.Before(*input.From) || input.To.Sub(*input.From) > workitemmodel.MaxRecordHistoryQueryDays*24*time.Hour {
			return 0, invalid("invalid_record_history_query", "时间范围无效，起止间隔不能超过 366 天")
		}
	}
	return limit, nil
}

func recordHistoryQueryScope(actor workitembiz.Actor, projectID string, input workitembiz.RecordHistoryQueryInput) (string, error) {
	input.Limit, input.Cursor = 0, ""
	raw, err := json.Marshal(struct {
		TenantID, ProjectID, MemberID string
		Query                         workitembiz.RecordHistoryQueryInput
	}{actor.TenantID(), projectID, actor.MemberID(), input})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("record-history-query:v1\x00"), raw...))
	return base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

func decodeRecordHistoryQueryPosition(cursor, scope string) (recordHistoryQueryPosition, error) {
	if cursor == "" {
		return recordHistoryQueryPosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "工作项动态分页标识无效")
	if len(cursor) > 512 {
		return recordHistoryQueryPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return recordHistoryQueryPosition{}, invalidCursor
	}
	var position recordHistoryQueryPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope || position.At == nil || position.At.IsZero() ||
		!workitembiz.ConfigIdentifier.MatchString(position.ID) ||
		(position.RecordID != "" && !workitembiz.ValidWorkItemID(position.RecordID)) {
		return recordHistoryQueryPosition{}, invalidCursor
	}
	return position, nil
}

func recordHistoryUpdatedEntryVisible(raw json.RawMessage, readable map[string]bool) bool {
	if readable == nil {
		return true
	}
	var details map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &details) != nil {
		return true
	}
	if titleChanged, ok := details["titleChanged"]; !ok || string(titleChanged) != "false" {
		return true
	}
	var fieldIDs []string
	if rawFields, ok := details["fieldIds"]; ok && json.Unmarshal(rawFields, &fieldIDs) == nil {
		for _, id := range fieldIDs {
			if readable[id] {
				return true
			}
		}
	}
	return false
}

// QueryRecordHistory returns one cursor-paginated page of audit history entries
// across multiple or all readable work items in a project, applying the exact
// same visibility and redaction rules as RecordHistory with bounded audit work.
func (s *Service) QueryRecordHistory(
	ctx context.Context,
	actor workitembiz.Actor,
	projectID string,
	input workitembiz.RecordHistoryQueryInput,
) (workitembiz.RecordHistoryQueryPage, error) {
	if actor.IsApplication() {
		return workitembiz.RecordHistoryQueryPage{}, applicationOperationForbidden()
	}
	limit, err := normalizeRecordHistoryQuery(&input)
	if err != nil {
		return workitembiz.RecordHistoryQueryPage{}, err
	}
	scope, err := recordHistoryQueryScope(actor, projectID, input)
	if err != nil {
		return workitembiz.RecordHistoryQueryPage{}, err
	}
	position, err := decodeRecordHistoryQueryPosition(input.Cursor, scope)
	if err != nil {
		return workitembiz.RecordHistoryQueryPage{}, err
	}
	page := workitembiz.RecordHistoryQueryPage{Items: []workitembiz.RecordHistoryQueryEntry{}}
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_history.read")
		if err != nil {
			return err
		}
		visibleRecordsQuery := `SELECT r.id::text FROM records r
			WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.id = ANY($3::uuid[]) AND ` +
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)
		loadVisibleRecords := func(ids []string) (map[string]bool, []string, error) {
			if len(ids) == 0 {
				return map[string]bool{}, nil, nil
			}
			rows, err := tx.QueryContext(ctx, visibleRecordsQuery, actor.TenantID(), projectID, ids, actor.MemberID(), access.admin)
			list, err := scanRows(rows, err, func(row scanner) (string, error) {
				var id string
				err := row.Scan(&id)
				return id, err
			})
			if err != nil {
				return nil, nil, err
			}
			set := make(map[string]bool, len(list))
			for _, id := range list {
				set[id] = true
			}
			return set, list, nil
		}

		var requestedVisible map[string]bool
		var scanned []scannedMultiHistoryRow
		inclusive := position.RecordID != ""
		if input.RecordIDs != nil {
			var visibleList []string
			requestedVisible, visibleList, err = loadVisibleRecords(input.RecordIDs)
			if err != nil || len(visibleList) == 0 {
				return err
			}
			rows, err := tx.QueryContext(ctx, recordHistoryMultiByRecordsSQL,
				actor.TenantID(), projectID, visibleList, position.At, position.ID, inclusive,
				input.From, input.To, input.MemberIDs, input.EventTypes, maxRecordHistoryScanRows+1)
			scanned, err = scanRows(rows, err, scanMultiHistoryRow)
			if err != nil {
				return err
			}
		} else {
			rows, err := tx.QueryContext(ctx, recordHistoryMultiByProjectSQL,
				actor.TenantID(), projectID, position.At, position.ID, inclusive,
				input.From, input.To, input.MemberIDs, input.EventTypes, maxRecordHistoryScanRows+1)
			scanned, err = scanRows(rows, err, scanMultiHistoryRow)
			if err != nil {
				return err
			}
		}
		hasMoreAuditRows := len(scanned) > maxRecordHistoryScanRows
		if hasMoreAuditRows {
			scanned = scanned[:maxRecordHistoryScanRows]
		}
		if len(scanned) == 0 {
			return nil
		}

		// Batch-verify record visibility for project-wide scans and link endpoint visibility for link rows.
		visibleRecords := requestedVisible
		var linkEventIDs []string
		if visibleRecords == nil {
			candidateSet := make(map[string]bool)
			var candidateIDs []string
			for _, row := range scanned {
				switch row.resourceType {
				case "work_item":
					if workitembiz.ValidWorkItemID(row.resourceID) && !candidateSet[row.resourceID] {
						candidateSet[row.resourceID] = true
						candidateIDs = append(candidateIDs, row.resourceID)
					}
				case "record_comment":
					if workitembiz.ValidWorkItemID(row.commentRecordID) && !candidateSet[row.commentRecordID] {
						candidateSet[row.commentRecordID] = true
						candidateIDs = append(candidateIDs, row.commentRecordID)
					}
				case "record_link":
					linkEventIDs = append(linkEventIDs, row.entry.ID)
				}
			}
			visibleRecords, _, err = loadVisibleRecords(candidateIDs)
			if err != nil {
				return err
			}
		} else {
			for _, row := range scanned {
				if row.resourceType == "record_link" {
					linkEventIDs = append(linkEventIDs, row.entry.ID)
				}
			}
		}

		visibleLinks := make(map[string]bool, len(linkEventIDs))
		if len(linkEventIDs) != 0 {
			linkQuery := recordHistoryLinkCheckHead +
				authzsql.RowVisible(authzsql.Table("source"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted) +
				` AND ` + authzsql.RowVisible(authzsql.Table("target"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted) +
				recordHistoryLinkCheckMid +
				authzsql.FieldReadable(authzsql.Table("target"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Ref("false")) +
				recordHistoryLinkCheckTail
			rows, err := tx.QueryContext(ctx, linkQuery, actor.TenantID(), projectID, actor.MemberID(), access.admin, linkEventIDs)
			ids, err := scanRows(rows, err, func(row scanner) (string, error) {
				var id string
				err := row.Scan(&id)
				return id, err
			})
			if err != nil {
				return err
			}
			for _, id := range ids {
				visibleLinks[id] = true
			}
		}

		type loadedRecord struct {
			record   workitembiz.Record
			readable map[string]bool
		}
		records := make(map[string]*loadedRecord)
		loadRecord := func(recordID string) (*loadedRecord, error) {
			if cached, ok := records[recordID]; ok {
				return cached, nil
			}
			rec, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, recordID)
			if err != nil {
				return nil, err
			}
			readable, err := access.readableAllRecordFieldIDs(ctx, rec)
			if err != nil {
				return nil, err
			}
			cached := &loadedRecord{record: rec, readable: readable}
			records[recordID] = cached
			return cached, nil
		}

		collected := make([]workitembiz.RecordHistoryQueryEntry, 0, limit+1)
		hitLimit := false
		var nextPosition *recordHistoryQueryPosition
		for _, row := range scanned {
			var targetRecordIDs []string
			switch row.resourceType {
			case "work_item":
				if visibleRecords[row.resourceID] {
					targetRecordIDs = []string{row.resourceID}
				}
			case "record_comment":
				if visibleRecords[row.commentRecordID] {
					targetRecordIDs = []string{row.commentRecordID}
				}
			case "record_link":
				if !visibleLinks[row.entry.ID] {
					continue
				}
				if row.linkSourceID != "" && (requestedVisible == nil || requestedVisible[row.linkSourceID]) {
					targetRecordIDs = append(targetRecordIDs, row.linkSourceID)
				}
				if row.linkTargetID != "" && row.linkTargetID != row.linkSourceID && (requestedVisible == nil || requestedVisible[row.linkTargetID]) {
					targetRecordIDs = append(targetRecordIDs, row.linkTargetID)
				}
				if len(targetRecordIDs) == 2 && targetRecordIDs[0] < targetRecordIDs[1] {
					targetRecordIDs[0], targetRecordIDs[1] = targetRecordIDs[1], targetRecordIDs[0]
				}
			}
			for _, recID := range targetRecordIDs {
				if inclusive && row.entry.ID == position.ID && recID >= position.RecordID {
					continue
				}
				if row.resourceType == "work_item" && row.entry.Type == "work_item.updated" && !access.admin {
					state, err := loadRecord(recID)
					if err != nil {
						return err
					}
					if !recordHistoryUpdatedEntryVisible(row.entry.Data, state.readable) {
						continue
					}
				}
				// Clone Changes slice when a link row emits for both endpoints so projections stay independent.
				entry := row.entry
				if len(targetRecordIDs) > 1 && len(entry.Changes) != 0 {
					entry.Changes = slices.Clone(entry.Changes)
				}
				collected = append(collected, workitembiz.RecordHistoryQueryEntry{
					RecordHistoryEntry: entry,
					RecordID:           recID,
				})
				if len(collected) > limit {
					last := collected[limit-1]
					next := collected[limit]
					collected = collected[:limit]
					at := last.OccurredAt
					pos := recordHistoryQueryPosition{Scope: scope, At: &at, ID: last.ID}
					if next.ID == last.ID {
						pos.RecordID = last.RecordID
					}
					nextPosition = &pos
					hitLimit = true
					break
				}
			}
			if hitLimit {
				break
			}
		}
		if !hitLimit && hasMoreAuditRows {
			lastScanned := scanned[len(scanned)-1]
			at := lastScanned.entry.OccurredAt
			nextPosition = &recordHistoryQueryPosition{Scope: scope, At: &at, ID: lastScanned.entry.ID}
		}

		// Project collected entries per record using the exact same helpers as RecordHistory.
		indicesByRecord := make(map[string][]int)
		var recordOrder []string
		for i, item := range collected {
			if _, seen := indicesByRecord[item.RecordID]; !seen {
				recordOrder = append(recordOrder, item.RecordID)
			}
			indicesByRecord[item.RecordID] = append(indicesByRecord[item.RecordID], i)
		}
		for _, recID := range recordOrder {
			state, err := loadRecord(recID)
			if err != nil {
				return err
			}
			indices := indicesByRecord[recID]
			entries := make([]workitembiz.RecordHistoryEntry, len(indices))
			for j, idx := range indices {
				entries[j] = collected[idx].RecordHistoryEntry
			}
			var pinnedHiddenFields map[int64]map[string]bool
			var historyTypes *recordHistoryTypeScope
			if state.readable != nil {
				pinnedHiddenFields, err = recordHistoryPinnedHiddenFields(ctx, access, state.record, entries)
				if err != nil {
					return err
				}
				historyTypes, err = loadRecordHistoryTypeScope(ctx, access, state.record, state.readable)
				if err != nil {
					return err
				}
			}
			readableComments, err := recordHistoryReadableComments(ctx, access, state.record.ID, entries)
			if err != nil {
				return err
			}
			for j, idx := range indices {
				if err := projectRecordHistoryEntry(ctx, access, state.record, state.readable, historyTypes,
					pinnedHiddenFields[entries[j].Revision()], readableComments, &entries[j]); err != nil {
					return err
				}
				collected[idx].RecordHistoryEntry = entries[j]
			}
		}

		page.Items = collected
		if nextPosition != nil {
			encoded, err := json.Marshal(*nextPosition)
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
		}
		return nil
	})
	return page, err
}

func projectRecordReviewElementHistory(ctx context.Context, access recordAccess, source workitembiz.Record, entry *workitembiz.RecordHistoryEntry) error {
	var data struct {
		WorkflowID    string `json:"workflowId"`
		NodeID        string `json:"nodeId"`
		DeliverableID string `json:"deliverableId,omitempty"`
	}
	if json.Unmarshal(entry.Data, &data) != nil || !workitembiz.ValidWorkItemID(data.DeliverableID) ||
		!workitembiz.ConfigIdentifier.MatchString(data.WorkflowID) || !workitembiz.ConfigIdentifier.MatchString(data.NodeID) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	var pinnedNode, currentNode []byte
	var deleted bool
	err := access.tx.QueryRowContext(ctx, `SELECT origin_node.item, current_node.item, child.deleted_at IS NOT NULL
		FROM record_plan_generated_deliverables binding
		JOIN records source ON (source.tenant_id,source.project_id,source.id)=(binding.tenant_id,binding.project_id,binding.source_id)
		JOIN records child ON (child.tenant_id,child.project_id,child.id)=(binding.tenant_id,binding.project_id,binding.deliverable_id)
		JOIN project_record_flows origin ON (origin.tenant_id,origin.project_id,origin.type_id,origin.config_revision,origin.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,binding.source_config_revision,binding.source_workflow_id)
		JOIN LATERAL (SELECT item FROM jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) origin_node ON true
		LEFT JOIN project_record_flows current_flow ON (current_flow.tenant_id,current_flow.project_id,current_flow.type_id,current_flow.config_revision,current_flow.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,source.flow_config_revision,source.flow_key)
			AND current_flow.flow_key=binding.source_workflow_id
		LEFT JOIN LATERAL (SELECT item FROM jsonb_array_elements(current_flow.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) current_node ON true
		WHERE (binding.tenant_id,binding.project_id,binding.source_id,binding.deliverable_id,binding.source_workflow_id,binding.source_node_id)
			=($1,$2,$3,$4,$5,$6) AND binding.element_key<>''`, access.actor.TenantID(), access.projectID, source.ID,
		data.DeliverableID, data.WorkflowID, data.NodeID).Scan(&pinnedNode, &currentNode, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	if err != nil {
		return err
	}
	visible, err := canReadReviewHistoryNodes(ctx, access, source.ID, pinnedNode, currentNode)
	if err != nil {
		return err
	}
	if !visible {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	visible, err = canReadReviewHistoryRecord(ctx, access, data.DeliverableID, deleted)
	if err != nil {
		return err
	}
	if !visible {
		data.DeliverableID = ""
	}
	entry.Data, err = json.Marshal(data)
	return err
}

func projectRecordReviewIssueHistory(ctx context.Context, access recordAccess, source workitembiz.Record, entry *workitembiz.RecordHistoryEntry) error {
	var data recordReviewIssueEventData
	if json.Unmarshal(entry.Data, &data) != nil || !workitembiz.ValidWorkItemID(data.IssueRecordID) ||
		!workitembiz.ConfigIdentifier.MatchString(data.WorkflowID) || !workitembiz.ConfigIdentifier.MatchString(data.NodeID) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	var pinnedNode, currentNode []byte
	var deleted bool
	err := access.tx.QueryRowContext(ctx, `SELECT origin_node.item, current_node.item, issue.deleted_at IS NOT NULL
		FROM record_review_issues binding
		JOIN records source ON (source.tenant_id,source.project_id,source.id)=(binding.tenant_id,binding.project_id,binding.source_record_id)
		JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(binding.tenant_id,binding.project_id,binding.issue_record_id)
		JOIN project_record_flows origin ON (origin.tenant_id,origin.project_id,origin.type_id,origin.config_revision,origin.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,binding.source_flow_config_revision,binding.source_workflow_id)
		JOIN LATERAL (SELECT item FROM jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) origin_node ON true
		LEFT JOIN project_record_flows current_flow ON (current_flow.tenant_id,current_flow.project_id,current_flow.type_id,current_flow.config_revision,current_flow.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,source.flow_config_revision,source.flow_key)
			AND current_flow.flow_key=binding.source_workflow_id
		LEFT JOIN LATERAL (SELECT item FROM jsonb_array_elements(current_flow.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) current_node ON true
		WHERE (binding.tenant_id,binding.project_id,binding.source_record_id,binding.issue_record_id,binding.source_workflow_id,binding.source_node_id)
			=($1,$2,$3,$4,$5,$6)`, access.actor.TenantID(), access.projectID, source.ID,
		data.IssueRecordID, data.WorkflowID, data.NodeID).Scan(&pinnedNode, &currentNode, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	if err != nil {
		return err
	}
	visible, err := canReadReviewHistoryNodes(ctx, access, source.ID, pinnedNode, currentNode)
	if err != nil {
		return err
	}
	if !visible {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	visible, err = canReadReviewHistoryRecord(ctx, access, data.IssueRecordID, deleted)
	if err != nil {
		return err
	}
	if !visible {
		entry.Data, err = json.Marshal(map[string]string{"workflowId": data.WorkflowID, "nodeId": data.NodeID})
		return err
	}
	entry.Data, err = json.Marshal(data)
	return err
}

func canReadReviewHistoryNodes(ctx context.Context, access recordAccess, sourceID string, pinnedNode, currentNode []byte) (bool, error) {
	for _, raw := range [][]byte{pinnedNode, currentNode} {
		if len(raw) == 0 {
			continue
		}
		var node configmodel.ProjectWorkflowNode
		if err := json.Unmarshal(raw, &node); err != nil {
			return false, err
		}
		visible, err := memberNotificationNodeLinkVisible(ctx, access, sourceID, node)
		var problem *errs.Error
		if errors.As(err, &problem) && problem.Code == "record_not_found" {
			return false, nil
		}
		if err != nil || !visible {
			return false, err
		}
	}
	return true, nil
}

func canReadReviewHistoryRecord(ctx context.Context, access recordAccess, recordID string, deleted bool) (bool, error) {
	if deleted {
		return followerRecycleLinkVisible(ctx, access, recordID)
	}
	err := access.checkRecordVisibility(ctx, recordID, authzsql.NotDeleted)
	var problem *errs.Error
	if errors.As(err, &problem) && problem.Code == "record_not_found" {
		return false, nil
	}
	return err == nil, err
}

func followerRecycleLinkVisible(ctx context.Context, access recordAccess, recordID string) (bool, error) {
	if access.admin || !access.projectEditor {
		return access.admin, nil
	}
	if err := access.checkRecordVisibility(ctx, recordID, authzsql.Deleted); err != nil {
		var denied *errs.Error
		if errors.As(err, &denied) && (denied.Status == 403 || denied.Status == 404) {
			return false, nil
		}
		return false, err
	}
	record, err := scanFullRecord(access.tx.QueryRowContext(ctx, recordQuery+`
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted),
		access.actor.TenantID(), access.projectID, recordID))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = access.requireRecordRecycleAction(ctx, record, recordRecoverAction, false)
	var denied *errs.Error
	if errors.As(err, &denied) && (denied.Status == 403 || denied.Status == 404) {
		return false, nil
	}
	return err == nil, err
}

func (access recordAccess) requireRecordRecycleAction(ctx context.Context, record workitembiz.Record, operation string, batch bool) error {
	if access.admin {
		return nil
	}
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	rule := action.policy.Delete
	if operation == recordRecoverAction {
		rule = action.policy.Recover
	}
	if batch {
		err = action.require(ctx, access, record, action.policy.BatchUpdate, access.writing)
	}
	if err == nil {
		if rule == nil {
			err = recordActionForbidden()
		} else {
			err = action.require(ctx, access, record, rule, access.writing)
		}
	}
	var denied *errs.Error
	if operation == recordRecoverAction && errors.As(err, &denied) && denied.Code == "record_action_forbidden" {
		return invisibleRecord()
	}
	return err
}

func memberNotificationNodeLinkVisible(ctx context.Context, access recordAccess, recordID string, node configmodel.ProjectWorkflowNode) (bool, error) {
	if !node.Restricted || access.admin {
		return true, nil
	}
	if !access.projectEditor {
		return false, nil
	}
	record, err := findFullRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
	if err != nil {
		return false, err
	}
	manages, err := canManageRestrictedRecordNode(ctx, access, record)
	if err != nil || manages {
		return manages, err
	}
	var explicit []string
	if effectiveNodeAssigneeMode(node) != nodeAssigneeModeRoleLinked {
		sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
		if err != nil {
			return false, err
		}
		explicit = sets[node.ID]
	}
	assignees, _, err := resolveRecordNodeAssigneesWithReady(ctx, access.tx, access.actor.TenantID(), access.projectID,
		recordID, record.RoleAssignments, node, explicit)
	return assignees[access.actor.MemberID()], err
}

func canManageRestrictedRecordNode(ctx context.Context, access recordAccess, record workitembiz.Record) (bool, error) {
	if access.admin {
		return true, nil
	}
	role, err := resolveBusinessLineNodeGrant(ctx, access, record)
	return role == businessLineNodeSuperAdmin, err
}

func resolveBusinessLineNodeGrant(ctx context.Context, access recordAccess, record workitembiz.Record) (string, error) {
	if record.BusinessLineID == "" || record.ArchivedAt != nil || (!access.admin && !access.projectEditor) || access.actor.IsApplication() {
		return "", nil
	}
	if access.writing {
		// Project writes already hold the project lock. Lock only the directory
		// row here so a grant revocation or lineage update serializes with use.
		var revision int64
		err := access.tx.QueryRowContext(ctx, `SELECT directory.revision FROM space_business_line_directories directory
			JOIN projects project ON (project.tenant_id, project.space_id) = (directory.tenant_id, directory.space_id)
			WHERE (project.tenant_id, project.id) = ($1, $2) FOR SHARE OF directory`, access.actor.TenantID(), access.projectID).Scan(&revision)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
	}
	var role string
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE ancestors(space_id, id, parent_id, active, depth) AS (
		SELECT line.space_id, line.id, line.parent_id, line.active, 1
		FROM records record
		JOIN projects project ON (project.tenant_id, project.id, project.space_id)
			= (record.tenant_id, record.project_id, record.business_line_space_id)
		JOIN space_business_lines line ON (line.tenant_id, line.space_id, line.id)
			= (record.tenant_id, project.space_id, record.business_line_id)
		WHERE (record.tenant_id, record.project_id, record.id, record.business_line_id) = ($1, $2, $3, $4)
			AND record.archived_at IS NULL
		UNION ALL
		SELECT parent.space_id, parent.id, parent.parent_id, parent.active, child.depth + 1
		FROM ancestors child
		JOIN space_business_lines parent ON (parent.tenant_id, parent.space_id, parent.id) = ($1, child.space_id, child.parent_id)
		WHERE child.depth < $6
	)
	SELECT COALESCE((
		SELECT grant_entry.role FROM ancestors line
		JOIN space_business_line_node_grants grant_entry ON (grant_entry.tenant_id, grant_entry.space_id, grant_entry.business_line_id, grant_entry.member_id)
			= ($1, line.space_id, line.id, $5)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (grant_entry.tenant_id, grant_entry.member_id)
		WHERE (line.depth = 1 OR grant_entry.include_descendants) AND member.disabled_at IS NULL
			AND (SELECT bool_and(active) AND bool_or(parent_id IS NULL) FROM ancestors)
		ORDER BY (grant_entry.role = 'super_admin') DESC LIMIT 1
	), '')`, access.actor.TenantID(), access.projectID, record.ID, record.BusinessLineID, access.memberID(), definitionmodel.MaxBusinessLineDepth).Scan(&role)
	return role, err
}

const activeRecordNodeEditorSQL = `pm.role IN ('admin','editor') AND m.disabled_at IS NULL`

func loadRecordNodeAssigneeSets(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (map[string][]string, error) {
	type assignment struct{ nodeID, memberID string }
	rows, err := tx.QueryContext(ctx, `SELECT owner.node_id,owner.member_id FROM record_node_assignees owner JOIN records r
		ON (r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
		 = (owner.tenant_id,owner.project_id,owner.record_id,owner.type_id,owner.flow_config_revision,owner.flow_key)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenantID, projectID, recordID)
	items, err := scanRows(rows, err, func(row scanner) (assignment, error) {
		var entry assignment
		err := row.Scan(&entry.nodeID, &entry.memberID)
		return entry, err
	})
	if err != nil {
		return nil, err
	}
	sets := make(map[string][]string)
	for _, row := range items {
		sets[row.nodeID] = append(sets[row.nodeID], row.memberID)
	}
	for _, members := range sets {
		slices.Sort(members)
	}
	return sets, nil
}

func recordNodeProjectEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND ($3::text[] IS NULL OR pm.member_id=ANY($3))
		AND `+activeRecordNodeEditorSQL, tenantID, projectID, memberIDs)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func resolveRecordNodeAssigneesWithReady(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, roles map[string][]string,
	node configmodel.ProjectWorkflowNode, explicit []string) (map[string]bool, bool, error) {
	mode := effectiveNodeAssigneeMode(node)
	selected := explicit
	if mode == nodeAssigneeModeRoleLinked {
		selected = nil
		for _, role := range node.RoleIDs {
			selected = append(selected, roles[role]...)
		}
	}
	if node.Completion == automaticNodeCompletion || len(selected) == 0 {
		return nil, false, nil
	}
	var editors []string
	var err error
	if mode == nodeAssigneeModeRoleLinked {
		editors, err = recordNodeProjectEditors(ctx, tx, tenantID, projectID, selected)
	} else {
		editors, err = recordNodeAssignableEditors(ctx, tx, tenantID, projectID, recordID, selected)
	}
	if err != nil {
		return nil, false, err
	}
	eligible := workitemmodel.RecordNodeAssigneesFromEditors(roles, node, explicit, editors)
	return eligible, workitemmodel.RecordNodeAssigneesReady(node, roles, eligible), nil
}

func containsNodeRole(roles []string, assignments map[string][]string, memberID string) bool {
	return slices.ContainsFunc(roles, func(id string) bool { return slices.Contains(assignments[id], memberID) })
}
