package workitem

import (
	"bytes"
	"context"
	"crypto/sha256"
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

// The anchor identifies a stream position without disclosing internal sequence numbers.
const recordChangeAnchorSQL = `sha256(convert_to($3::text || ':' || q.stream_sequence::text || ':' || q.event_id, 'UTF8'))`

type recordChangeCursor struct {
	Version int    `json:"v"`
	Scope   string `json:"scope"`
	Anchor  []byte `json:"anchor,omitempty"`
}

func encodeRecordChangeCursor(scope string, anchor []byte) (string, error) {
	fingerprint := recordQueryChecksum(append([]byte("changes:"+scope+":"), anchor...))
	raw, err := json.Marshal(recordChangeCursor{Version: 1, Scope: fingerprint, Anchor: anchor})
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeRecordChangeCursor(value, scope string) ([]byte, error) {
	invalid := errs.Invalid("invalid_cursor", "变更游标无效")
	if len(value) > 512 {
		return nil, invalid
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	var cursor recordChangeCursor
	if err != nil || json.Unmarshal(raw, &cursor) != nil || (len(cursor.Anchor) != 0 && len(cursor.Anchor) != sha256.Size) {
		return nil, invalid
	}
	// Require the canonical encoding to reject extra fields and other readers.
	expected, err := encodeRecordChangeCursor(scope, cursor.Anchor)
	if err != nil || value != expected {
		return nil, invalid
	}
	return cursor.Anchor, nil
}

func recordChangeCursorExpired() error {
	return errs.New(410, "record_change_cursor_expired", "变更游标已失效，请重新读取数据并取得新的游标")
}

type recordChangeEvent struct {
	anchor       []byte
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
		scope, err := recordQueryFingerprint(caller.Subject, projectID, workitemquery.RecordQueryInput{})
		if err != nil {
			return err
		}
		anchor, events, err := access.readRecordChanges(ctx, input.Cursor, scope)
		if err != nil {
			return err
		}
		if page.Cursor, err = encodeRecordChangeCursor(scope, anchor); err != nil {
			return err
		}
		if err := access.projectRecordChanges(ctx, events, &page); err != nil {
			return err
		}
		page.UnavailableIDs, err = access.unavailableRecords(ctx, input.RecordIDs)
		return err
	})
	if err != nil {
		return workitemquery.RecordChangePage{}, err
	}
	return page, nil
}

// Resolve the anchor newest first so polling an unchanged project needs only the head.
func (access readAccess) readRecordChanges(ctx context.Context, value, scope string) ([]byte, []recordChangeEvent, error) {
	var anchor []byte
	if value != "" {
		var err error
		anchor, err = decodeRecordChangeCursor(value, scope)
		if err != nil {
			return nil, nil, err
		}
	}
	var head int64
	var latest []byte
	err := access.tx.QueryRowContext(ctx, `SELECT q.stream_sequence, `+recordChangeAnchorSQL+`
		FROM event_log_positions q WHERE (q.tenant_id, q.scope_kind, q.scope_id) = ($1, 'project', $2)
		ORDER BY q.stream_sequence DESC LIMIT 1`, access.tenantID(), access.projectID, scope).Scan(&head, &latest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	if value == "" || bytes.Equal(anchor, latest) {
		return latest, nil, nil
	}
	var after int64
	if len(anchor) == 0 {
		if head > maxRecordChangeLag {
			return nil, nil, recordChangeCursorExpired()
		}
	} else {
		err := access.tx.QueryRowContext(ctx, `SELECT q.stream_sequence FROM event_log_positions q
			WHERE (q.tenant_id, q.scope_kind, q.scope_id) = ($1, 'project', $2)
				AND q.stream_sequence BETWEEN $4 AND $5 AND `+recordChangeAnchorSQL+` = $6
			ORDER BY q.stream_sequence DESC LIMIT 1`,
			access.tenantID(), access.projectID, scope, head-maxRecordChangeLag, head-1, anchor).Scan(&after)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, recordChangeCursorExpired()
		}
		if err != nil {
			return nil, nil, err
		}
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT `+recordChangeAnchorSQL+`, event.resource_type, event.resource_id, event.details
		FROM event_log_positions q JOIN audit_events event ON event.id = q.event_id
		WHERE (q.tenant_id, q.scope_kind, q.scope_id) = ($1, 'project', $2) AND q.stream_sequence > $4
		ORDER BY q.stream_sequence LIMIT $5`,
		access.tenantID(), access.projectID, scope, after, recordChangeEvents+1)
	if err != nil {
		return nil, nil, err
	}
	events, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordChangeEvent, error) {
		var event recordChangeEvent
		err := row.Scan(&event.anchor, &event.resourceType, &event.resourceID, &event.details)
		return event, err
	})
	if err != nil {
		return nil, nil, err
	}
	if len(events) == 0 {
		return nil, nil, recordChangeCursorExpired()
	}
	// Advance past invisible events too, but leave the lookahead for the next poll.
	return events[min(len(events), recordChangeEvents)-1].anchor, events, nil
}

func (access readAccess) projectRecordChanges(ctx context.Context, events []recordChangeEvent, page *workitemquery.RecordChangePage) error {
	var changed, lookahead []string
	seen := make(map[string]bool)
	for i, event := range slices.Backward(events) {
		ids, err := event.recordIDs()
		if err != nil {
			return err
		}
		if i == recordChangeEvents {
			lookahead = ids
			continue
		}
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				changed = append(changed, id)
			}
		}
	}
	revisions, err := access.loadWorkItemRevisions(ctx, append(changed, lookahead...))
	if err != nil {
		return err
	}
	page.HasMore = slices.ContainsFunc(lookahead, func(id string) bool { return revisions[id] != "" })
	for _, id := range slices.Backward(changed) {
		if revision := revisions[id]; revision != "" {
			page.Items = append(page.Items, workitemquery.RecordSelectionItem{ID: id, WorkItemRevision: revision})
		}
	}
	return nil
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
