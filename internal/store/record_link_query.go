package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"ones.local/backend/internal/authzsql"
)

type RecordLinkQueryInput struct {
	RelationID string
	Direction  string
	ViewID     string
	SourceID   string
	Limit      int
	Cursor     string
}

type RecordLinkPage struct {
	Items          []RecordLinkItem       `json:"items"`
	ConfigRevision int64                  `json:"configRevision"`
	NextCursor     string                 `json:"nextCursor,omitempty"`
	ViewColumns    []RecordLinkViewColumn `json:"viewColumns,omitempty"`
	SourceID       string                 `json:"sourceId,omitempty"`
}

type RecordLinkItem struct {
	Link
	Direction string             `json:"direction"`
	Record    RecordLinkEndpoint `json:"record"`
}

type RecordLinkEndpoint struct {
	ID          string                     `json:"id"`
	TypeID      string                     `json:"typeId"`
	Title       string                     `json:"title"`
	Status      string                     `json:"status"`
	StatusLabel string                     `json:"statusLabel,omitempty"`
	Revision    int64                      `json:"revision"`
	Values      map[string]json.RawMessage `json:"values,omitempty"`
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
	if !validRelatedViewSource(input.ViewID, input.SourceID) ||
		(input.ViewID != "" && (input.Direction != "" || input.RelationID != "")) {
		return RecordLinkPage{}, invalid("invalid_record_link_query", "请同时指定关联视图和来源，或直接指定关系与方向")
	}
	if input.Direction == "" && input.ViewID == "" {
		input.Direction = recordLinkBoth
	}
	if input.ViewID == "" && input.Direction != recordLinkBoth && input.Direction != recordLinkOutbound && input.Direction != recordLinkInbound {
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
	access := recordAccess{tx: tx, actor: actor, admin: admin, projectID: projectID}
	args := []any{actor.TenantID, projectID, access.memberID(), access.admin, recordID}
	var anchored bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $5) AND r.archived_at IS NULL AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`)`, args...).Scan(&anchored)
	if err != nil {
		return RecordLinkPage{}, err
	}
	if !anchored {
		return RecordLinkPage{}, missing("record_not_found", "工作项不存在或无法访问")
	}
	var view *recordLinkView
	if input.ViewID != "" {
		view, err = resolveRecordLinkView(ctx, access, recordID, revision, input.ViewID, input.SourceID)
		if err != nil {
			return RecordLinkPage{}, err
		}
		input.RelationID, input.Direction = view.source.RelationID, view.source.Direction
	}
	scope := recordLinkQueryScope(actor, projectID, recordID, input)
	var anchorOperandState string
	if view != nil {
		scope = recordQueryChecksum([]byte(scope + "\x00" + view.formID))
		anchorOperandState = view.anchorOperandState
	}
	position, err := decodeRecordLinkCursor(input, recordID, scope, revision, anchorOperandState)
	if err != nil {
		return RecordLinkPage{}, err
	}
	statement, args, err := recordLinkPageSQL(recordID, input, position, limit+1, args, view)
	if err != nil {
		return RecordLinkPage{}, err
	}
	items, err := queryRows(ctx, tx, scanRecordLinkItem, statement, args...)
	if err != nil {
		return RecordLinkPage{}, err
	}
	page := RecordLinkPage{Items: items[:min(len(items), limit)], ConfigRevision: revision}
	if view != nil {
		page.SourceID = input.SourceID
		page.ViewColumns, err = projectRecordLinkView(ctx, access, *view, page.Items)
		if err != nil {
			return RecordLinkPage{}, err
		}
	}
	if len(items) > limit {
		page.NextCursor, err = encodeRecordLinkCursor(page.Items[limit-1].Link, scope, revision, anchorOperandState)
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

func recordLinkPageSQL(anchorID string, input RecordLinkQueryInput, position Link, limit int, args []any, view *recordLinkView) (string, []any, error) {
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	limitParam := bind(limit)
	relationClause := ""
	if input.RelationID != "" {
		relationClause = ` AND l.relation_id COLLATE "C" = ` + bind(input.RelationID) + `::text`
	}
	filterClause, err := view.filterPredicate(bind)
	if err != nil {
		return "", nil, err
	}
	branches := make([]string, 0, 2)
	for _, direction := range []string{recordLinkOutbound, recordLinkInbound} {
		if input.Direction != recordLinkBoth && input.Direction != direction {
			continue
		}
		outbound := direction == recordLinkOutbound
		anchorColumn, counterpartColumn := "target_id", "source_id"
		sourceAlias, targetAlias := "r", "anchor"
		if outbound {
			anchorColumn, counterpartColumn = "source_id", "target_id"
			sourceAlias, targetAlias = "anchor", "r"
		}
		criteria := relationClause + filterClause + recordLinkKeysetSQL(anchorID, position, outbound, bind)
		branches = append(branches, `(SELECT l.relation_id, l.source_id, l.target_id, '`+direction+`'::text AS direction,
			r.id, r.type_id, r.title, r.status, r.revision`+recordLinkReadFrom(sourceAlias, targetAlias, anchorColumn)+criteria+
			` ORDER BY l.relation_id COLLATE "C", l.`+counterpartColumn+` LIMIT `+limitParam+`)`)
	}
	return `SELECT * FROM (` + strings.Join(branches, ` UNION ALL `) + `) candidates
		ORDER BY relation_id COLLATE "C", source_id, target_id LIMIT ` + limitParam, args, nil
}

// Both endpoints must be active. The caller separately checks the anchor's
// access in the same snapshot, and the counterpart uses alias r in either direction.
func recordLinkReadFrom(sourceAlias, targetAlias, anchorColumn string) string {
	return parameterizedRecordLinkReadFrom(sourceAlias, targetAlias, anchorColumn,
		recordLinkReadParameters{tenant: "$1", project: "$2", member: "$3", admin: "$4", anchor: "$5"})
}

type recordLinkReadParameters struct {
	tenant, project, member, admin, anchor string
	peerTable, linkTable                   string
}

func parameterizedRecordLinkReadFrom(sourceAlias, targetAlias, anchorColumn string, params recordLinkReadParameters) string {
	sourceTable, targetTable := "records", "records"
	if params.peerTable != "" {
		if sourceAlias == "r" {
			sourceTable = params.peerTable
		} else {
			targetTable = params.peerTable
		}
	}
	linkTable := params.linkTable
	if linkTable == "" {
		linkTable = "record_links"
	}
	return fmt.Sprintf(` FROM %[11]s l
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN %[9]s %[1]s ON (%[1]s.tenant_id, %[1]s.project_id, %[1]s.type_id, %[1]s.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN %[10]s %[2]s ON (%[2]s.tenant_id, %[2]s.project_id, %[2]s.type_id, %[2]s.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE l.tenant_id = %[6]s AND l.project_id = %[7]s AND l.%[3]s = %[8]s AND anchor.archived_at IS NULL AND r.archived_at IS NULL
		AND %[4]s
		AND %[5]s`, sourceAlias, targetAlias, anchorColumn, authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref(params.member), authzsql.Ref(params.admin), authzsql.NotDeleted),
		recordLinkSelectorReadableSQL("definition", targetAlias, params.member, params.admin), params.tenant, params.project, params.anchor,
		sourceTable, targetTable, linkTable)
}

func recordLinkSelectorReadableSQL(definitionAlias, targetAlias, memberExpression, adminExpression string) string {
	return fmt.Sprintf(`(%[1]s.target_field_id IS NULL OR %[3]s::boolean OR EXISTS (
		SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
			(%[2]s.tenant_id, %[2]s.project_id, %[2]s.type_id, %[1]s.target_field_id)
		AND %[4]s))`, definitionAlias, targetAlias, adminExpression,
		authzsql.FieldReadable(authzsql.Table(targetAlias), authzsql.Table("selector"), authzsql.Ref(memberExpression), authzsql.Ref(adminExpression)))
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
	Version            int    `json:"v"`
	Scope              string `json:"scope"`
	ConfigRevision     int64  `json:"configRevision"`
	AnchorOperandState string `json:"anchorOperandState,omitempty"`
	Link
}

func recordLinkQueryScope(actor Principal, projectID, recordID string, input RecordLinkQueryInput) string {
	keys := []string{"record_links", actor.TenantID, projectID, recordID, actor.MemberID, actor.AppID, actor.InstallationID,
		input.RelationID, input.Direction, input.ViewID}
	if input.ViewID != "" {
		keys = append(keys, input.SourceID)
	}
	raw, _ := json.Marshal(keys)
	return recordQueryChecksum(raw)
}

func encodeRecordLinkCursor(position Link, scope string, revision int64, anchorOperandState string) (string, error) {
	raw, err := json.Marshal(recordLinkCursor{Version: 1, Scope: recordQueryRevisionFingerprint(scope, revision, ""),
		ConfigRevision: revision, AnchorOperandState: anchorOperandState, Link: position})
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeRecordLinkCursor(input RecordLinkQueryInput, anchorID, scope string, revision int64, anchorOperandState string) (Link, error) {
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
		position.Scope != recordQueryRevisionFingerprint(scope, position.ConfigRevision, "") ||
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
	if position.AnchorOperandState != anchorOperandState {
		return Link{}, conflict("stale_query_cursor", "当前工作项的筛选条件已变化，从关联查询首屏重新加载")
	}
	return position.Link, nil
}
