package eventkit

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// SpaceOutboxEntry describes a space event whose audit row has already been
// written in the same transaction.
type SpaceOutboxEntry struct {
	EventID       string
	TenantID      string
	SpaceID       string
	EventType     string
	SchemaVersion int
	Payload       json.RawMessage
	OccurredAt    time.Time
}

// AppendSpaceEventOutbox joins the caller's space audit transaction.
func AppendSpaceEventOutbox(ctx context.Context, tx *sql.Tx, event SpaceOutboxEntry) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO space_event_outbox
		(event_id, tenant_id, space_id, event_type, schema_version, payload, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		event.EventID, event.TenantID, event.SpaceID, event.EventType, event.SchemaVersion, string(event.Payload), event.OccurredAt)
	return err
}

const CrossSpaceLinkEventTypesSQL = `('work_item.cross_space_linked', 'work_item.cross_space_unlinked')`

const CustomerSnapshotRequiredEventTypesSQL = `('project.config_published',
	'work_item.linked', 'work_item.unlinked', 'work_item.cross_space_linked', 'work_item.cross_space_unlinked',
	'` + RecordBusinessLineChangedEvent + `', '` + RecordNodeAssigneesChangedEvent + `', '` + RecordAssigneesChangedEvent + `', '` + RecordRolesChangedEvent + `',
	'` + RecordFollowedEvent + `', '` + RecordUnfollowedEvent + `', '` + RecordCommentMentionedEvent + `',
	'` + RecordDeletedEvent + `', '` + RecordRecoveredEvent + `',
	'` + RecordReviewElementTrimmedEvent + `', '` + RecordReviewElementAddedEvent + `', '` + RecordReviewIssueRaisedEvent + `')`

// New configuration, link, and work item signals require an emit-time customer snapshot.
// Earlier public work-item events retain their fallback to the original outbox envelope.
const CustomerOutboxSnapshotSQL = `CASE WHEN o.event_type IN ` + CustomerSnapshotRequiredEventTypesSQL + ` THEN
	CASE WHEN o.customer_payload->'event_id' = to_jsonb(o.event_id) THEN o.customer_payload END
	ELSE COALESCE(o.customer_payload, o.payload) END`

// Automation is project-scoped and does not consume cross-space link signals.
const CustomerOutboxPayloadSQL = `CASE WHEN o.customer_visible AND o.event_type NOT IN ` + CrossSpaceLinkEventTypesSQL + ` THEN
	project_customer_event(o.tenant_id, o.project_id, o.event_type, ` + CustomerOutboxSnapshotSQL + `) END`
