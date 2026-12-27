package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
	recordLinkBoth     = "both"
	recordLinkOutbound = "outbound"
	recordLinkInbound  = "inbound"
)

func (s *Service) ListRecordLinks(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.RecordLinkQueryInput) (workitembiz.RecordLinkPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return workitembiz.RecordLinkPage{}, err
	}
	if !validRelatedViewSource(input.ViewID, input.SourceID) ||
		(input.ViewID != "" && (input.Direction != "" || input.RelationID != "")) {
		return workitembiz.RecordLinkPage{}, invalid("invalid_record_link_query", "请同时指定关联视图和来源，或直接指定关系与方向")
	}
	if input.Direction == "" && input.ViewID == "" {
		input.Direction = recordLinkBoth
	}
	if input.ViewID == "" && input.Direction != recordLinkBoth && input.Direction != recordLinkOutbound && input.Direction != recordLinkInbound {
		return workitembiz.RecordLinkPage{}, invalid("invalid_record_link_query", "请选择有效的关联方向")
	}
	if !workitembiz.ValidWorkItemID(recordID) || (input.RelationID != "" && !workitembiz.ConfigIdentifier.MatchString(input.RelationID)) {
		return workitembiz.RecordLinkPage{}, invalid("invalid_record_link_query", "工作项或关系标识无效")
	}
	var page workitembiz.RecordLinkPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access := newRecordAccess(tx, actor, projectID)
		access.admin = admin
		var anchored bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
			WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $5) AND r.archived_at IS NULL AND `+
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`)`,
			actor.TenantID(), projectID, access.memberID(), access.admin, recordID).Scan(&anchored)
		if err != nil {
			return err
		}
		if !anchored {
			return missing("record_not_found", "工作项不存在或无法访问")
		}
		var view *recordLinkView
		if input.ViewID != "" {
			view, err = resolveRecordLinkView(ctx, access, recordID, revision, input.ViewID, input.SourceID)
			if err != nil {
				return err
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
			return err
		}
		items, err := queryRecordLinkPage(ctx, access, recordID, input, position, limit+1, view)
		if err != nil {
			return err
		}
		page = workitembiz.RecordLinkPage{Items: items[:min(len(items), limit)], ConfigRevision: revision}
		if len(page.Items) > 0 {
			endpointIDs := make([]string, len(page.Items))
			for i, item := range page.Items {
				endpointIDs[i] = item.Record.ID
			}
			revisions, err := access.loadWorkItemRevisions(ctx, endpointIDs, authzsql.NotDeleted)
			if err != nil {
				return err
			}
			for i := range page.Items {
				page.Items[i].Record.WorkItemRevision = string(revisions[page.Items[i].Record.ID])
			}
		}
		if view != nil {
			page.SourceID = input.SourceID
			page.ViewColumns, err = projectRecordLinkView(ctx, access, *view, page.Items)
			if err != nil {
				return err
			}
		}
		if len(items) > limit {
			page.NextCursor, err = encodeRecordLinkCursor(page.Items[limit-1].Link, scope, revision, anchorOperandState)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordLinkPage{}, err
	}
	return page, nil
}

func scanRecordLinkItem(row scanner) (workitembiz.RecordLinkItem, error) {
	var item workitembiz.RecordLinkItem
	err := row.Scan(&item.RelationID, &item.SourceID, &item.TargetID, &item.Direction,
		&item.Record.ID, &item.Record.TypeID, &item.Record.Title, &item.Record.Status, &item.Record.Revision)
	return item, err
}

func queryRecordLinkPage(ctx context.Context, access recordAccess, anchorID string, input workitembiz.RecordLinkQueryInput, position workitembiz.Link, limit int, view *recordLinkView) ([]workitembiz.RecordLinkItem, error) {
	var workflowIDs []string
	var filterJSON any
	if view != nil {
		workflowIDs = view.source.WorkflowIDs
		var err error
		filterJSON, err = compileLocalFilterNodes(view.source.Filter, view.fields)
		if err != nil {
			return nil, err
		}
	}
	var posSourceID, posTargetID any
	outboundCmpMode := 0
	inboundCmpGe := false
	if position.RelationID != "" {
		posSourceID, posTargetID = position.SourceID, position.TargetID
		switch {
		case anchorID < position.SourceID:
			outboundCmpMode = 1
		case anchorID > position.SourceID:
			outboundCmpMode = 2
		default:
			outboundCmpMode = 3
		}
		inboundCmpGe = anchorID > position.TargetID
	}
	rowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)
	selReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))
	selReadAnchor := authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))

	commonFilter := ` AND ($6::text = '' OR l.relation_id COLLATE "C" = $6::text)
		AND (COALESCE(cardinality($7::text[]), 0) = 0 OR r.flow_key = ANY($7::text[]))
		AND ($8::jsonb IS NULL OR (` + sqlLocalFilterInlinePrefix + `$8::jsonb` + sqlLocalFilterInlineMid1 + filterRead + sqlLocalFilterInlineSuffix + `))`

	outboundBranch := `(SELECT l.relation_id, l.source_id, l.target_id, 'outbound'::text AS direction,
			r.id, r.type_id, r.title, r.status, r.revision
		FROM record_links l
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.source_id = $5 AND anchor.archived_at IS NULL AND r.archived_at IS NULL
		AND ` + rowVis + `
		AND (definition.target_field_id IS NULL OR $4::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
				(r.tenant_id, r.project_id, r.type_id, definition.target_field_id)
			AND ` + selReadR + `))` + commonFilter + `
		AND ($12::integer = 0
			OR ($12::integer = 1 AND l.relation_id COLLATE "C" > $9::text)
			OR ($12::integer = 2 AND l.relation_id COLLATE "C" >= $9::text)
			OR ($12::integer = 3 AND (l.relation_id COLLATE "C", l.target_id) > ($9::text, $11::uuid)))
		ORDER BY l.relation_id COLLATE "C", l.target_id LIMIT $14)`

	inboundBranch := `(SELECT l.relation_id, l.source_id, l.target_id, 'inbound'::text AS direction,
			r.id, r.type_id, r.title, r.status, r.revision
		FROM record_links l
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.target_id = $5 AND anchor.archived_at IS NULL AND r.archived_at IS NULL
		AND ` + rowVis + `
		AND (definition.target_field_id IS NULL OR $4::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
				(anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id)
			AND ` + selReadAnchor + `))` + commonFilter + `
		AND ($9::text = ''
			OR (NOT $13::boolean AND (l.relation_id COLLATE "C", l.source_id) > ($9::text, $10::uuid))
			OR ($13::boolean AND (l.relation_id COLLATE "C", l.source_id) >= ($9::text, $10::uuid)))
		ORDER BY l.relation_id COLLATE "C", l.source_id LIMIT $14)`

	args := []any{
		access.actor.TenantID(), access.projectID, access.memberID(), access.admin, anchorID,
		input.RelationID, workflowIDs, filterJSON, position.RelationID, posSourceID, posTargetID,
		outboundCmpMode, inboundCmpGe, limit,
	}
	var (
		rows *sql.Rows
		err  error
	)
	switch input.Direction {
	case recordLinkOutbound:
		rows, err = access.tx.QueryContext(ctx, `SELECT * FROM (`+outboundBranch+`) candidates
			WHERE ($10::uuid IS NULL OR TRUE) AND ($13::boolean IS NOT NULL)
			ORDER BY relation_id COLLATE "C", source_id, target_id LIMIT $14`, args...)
	case recordLinkInbound:
		rows, err = access.tx.QueryContext(ctx, `SELECT * FROM (`+inboundBranch+`) candidates
			WHERE ($11::uuid IS NULL OR TRUE) AND ($12::integer IS NOT NULL)
			ORDER BY relation_id COLLATE "C", source_id, target_id LIMIT $14`, args...)
	default:
		rows, err = access.tx.QueryContext(ctx, `SELECT * FROM (`+outboundBranch+` UNION ALL `+inboundBranch+`) candidates
			ORDER BY relation_id COLLATE "C", source_id, target_id LIMIT $14`, args...)
	}
	return scanRows(rows, err, scanRecordLinkItem)
}

type recordLinkCursor struct {
	Scope              string `json:"scope"`
	ConfigRevision     int64  `json:"configRevision"`
	AnchorOperandState string `json:"anchorOperandState,omitempty"`
	workitembiz.Link
}

func recordLinkQueryScope(actor workitembiz.Actor, projectID, recordID string, input workitembiz.RecordLinkQueryInput) string {
	keys := []string{"record_links", actor.TenantID(), projectID, recordID, actor.MemberID(), actor.ApplicationID(), actor.InstallationID(),
		input.RelationID, input.Direction, input.ViewID}
	if input.ViewID != "" {
		keys = append(keys, input.SourceID)
	}
	raw, _ := json.Marshal(keys)
	return recordQueryChecksum(raw)
}

func encodeRecordLinkCursor(position workitembiz.Link, scope string, revision int64, anchorOperandState string) (string, error) {
	raw, err := json.Marshal(recordLinkCursor{Scope: recordQueryRevisionFingerprint(scope, revision),
		ConfigRevision: revision, AnchorOperandState: anchorOperandState, Link: position})
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeRecordLinkCursor(input workitembiz.RecordLinkQueryInput, anchorID, scope string, revision int64, anchorOperandState string) (workitembiz.Link, error) {
	if input.Cursor == "" {
		return workitembiz.Link{}, nil
	}
	badCursor := invalid("invalid_cursor", "关联查询分页标识无效或不属于此查询")
	var position recordLinkCursor
	if !validate.DecodeCursor(input.Cursor, 2048, &position) || position.ConfigRevision < 1 ||
		(position.AnchorOperandState != "" && (input.ViewID == "" || !validate.ValidCursorDigest(position.AnchorOperandState))) ||
		position.Scope != recordQueryRevisionFingerprint(scope, position.ConfigRevision) ||
		!workitembiz.ConfigIdentifier.MatchString(position.RelationID) || !workitembiz.ValidWorkItemID(position.SourceID) ||
		!workitembiz.ValidWorkItemID(position.TargetID) || position.SourceID == position.TargetID ||
		(input.RelationID != "" && position.RelationID != input.RelationID) ||
		(position.SourceID != anchorID && position.TargetID != anchorID) ||
		(input.Direction == recordLinkOutbound && position.SourceID != anchorID) ||
		(input.Direction == recordLinkInbound && position.TargetID != anchorID) {
		return workitembiz.Link{}, badCursor
	}
	if position.ConfigRevision != revision {
		return workitembiz.Link{}, conflict("stale_query_cursor", "项目配置已更新，从关联查询首屏重新加载")
	}
	if (position.AnchorOperandState == "") != (anchorOperandState == "") {
		return workitembiz.Link{}, badCursor
	}
	if position.AnchorOperandState != anchorOperandState {
		return workitembiz.Link{}, conflict("stale_query_cursor", "当前工作项的筛选条件已变化，从关联查询首屏重新加载")
	}
	return position.Link, nil
}
