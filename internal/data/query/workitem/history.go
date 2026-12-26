package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const recordHistoryByProjectSQL = `WITH page AS (
	SELECT id, occurred_at FROM audit_events
	WHERE tenant_id = $1 AND project_id = $2
	  AND (occurred_at, id) <= (COALESCE($3::timestamptz, 'infinity'::timestamptz), $4::text)
	  AND ($5::boolean OR (occurred_at, id) < (COALESCE($3::timestamptz, 'infinity'::timestamptz), $4::text))
	  AND occurred_at >= COALESCE($6::timestamptz, '-infinity'::timestamptz)
	  AND occurred_at <= COALESCE($7::timestamptz, 'infinity'::timestamptz)
	ORDER BY occurred_at DESC, id DESC LIMIT $8
)
SELECT ` + workitemtx.HistorySelectColumnsSQL + `
FROM page JOIN audit_events event ON event.id = page.id` + workitemtx.HistoryActorJoinsSQL + `
ORDER BY page.occurred_at DESC, page.id DESC`

type recordHistoryQueryPosition struct {
	Scope    string     `json:"scope"`
	At       *time.Time `json:"at,omitempty"`
	ID       string     `json:"id,omitempty"`
	RecordID string     `json:"recordId,omitempty"`
}

func normalizeRecordHistoryQuery(input *workitemquery.RecordHistoryQueryInput) (int, error) {
	limit, err := workitemmodel.RecordPageLimit(input.Limit)
	if err != nil {
		return 0, err
	}
	if input.RecordIDs != nil {
		if len(input.RecordIDs) == 0 || !validRecordIDs(input.RecordIDs, workitemquery.MaxRecordHistoryQueryRecords) {
			return 0, errs.Invalid("invalid_record_history_query", "工作项标识列表须包含 1 至 50 个不重复的有效标识")
		}
		input.RecordIDs = slices.Sorted(slices.Values(input.RecordIDs))
	}
	if input.MemberIDs != nil {
		if len(input.MemberIDs) == 0 || !validDefinitionIDs(input.MemberIDs, workitemquery.MaxRecordHistoryQueryMembers) {
			return 0, errs.Invalid("invalid_record_history_query", "成员标识列表须包含 1 至 20 个不重复的有效标识")
		}
		input.MemberIDs = slices.Sorted(slices.Values(input.MemberIDs))
	}
	if input.EventTypes != nil {
		if len(input.EventTypes) == 0 || len(input.EventTypes) > workitemquery.MaxRecordHistoryQueryEventTypes {
			return 0, errs.Invalid("invalid_record_history_query", "事件类型列表须包含 1 至 50 个不重复的有效类型")
		}
		seen := make(map[string]bool, len(input.EventTypes))
		for _, eventType := range input.EventTypes {
			if !workitemmodel.IsAllowedRecordHistoryEventType(eventType) || seen[eventType] {
				return 0, errs.Invalid("invalid_record_history_query", "包含不支持或重复的工作项历史事件类型")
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
		if input.To.Before(*input.From) || input.To.Sub(*input.From) > workitemquery.MaxRecordHistoryQueryDays*24*time.Hour {
			return 0, errs.Invalid("invalid_record_history_query", "时间范围无效，起止间隔不能超过 366 天")
		}
	}
	return limit, nil
}

func recordHistoryQueryScope(actor workitemmodel.Actor, projectID string, input workitemquery.RecordHistoryQueryInput) (string, error) {
	input.Limit, input.Cursor = 0, ""
	raw, err := json.Marshal(struct {
		TenantID, ProjectID, MemberID string
		Query                         workitemquery.RecordHistoryQueryInput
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
	invalidCursor := errs.Invalid("invalid_cursor", "工作项动态分页标识无效")
	if len(cursor) > 512 {
		return recordHistoryQueryPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return recordHistoryQueryPosition{}, invalidCursor
	}
	var position recordHistoryQueryPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope || position.At == nil || position.At.IsZero() ||
		!workitemquery.ConfigIdentifier.MatchString(position.ID) ||
		(position.RecordID != "" && !workitemmodel.ValidWorkItemID(position.RecordID)) {
		return recordHistoryQueryPosition{}, invalidCursor
	}
	return position, nil
}

type historyRead struct {
	workitemtx.HistoryAccess
	tx        *sql.Tx
	tenantID  string
	projectID string
}

func (access historyRead) visibleRecords(ctx context.Context, ids []string) (map[string]bool, []string, error) {
	if len(ids) == 0 {
		return map[string]bool{}, nil, nil
	}
	query := `SELECT r.id::text FROM records r
		WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.id = ANY($3::uuid[]) AND ` +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)
	rows, err := access.tx.QueryContext(ctx, query, access.tenantID, access.projectID, ids, access.MemberID, access.Admin)
	if err != nil {
		return nil, nil, err
	}
	list, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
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

func (s *projectReader) QueryRecordHistory(
	ctx context.Context,
	actor workitemmodel.Actor,
	projectID string,
	input workitemquery.RecordHistoryQueryInput,
) (workitemquery.RecordHistoryQueryPage, error) {
	if actor.IsApplication() {
		return workitemquery.RecordHistoryQueryPage{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	limit, err := normalizeRecordHistoryQuery(&input)
	if err != nil {
		return workitemquery.RecordHistoryQueryPage{}, err
	}
	scope, err := recordHistoryQueryScope(actor, projectID, input)
	if err != nil {
		return workitemquery.RecordHistoryQueryPage{}, err
	}
	position, err := decodeRecordHistoryQueryPosition(input.Cursor, scope)
	if err != nil {
		return workitemquery.RecordHistoryQueryPage{}, err
	}
	page := workitemquery.RecordHistoryQueryPage{Items: []workitemquery.RecordHistoryQueryEntry{}}
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, err := s.history(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		read := historyRead{HistoryAccess: access, tx: tx, tenantID: actor.TenantID(), projectID: projectID}
		var visibleIDs []string
		if input.RecordIDs != nil {
			_, visibleIDs, err = read.visibleRecords(ctx, input.RecordIDs)
			if err != nil || len(visibleIDs) == 0 {
				return err
			}
		}
		items, nextPosition, err := read.page(ctx, input, visibleIDs, limit, scope, position)
		if err != nil {
			return err
		}
		page.Items = items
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

func (access historyRead) page(ctx context.Context, input workitemquery.RecordHistoryQueryInput, recordIDs []string,
	limit int, scope string, position recordHistoryQueryPosition,
) ([]workitemquery.RecordHistoryQueryEntry, *recordHistoryQueryPosition, error) {
	// Bound the work even when every audit event is hidden.
	inclusive := position.RecordID != ""
	var rows *sql.Rows
	var err error
	if recordIDs != nil {
		rows, err = access.tx.QueryContext(ctx, workitemtx.HistoryByRecordsSQL,
			access.tenantID, access.projectID, recordIDs, position.At, position.ID, inclusive,
			input.From, input.To, workitemtx.MaxHistoryScanRows+1)
	} else {
		rows, err = access.tx.QueryContext(ctx, recordHistoryByProjectSQL,
			access.tenantID, access.projectID, position.At, position.ID, inclusive,
			input.From, input.To, workitemtx.MaxHistoryScanRows+1)
	}
	if err != nil {
		return nil, nil, err
	}
	scanned, err := platformdb.ScanRows(rows, workitemtx.ScanHistoryRow[platformdb.RowScanner])
	if err != nil {
		return nil, nil, err
	}
	hasMore := len(scanned) > workitemtx.MaxHistoryScanRows
	if hasMore {
		scanned = scanned[:workitemtx.MaxHistoryScanRows]
	}

	var requestedVisible map[string]bool
	if recordIDs != nil {
		requestedVisible = make(map[string]bool, len(recordIDs))
		for _, id := range recordIDs {
			requestedVisible[id] = true
		}
	}
	var memberSet map[string]bool
	if len(input.MemberIDs) != 0 {
		memberSet = make(map[string]bool, len(input.MemberIDs))
		for _, id := range input.MemberIDs {
			memberSet[id] = true
		}
	}
	var eventTypeSet map[string]bool
	if len(input.EventTypes) != 0 {
		eventTypeSet = make(map[string]bool, len(input.EventTypes))
		for _, eventType := range input.EventTypes {
			eventTypeSet[eventType] = true
		}
	}

	eligible := make([]workitemmodel.HistoryEvent, 0, len(scanned))
	var candidateIDs []string
	candidateSet := make(map[string]bool)
	var linkEventIDs []string
	for _, row := range scanned {
		if !row.Allowed() {
			continue
		}
		if memberSet != nil && (row.Entry.Actor.Kind != "" || !memberSet[row.Entry.Actor.ID]) {
			continue
		}
		if eventTypeSet != nil && !eventTypeSet[row.Entry.Type] {
			continue
		}
		eligible = append(eligible, row)
		switch row.ResourceType {
		case "work_item":
			if requestedVisible == nil && workitemmodel.ValidWorkItemID(row.ResourceID) && !candidateSet[row.ResourceID] {
				candidateSet[row.ResourceID] = true
				candidateIDs = append(candidateIDs, row.ResourceID)
			}
		case "record_comment":
			if requestedVisible == nil && workitemmodel.ValidWorkItemID(row.CommentRecordID) && !candidateSet[row.CommentRecordID] {
				candidateSet[row.CommentRecordID] = true
				candidateIDs = append(candidateIDs, row.CommentRecordID)
			}
		case "record_link":
			linkEventIDs = append(linkEventIDs, row.Entry.ID)
		}
	}

	visibleRecords := requestedVisible
	if visibleRecords == nil {
		visibleRecords, _, err = access.visibleRecords(ctx, candidateIDs)
		if err != nil {
			return nil, nil, err
		}
	}
	visibleLinks, err := access.VisibleLinks(ctx, linkEventIDs)
	if err != nil {
		return nil, nil, err
	}

	collected := make([]workitemquery.RecordHistoryQueryEntry, 0, limit+1)
	for _, row := range eligible {
		targets := row.Targets(visibleRecords, visibleLinks, requestedVisible)
		for _, recordID := range targets {
			if inclusive && row.Entry.ID == position.ID && recordID >= position.RecordID {
				continue
			}
			visible, err := access.Visible(ctx, recordID, row)
			if err != nil {
				return nil, nil, err
			}
			if !visible {
				continue
			}
			entry := row.Entry
			if len(targets) > 1 && len(entry.Changes) != 0 {
				// Redaction on one endpoint must not change the other.
				entry.Changes = slices.Clone(entry.Changes)
			}
			collected = append(collected, workitemquery.RecordHistoryQueryEntry{
				RecordHistoryEntry: entry,
				RecordID:           recordID,
			})
			if len(collected) > limit {
				break
			}
		}
		if len(collected) > limit {
			break
		}
	}

	var next *recordHistoryQueryPosition
	if len(collected) > limit {
		last := collected[limit-1]
		next = &recordHistoryQueryPosition{Scope: scope, At: &last.OccurredAt, ID: last.ID}
		if collected[limit].ID == last.ID {
			next.RecordID = last.RecordID
		}
		collected = collected[:limit]
	} else if hasMore {
		last := scanned[len(scanned)-1].Entry
		next = &recordHistoryQueryPosition{Scope: scope, At: &last.OccurredAt, ID: last.ID}
	}
	if err := access.project(ctx, collected); err != nil {
		return nil, nil, err
	}
	return collected, next, nil
}

func (access historyRead) project(ctx context.Context, collected []workitemquery.RecordHistoryQueryEntry) error {
	indicesByRecord := make(map[string][]int)
	var recordOrder []string
	for i, item := range collected {
		if _, seen := indicesByRecord[item.RecordID]; !seen {
			recordOrder = append(recordOrder, item.RecordID)
		}
		indicesByRecord[item.RecordID] = append(indicesByRecord[item.RecordID], i)
	}
	for _, recID := range recordOrder {
		indices := indicesByRecord[recID]
		entries := make([]workitemmodel.RecordHistoryEntry, len(indices))
		for j, idx := range indices {
			entries[j] = collected[idx].RecordHistoryEntry
		}
		if err := access.Project(ctx, recID, entries); err != nil {
			return err
		}
		for j, idx := range indices {
			collected[idx].RecordHistoryEntry = entries[j]
		}
	}
	return nil
}
