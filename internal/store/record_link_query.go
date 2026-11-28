package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type RecordLinkQueryInput struct {
	RelationID string
	Direction  string
	Limit      int
	Cursor     string
}

type RecordLinkPage struct {
	Items          []RecordLinkItem `json:"items"`
	ConfigRevision int64            `json:"configRevision"`
	NextCursor     string           `json:"nextCursor,omitempty"`
}

type RecordLinkItem struct {
	Link
	Direction string             `json:"direction"`
	Record    RecordLinkEndpoint `json:"record"`
}

type RecordLinkEndpoint struct {
	ID       string `json:"id"`
	TypeID   string `json:"typeId"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Revision int64  `json:"revision"`
}

const (
	recordLinkBoth     = "both"
	recordLinkOutbound = "outbound"
	recordLinkInbound  = "inbound"
)

func (s *Store) ListRecordLinks(ctx context.Context, actor Principal, projectID, recordID string, input RecordLinkQueryInput) (RecordLinkPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return RecordLinkPage{}, err
	}
	if input.Direction == "" {
		input.Direction = recordLinkBoth
	}
	if input.Direction != recordLinkBoth && input.Direction != recordLinkOutbound && input.Direction != recordLinkInbound {
		return RecordLinkPage{}, invalid("invalid_record_link_query", "请选择有效的关联方向")
	}
	if !ValidWorkItemID(recordID) || (input.RelationID != "" && !configIdentifier.MatchString(input.RelationID)) {
		return RecordLinkPage{}, invalid("invalid_record_link_query", "工作项或关系标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordLinkPage{}, err
	}
	defer tx.Rollback()
	revision, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordLinkPage{}, err
	}
	access := recordAccess{actor: actor, admin: admin}
	args := []any{actor.TenantID, projectID, access.memberID(), access.admin, recordID}
	var anchored bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $5) AND r.archived_at IS NULL AND `+
		recordVisibilitySQL("r", "$3", "$4")+`)`, args...).Scan(&anchored)
	if err != nil {
		return RecordLinkPage{}, err
	}
	if !anchored {
		return RecordLinkPage{}, missing("record_not_found", "工作项不存在或无法访问")
	}
	scope := recordLinkQueryScope(actor, projectID, recordID, input)
	position, err := decodeRecordLinkCursor(input, recordID, scope, revision)
	if err != nil {
		return RecordLinkPage{}, err
	}
	statement, args := recordLinkPageSQL(recordID, input, position, limit+1, args)
	items, err := queryRows(ctx, tx, scanRecordLinkItem, statement, args...)
	if err != nil {
		return RecordLinkPage{}, err
	}
	page := RecordLinkPage{Items: items[:min(len(items), limit)], ConfigRevision: revision}
	if len(items) > limit {
		page.NextCursor, err = encodeRecordLinkCursor(page.Items[limit-1].Link, scope, revision)
		if err != nil {
			return RecordLinkPage{}, err
		}
	}
	return page, tx.Commit()
}

func scanRecordLinkItem(row scanner) (RecordLinkItem, error) {
	var item RecordLinkItem
	err := row.Scan(&item.RelationID, &item.SourceID, &item.TargetID, &item.Direction,
		&item.Record.ID, &item.Record.TypeID, &item.Record.Title, &item.Record.Status, &item.Record.Revision)
	return item, err
}

func recordLinkPageSQL(anchorID string, input RecordLinkQueryInput, position Link, limit int, args []any) (string, []any) {
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	limitParam := bind(limit)
	relationClause := ""
	if input.RelationID != "" {
		relationClause = ` AND l.relation_id COLLATE "C" = ` + bind(input.RelationID) + `::text`
	}
	branches := make([]string, 0, 2)
	for _, direction := range []string{recordLinkOutbound, recordLinkInbound} {
		if input.Direction != recordLinkBoth && input.Direction != direction {
			continue
		}
		outbound := direction == recordLinkOutbound
		anchorColumn, counterpartColumn, counterpartAlias := "target_id", "source_id", "src"
		if outbound {
			anchorColumn, counterpartColumn, counterpartAlias = "source_id", "target_id", "r"
		}
		criteria := relationClause + recordLinkKeysetSQL(anchorID, position, outbound, bind)
		// Both endpoints are active and the anchor was authorized in the same snapshot.
		// Check each counterpart and its actual target selector before computing a branch's limit.
		branches = append(branches, fmt.Sprintf(`(SELECT l.relation_id, l.source_id, l.target_id, '%[1]s'::text AS direction,
			%[2]s.id, %[2]s.type_id, %[2]s.title, %[2]s.status, %[2]s.revision
			FROM record_links l
			JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
			JOIN records src ON (src.tenant_id, src.project_id, src.type_id, src.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
			JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
			WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.%[3]s = $5 AND src.archived_at IS NULL AND r.archived_at IS NULL
			AND %[4]s
			AND (definition.target_field_id IS NULL OR $4::boolean OR EXISTS (
				SELECT 1 FROM field_defs selector
				WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
					(r.tenant_id, r.project_id, r.type_id, definition.target_field_id)
				AND %[5]s)) %[6]s
			ORDER BY l.relation_id COLLATE "C", l.%[7]s LIMIT %[8]s)`,
			direction, counterpartAlias, anchorColumn, recordVisibilitySQL(counterpartAlias, "$3", "$4"),
			recordQueryFieldReadableSQL("selector"), criteria, counterpartColumn, limitParam))
	}
	return `SELECT * FROM (` + strings.Join(branches, ` UNION ALL `) + `) candidates
		ORDER BY relation_id COLLATE "C", source_id, target_id LIMIT ` + limitParam, args
}

func recordLinkKeysetSQL(anchorID string, position Link, outbound bool, bind func(any) string) string {
	if position.RelationID == "" {
		return ""
	}
	const relation = `l.relation_id COLLATE "C"`
	relationParam := bind(position.RelationID) + `::text`
	// Each branch fixes one endpoint. Simplify the three-column cursor to a
	// relation/counterpart comparison that can use the branch's anchor index.
	if outbound {
		if anchorID < position.SourceID {
			return ` AND ` + relation + ` > ` + relationParam
		}
		if anchorID > position.SourceID {
			return ` AND ` + relation + ` >= ` + relationParam
		}
		return ` AND (` + relation + `, l.target_id) > (` + relationParam + `, ` + bind(position.TargetID) + `::uuid)`
	}
	comparison := ` > `
	if anchorID > position.TargetID {
		comparison = ` >= `
	}
	return ` AND (` + relation + `, l.source_id)` + comparison + `(` + relationParam + `, ` + bind(position.SourceID) + `::uuid)`
}

type recordLinkCursor struct {
	Version        int    `json:"v"`
	Scope          string `json:"scope"`
	ConfigRevision int64  `json:"configRevision"`
	Link
}

func recordLinkQueryScope(actor Principal, projectID, recordID string, input RecordLinkQueryInput) string {
	keys := [...]string{"record_links", actor.TenantID, projectID, recordID, actor.MemberID, actor.AppID, actor.InstallationID, input.RelationID, input.Direction}
	raw, _ := json.Marshal(keys)
	return recordQueryChecksum(raw)
}

func encodeRecordLinkCursor(position Link, scope string, revision int64) (string, error) {
	raw, err := json.Marshal(recordLinkCursor{Version: 1, Scope: recordQueryRevisionFingerprint(scope, revision, 0),
		ConfigRevision: revision, Link: position})
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeRecordLinkCursor(input RecordLinkQueryInput, anchorID, scope string, revision int64) (Link, error) {
	if input.Cursor == "" {
		return Link{}, nil
	}
	badCursor := invalid("invalid_cursor", "关联查询分页标识无效或不属于此查询")
	if len(input.Cursor) > 2048 {
		return Link{}, badCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(input.Cursor)
	if err != nil {
		return Link{}, badCursor
	}
	var position recordLinkCursor
	if err := json.Unmarshal(raw, &position); err != nil || position.Version != 1 || position.ConfigRevision < 1 ||
		position.Scope != recordQueryRevisionFingerprint(scope, position.ConfigRevision, 0) ||
		!configIdentifier.MatchString(position.RelationID) || !ValidWorkItemID(position.SourceID) ||
		!ValidWorkItemID(position.TargetID) || position.SourceID == position.TargetID ||
		(input.RelationID != "" && position.RelationID != input.RelationID) ||
		(position.SourceID != anchorID && position.TargetID != anchorID) ||
		(input.Direction == recordLinkOutbound && position.SourceID != anchorID) ||
		(input.Direction == recordLinkInbound && position.TargetID != anchorID) {
		return Link{}, badCursor
	}
	if position.ConfigRevision != revision {
		return Link{}, conflict("stale_query_cursor", "项目配置已更新，从关联查询首屏重新加载")
	}
	return position.Link, nil
}
