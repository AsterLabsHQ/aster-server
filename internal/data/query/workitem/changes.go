package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	// recordChangeEvents bounds the events of one answer.
	recordChangeEvents = 1000
	// maxRecordChangeLag bounds how far a caller can be behind. Reading the
	// data again is then cheaper than reading every change.
	maxRecordChangeLag = 20_000
	maxWatchedRecords  = 500
)

// recordChangeCursor is the last event of a project that a caller has seen. The
// event identifier tells a restored database from the one that issued it.
type recordChangeCursor struct {
	Project  string `json:"p"`
	Sequence int64  `json:"s"`
	Event    string `json:"e,omitempty"`
}

func (cursor recordChangeCursor) encode() (string, error) {
	raw, err := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeRecordChangeCursor(value, projectID string) (recordChangeCursor, error) {
	var cursor recordChangeCursor
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Project != projectID || cursor.Sequence < 0 ||
		(cursor.Sequence == 0) != (cursor.Event == "") {
		return recordChangeCursor{}, errs.Invalid("invalid_cursor", "变更游标无效")
	}
	return cursor, nil
}

func recordChangeCursorExpired() error {
	return errs.New(410, "record_change_cursor_expired", "变更游标已失效，请重新读取数据并取得新的游标")
}

type recordChangeEvent struct {
	sequence     int64
	id           string
	resourceType string
	resourceID   string
	details      []byte
}

// recordIDs names the work items that an event is about. Identifiers of other
// projects are harmless, because the caller reads the items of one project.
func (event recordChangeEvent) recordIDs() ([]string, error) {
	switch event.resourceType {
	case "work_item", "work_item_plan":
		return []string{event.resourceID}, nil
	case "record_comment", "record_link", "cross_space_link", "work_item_node_task", "work_time_entry", "task_template_application":
	default:
		return nil, nil
	}
	var details struct {
		RecordID       string   `json:"recordId"`
		OwnerID        string   `json:"ownerId"`
		WorkItemID     string   `json:"workItemId"`
		ParentID       string   `json:"parentId"`
		SourceID       string   `json:"sourceId"`
		TargetID       string   `json:"targetId"`
		SourceRecordID string   `json:"sourceRecordId"`
		TargetRecordID string   `json:"targetRecordId"`
		TaskIDs        []string `json:"taskIds"`
	}
	if err := json.Unmarshal(event.details, &details); err != nil {
		return nil, err
	}
	ids := append(details.TaskIDs, details.RecordID, details.OwnerID, details.WorkItemID, details.ParentID,
		details.SourceID, details.TargetID, details.SourceRecordID, details.TargetRecordID)
	return slices.DeleteFunc(ids, func(id string) bool { return !ValidWorkItemID(id) }), nil
}

// RecordChanges lists the work items that changed after a cursor, in commit
// order. Without a cursor it only returns where the next call starts.
func (s *Service) RecordChanges(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordChangeInput) (workitemquery.RecordChangePage, error) {
	if s == nil || s.tx == nil {
		return workitemquery.RecordChangePage{}, platformdb.ErrNilDB
	}
	if !validRecordIDs(input.RecordIDs, maxWatchedRecords) {
		return workitemquery.RecordChangePage{}, errs.Invalid("invalid_record_changes", "一次最多核对 500 条工作项，并且不能重复")
	}
	page := workitemquery.RecordChangePage{Items: []workitemquery.RecordSelectionItem{}, UnavailableIDs: []string{}}
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, configRevision, err := authorizeProjectRead(ctx, tx, caller, projectID)
		if err != nil {
			return err
		}
		if configRevision == 0 {
			return errs.Conflict("project_unpublished", "项目配置尚未发布")
		}
		page.ConfigRevision = configRevision
		cursor, changed, err := access.readRecordChanges(ctx, input.Cursor, &page)
		if err != nil {
			return err
		}
		if page.Cursor, err = cursor.encode(); err != nil {
			return err
		}
		revisions, err := access.loadWorkItemRevisions(ctx, changed)
		if err != nil {
			return err
		}
		for _, id := range changed {
			if revision := revisions[id]; revision != "" {
				page.Items = append(page.Items, workitemquery.RecordSelectionItem{ID: id, WorkItemRevision: revision})
			}
		}
		page.UnavailableIDs, err = access.unavailableRecords(ctx, input.RecordIDs)
		return err
	})
	if err != nil {
		return workitemquery.RecordChangePage{}, err
	}
	return page, nil
}

// readRecordChanges returns the next cursor and the changed items by their last
// change. Another member's change that is not visible also moves the cursor.
func (access readAccess) readRecordChanges(ctx context.Context, value string, page *workitemquery.RecordChangePage) (recordChangeCursor, []string, error) {
	head := recordChangeCursor{Project: access.projectID}
	err := access.tx.QueryRowContext(ctx, `SELECT q.stream_sequence, q.event_id FROM event_relay_queue q
		WHERE (q.tenant_id, q.scope_kind, q.scope_id) = ($1, 'project', $2)
		ORDER BY q.stream_sequence DESC LIMIT 1`, access.tenantID(), access.projectID).Scan(&head.Sequence, &head.Event)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return recordChangeCursor{}, nil, err
	}
	if value == "" {
		return head, nil, nil
	}
	cursor, err := decodeRecordChangeCursor(value, access.projectID)
	if err != nil || cursor == head {
		return cursor, nil, err
	}
	if cursor.Sequence >= head.Sequence || head.Sequence-cursor.Sequence > maxRecordChangeLag {
		return recordChangeCursor{}, nil, recordChangeCursorExpired()
	}
	// The row of the cursor itself comes first and proves that the stream is the
	// one the cursor was issued for.
	rows, err := access.tx.QueryContext(ctx, `SELECT q.stream_sequence, q.event_id, event.resource_type, event.resource_id, event.details
		FROM event_relay_queue q JOIN audit_events event ON event.id = q.event_id
		WHERE (q.tenant_id, q.scope_kind, q.scope_id) = ($1, 'project', $2) AND q.stream_sequence >= $3
		ORDER BY q.stream_sequence LIMIT $4`,
		access.tenantID(), access.projectID, max(cursor.Sequence, 1), recordChangeEvents+2)
	if err != nil {
		return recordChangeCursor{}, nil, err
	}
	events, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordChangeEvent, error) {
		var event recordChangeEvent
		err := row.Scan(&event.sequence, &event.id, &event.resourceType, &event.resourceID, &event.details)
		return event, err
	})
	if err != nil {
		return recordChangeCursor{}, nil, err
	}
	if cursor.Sequence > 0 {
		if len(events) == 0 || events[0].sequence != cursor.Sequence || events[0].id != cursor.Event {
			return recordChangeCursor{}, nil, recordChangeCursorExpired()
		}
		events = events[1:]
	}
	if len(events) > recordChangeEvents {
		events, page.HasMore = events[:recordChangeEvents], true
	}
	var changed []string
	seen := make(map[string]bool)
	for _, event := range slices.Backward(events) {
		ids, err := event.recordIDs()
		if err != nil {
			return recordChangeCursor{}, nil, err
		}
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				changed = append(changed, id)
			}
		}
	}
	slices.Reverse(changed)
	if len(events) > 0 {
		last := events[len(events)-1]
		cursor.Sequence, cursor.Event = last.sequence, last.id
	}
	return cursor, changed, nil
}

// unavailableRecords returns the items that the caller can no longer read as
// active items: archived, deleted, moved out of reach, or never readable.
func (access readAccess) unavailableRecords(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return []string{}, nil
	}
	memberID, _, _ := subjectIdentityParts(access.caller.Subject)
	rows, err := access.tx.QueryContext(ctx, `SELECT watched.id::text FROM unnest($3::uuid[]) WITH ORDINALITY AS watched(id, place)
		WHERE NOT EXISTS (SELECT 1 FROM records r WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, watched.id)
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`)
		ORDER BY watched.place`, access.tenantID(), access.projectID, ids, memberID, access.admin)
	if err != nil {
		return nil, err
	}
	unavailable, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if unavailable == nil {
		unavailable = []string{}
	}
	return unavailable, err
}
