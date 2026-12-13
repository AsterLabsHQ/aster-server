package workitem

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
	crossSpaceFieldDetail    = "detail"
	crossSpaceRelationActive = crossspacemodel.RelationActive

	crossSpaceRelationColumns = `id, name, reverse_name,
		source_space_id, source_project_id, source_type_id, to_jsonb(source_workflow_ids),
		target_space_id, target_project_id, target_type_id, to_jsonb(target_workflow_ids),
		source_max, target_max, state, revision`

	relatedViewMappingJoin = ` JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id) = (r.tenant_id,r.project_id,r.type_id)
		AND field.kind = mapping.field_kind
		AND ((mapping.field_id <> '' AND field.id = mapping.field_id) OR (mapping.field_key <> '' AND field.key = mapping.field_key))`
)

type detailRelatedSource struct {
	id    string
	local *recordLinkView
	cross *crossSpaceResolvedRelatedView
}

type detailRelatedRecordKey struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}

type detailRelatedPosition struct {
	Version  int       `json:"v"`
	Scope    string    `json:"scope"`
	Revision string    `json:"revision"`
	At       time.Time `json:"at"`
	detailRelatedRecordKey
}

type detailRelatedRow struct {
	detailRelatedRecordKey
	at         time.Time
	sourceIDs  []string
	groupKey   *string
	groupLabel string
	sortKey    *string
}

func (s *Service) ReadRecordRelatedView(ctx context.Context, actor workitembiz.Actor, projectID, recordID, viewID string,
	input workitembiz.RecordPageQuery) (workitembiz.RecordRelatedViewPage, error) {
	return s.readRecordRelatedViewPage(ctx, actor, projectID, recordID, viewID, input, nil, false, nil)
}

func (s *Service) QueryRecordRelatedView(ctx context.Context, actor workitembiz.Actor, projectID, recordID, viewID string,
	input workitembiz.RecordRelatedViewQuery) (workitembiz.RecordRelatedViewPage, error) {
	operations, err := normalizeRecordRelatedViewOperations(input)
	if err != nil {
		return workitembiz.RecordRelatedViewPage{}, err
	}
	tree := RecordTreeQuery{
		Limit: input.Limit, Cursor: input.Cursor, ParentID: input.ParentID,
		ParentLevel: input.ParentLevel, ExpandDepth: input.ExpandDepth, Search: input.Search,
	}
	return s.readRecordRelatedViewPage(ctx, actor, projectID, recordID, viewID, input.RecordPageQuery, &operations, input.SkipViewDefaults, &tree)
}

func (s *Service) readRecordRelatedViewPage(ctx context.Context, actor workitembiz.Actor, projectID, recordID, viewID string,
	input workitembiz.RecordPageQuery, requested *RecordRelatedViewOperations, skipViewDefaults bool, treeInput *RecordTreeQuery) (workitembiz.RecordRelatedViewPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return workitembiz.RecordRelatedViewPage{}, err
	}
	if !workitembiz.ConfigIdentifier.MatchString(viewID) {
		return workitembiz.RecordRelatedViewPage{}, invalid("invalid_view_id", "请选择有效的关联视图")
	}
	var page workitembiz.RecordRelatedViewPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID)
		if err != nil {
			return err
		}
		view, err := findConfiguredDetailLinkView(ctx, anchor.access, recordID, anchor.configRevision, viewID)
		if err != nil {
			return err
		}
		if view.definition.Mode == "tree" {
			if treeInput == nil {
				return invalid("record_related_view_tree_query_required", "详情树请使用关联视图查询接口")
			}
			if requested != nil && requested.Active() || skipViewDefaults {
				return invalid("invalid_related_tree_query", "详情树查询不能使用列表筛选、排序或设置覆盖")
			}
			page, err = s.readConfiguredDetailTree(ctx, anchor, view, *treeInput)
			return err
		}
		if treeInput != nil && (treeInput.ParentID != "" || treeInput.ParentLevel != 0 || treeInput.ExpandDepth != 0 || treeInput.Search != "") {
			return invalid("invalid_related_tree_query", "树形查询选项仅适用于树模式")
		}
		sources, graph, err := resolveDetailRelatedSources(ctx, anchor, view)
		if err != nil {
			return err
		}
		scope := crossSpaceCursorScope(actor, projectID, recordID, "", "", "detail_related_view", viewID)
		var operations RecordRelatedViewOperations
		if requested != nil {
			operations = *requested
		}
		implicit := !operations.Active() && !skipViewDefaults
		var settings RecordRelatedViewSettings
		settingsScope := implicit && view.definition.Collaborators != nil
		if settingsScope {
			settings, err = readRecordRelatedViewSettings(ctx, anchor, view)
			if err != nil {
				return err
			}
			scope = recordQueryChecksum([]byte(scope + "\x00instance-settings"))
			graph = recordQueryChecksum([]byte(graph + "\x00" + strconv.FormatInt(settings.Revision, 10)))
			if err := checkRelatedViewSettingsCursorGraph(input.Cursor, scope, graph); err != nil {
				return err
			}
		}
		effective := effectiveRecordRelatedViewOperations(settings, view.definition)
		inherited := implicit && !settings.HasOverride && effective != nil && effective.Active()
		if implicit && effective != nil {
			operations = *effective
		}
		activeOperations := operations.Active()
		var position detailRelatedPosition
		var operationPosition relatedViewOperationCursor
		var operationScope string
		if activeOperations {
			if settingsScope {
				operationScope = scope
			} else if inherited {
				operationScope = recordQueryChecksum([]byte(scope + "\x00configured-defaults"))
			} else {
				operationScope = recordRelatedViewOperationsScope(operations, scope)
			}
			operationPosition, err = decodeRelatedViewOperationCursor(input.Cursor, operationScope, graph)
		} else {
			position, err = decodeDetailRelatedPosition(input.Cursor, scope, graph)
		}
		if err != nil {
			return err
		}
		name, err := readRelatedViewName(ctx, anchor, view)
		if err != nil {
			return err
		}
		page = workitembiz.RecordRelatedViewPage{
			Name: name, FormID: view.formID, AnchorRevision: view.anchorRevision,
			ConfigRevision: anchor.configRevision, DefaultsApplied: inherited, SettingsApplied: settings.HasOverride,
		}
		if settings.HasOverride {
			page.SettingsRevision = settings.Revision
		}
		var rows []detailRelatedRow
		if requested != nil || activeOperations {
			if requested != nil {
				page.OperationColumns, err = discoverRelatedViewOperationColumnsStatic(ctx, anchor, sources, view.definition.Columns)
				if err != nil {
					return err
				}
			}
			if activeOperations {
				available := page.OperationColumns
				if inherited || settings.HasOverride {
					// Saved operations use published column types. Row-level field
					// readability still applies even when the capability list is empty.
					available = configuredRelatedViewColumns(view.definition.Columns)
				}
				rows, err = queryRecordRelatedViewOperationsStatic(ctx, anchor, sources, view.definition.Columns, available,
					operations, operationPosition, limit+1)
				if err != nil {
					return err
				}
			}
		}
		if !activeOperations {
			rows, err = readDetailRelatedCandidates(ctx, anchor, sources, position, limit+1)
			if err != nil {
				return err
			}
		}
		if len(rows) > limit {
			last := rows[limit-1]
			raw, err := relatedViewContinuation(last, scope, operationScope, graph)
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
			rows = rows[:limit]
		}
		page.Items, page.Columns, err = projectDetailRelatedRows(ctx, anchor, view.definition.Columns, rows)
		return err
	})
	if err != nil {
		return workitembiz.RecordRelatedViewPage{}, err
	}
	return page, nil
}

func (s *Service) readConfiguredDetailTree(ctx context.Context, anchor crossSpaceLinkReadAnchor, configured configuredDetailLinkView,
	input RecordTreeQuery,
) (workitembiz.RecordRelatedViewPage, error) {
	if s.linkCollaborators.QueryDetailTree == nil {
		return workitembiz.RecordRelatedViewPage{}, errors.New("workitem detail tree collaborator is not configured")
	}
	treePage, err := s.linkCollaborators.QueryDetailTree(ctx, anchor.access.tx, anchor.access.actor, workitemmodel.DetailTreeQueryInput{
		ProjectID:      anchor.ProjectID,
		Admin:          anchor.access.admin,
		ConfigRevision: anchor.configRevision,
		AnchorID:       anchor.ID,
		AnchorTypeID:   configured.anchorType.ID,
		FormID:         configured.formID,
		AnchorRevision: configured.anchorRevision,
		View:           configured.definition,
		Config:         configured.config,
		Query:          input,
	})
	if err != nil {
		return workitembiz.RecordRelatedViewPage{}, err
	}
	name, err := readRelatedViewName(ctx, anchor, configured)
	if err != nil {
		return workitembiz.RecordRelatedViewPage{}, err
	}
	return workitembiz.RecordRelatedViewPage{
		Name: name, Tree: &treePage, Items: []RecordRelatedViewItem{}, Columns: []RecordRelatedViewColumn{},
		FormID: configured.formID, AnchorRevision: configured.anchorRevision, ConfigRevision: anchor.configRevision,
	}, nil
}

func checkRelatedViewSettingsCursorGraph(value, scope, graph string) error {
	if value == "" || len(value) > 2048 {
		return nil
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return nil
	}
	var cursor struct {
		Version  int    `json:"v"`
		Scope    string `json:"scope"`
		Revision string `json:"revision"`
	}
	if json.Unmarshal(raw, &cursor) == nil && (cursor.Version == 1 || cursor.Version == 2) &&
		cursor.Scope == scope && cursor.Revision != "" && cursor.Revision != graph {
		return conflict("stale_query_cursor", "关联视图的配置、关系或设置已更改，请重新加载")
	}
	return nil
}

func relatedViewContinuation(row detailRelatedRow, scope, operationScope, graph string) ([]byte, error) {
	if operationScope != "" {
		return json.Marshal(relatedViewOperationCursor{Version: 2, Scope: operationScope, Graph: graph,
			Digest: relatedViewOperationDigest(row), detailRelatedRecordKey: row.detailRelatedRecordKey})
	}
	return json.Marshal(detailRelatedPosition{Version: 1, Scope: scope, Revision: graph, At: row.at,
		detailRelatedRecordKey: row.detailRelatedRecordKey})
}

func decodeDetailRelatedPosition(value, scope, graph string) (detailRelatedPosition, error) {
	if value == "" {
		return detailRelatedPosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "关联视图分页标识无效")
	if len(value) > 2048 {
		return detailRelatedPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return detailRelatedPosition{}, invalidCursor
	}
	var position detailRelatedPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Version != 1 || position.Scope != scope ||
		position.At.IsZero() || !workitembiz.ConfigIdentifier.MatchString(position.ProjectID) || !workitembiz.ValidWorkItemID(position.RecordID) {
		return detailRelatedPosition{}, invalidCursor
	}
	if position.Revision != graph {
		return detailRelatedPosition{}, conflict("stale_query_cursor", "关联视图的配置、关系或项目授权已更改，请重新加载")
	}
	return position, nil
}

func resolveDetailRelatedSources(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView) ([]detailRelatedSource, string, error) {
	stamp := []string{view.formID, strconv.FormatInt(anchor.configRevision, 10), string(view.anchorRevision), strconv.FormatBool(anchor.access.admin)}
	if view.anchorOperandState != "" {
		stamp = append(stamp, view.anchorOperandState)
	}
	sources := make([]detailRelatedSource, 0, len(view.definition.Sources))
	peerStamps := make(map[[3]string]string)
	for _, source := range view.definition.Sources {
		resolved := detailRelatedSource{id: source.ID}
		stamp = append(stamp, source.ID)
		switch {
		case source.TypeID != "":
			local, err := projectLocalDetailReadScope(view, source, source.TypeID)
			if err != nil {
				return nil, "", err
			}
			resolved.local = local
		case source.CrossSpaceFieldID == "":
			local, err := projectConfiguredLocalLinkView(view, source)
			if err != nil {
				return nil, "", err
			}
			resolved.local = local
		default:
			cross, err := resolveConfiguredCrossSpaceRelatedView(ctx, anchor, view, source)
			if err != nil {
				return nil, "", err
			}
			stamp = append(stamp, strconv.FormatInt(cross.bindingRevision, 10), cross.relation.ID,
				strconv.FormatInt(cross.relation.Revision, 10), cross.selection.direction)
			if cross.selection.relationID == "" {
				continue
			}
			peer := cross.peer
			key := [3]string{peer.SpaceID, peer.TypeID, peer.ProjectID}
			if _, exists := peerStamps[key]; !exists {
				fingerprint, err := detailRelatedPeerProjectStamp(ctx, anchor.access, peer)
				if err != nil {
					return nil, "", err
				}
				peerStamps[key] = fingerprint
			}
			stamp = append(stamp, peerStamps[key])
			resolved.cross = &cross
		}
		sources = append(sources, resolved)
	}
	raw, err := json.Marshal(stamp)
	if err != nil {
		return nil, "", err
	}
	return sources, recordQueryChecksum(raw), nil
}

func detailRelatedPeerProjectStamp(ctx context.Context, access recordAccess, peer crossspacemodel.CrossSpaceRelationEndpoint) (string, error) {
	var stamp string
	const tail = ` SELECT COALESCE(md5(jsonb_agg(
		jsonb_build_array(p.id,p.current_config_revision,p.admin) ORDER BY p.id COLLATE "C")::text), '')
		FROM accessible_projects p
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id) = ($1,p.id,$4)
		WHERE p.space_id = $3 AND p.id = $5`
	var err error
	if access.actor.IsApplication() {
		err = access.tx.QueryRowContext(ctx, `WITH `+sqlCrossSpaceAppProjectsCTE+tail,
			access.actor.TenantID(), access.actor.InstallationID(), peer.SpaceID, peer.TypeID, peer.ProjectID).Scan(&stamp)
	} else {
		err = access.tx.QueryRowContext(ctx, `WITH `+sqlCrossSpaceMemberProjectsCTE+tail,
			access.actor.TenantID(), access.actor.MemberID(), peer.SpaceID, peer.TypeID, peer.ProjectID).Scan(&stamp)
	}
	return stamp, err
}

func readDetailRelatedCandidates(ctx context.Context, anchor crossSpaceLinkReadAnchor, sources []detailRelatedSource,
	position detailRelatedPosition, limit int) ([]detailRelatedRow, error) {
	candidates := make(map[detailRelatedRecordKey]detailRelatedRow)
	for _, source := range sources {
		rows, err := source.read(ctx, anchor, position, limit)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			row.sourceIDs = append(candidates[row.detailRelatedRecordKey].sourceIDs, source.id)
			candidates[row.detailRelatedRecordKey] = row
		}
	}
	rows := make([]detailRelatedRow, 0, len(candidates))
	for _, row := range candidates {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b detailRelatedRow) int {
		return cmp.Or(b.at.Compare(a.at), cmp.Compare(b.ProjectID, a.ProjectID), cmp.Compare(b.RecordID, a.RecordID))
	})
	return rows, nil
}

func (source detailRelatedSource) read(ctx context.Context, anchor crossSpaceLinkReadAnchor, position detailRelatedPosition,
	limit int) ([]detailRelatedRow, error) {
	var at *time.Time
	var recordID *string
	if !position.At.IsZero() {
		at, recordID = &position.At, &position.RecordID
	}
	access := anchor.access
	const projection = `SELECT r.project_id,r.id,r.created_at`
	const order = ` ORDER BY r.created_at DESC, r.project_id COLLATE "C" DESC, r.id DESC`
	if cross := source.cross; cross != nil {
		actor := access.actor
		portableJSON, err := compilePortableFilterNodes(cross.source.CrossSpaceFilter)
		if err != nil {
			return nil, err
		}
		identity := actor.MemberID()
		if actor.IsApplication() {
			identity = actor.InstallationID()
		}
		args := []any{
			actor.TenantID(), identity, anchor.ProjectID, anchor.ID, recordID, anchor.flowKey, limit,
			cross.selection.relationID, cross.selection.direction, position.ProjectID, at,
			cross.source.WorkflowIDs, portableJSON,
		}
		const csBody = ` FROM cross_space_record_links l
			JOIN cross_space_relations definition ON (definition.tenant_id, definition.id) = (l.tenant_id, l.relation_id)
			CROSS JOIN LATERAL (SELECT l.source_project_id = $3 AS outbound) opposite
			CROSS JOIN LATERAL (SELECT
				CASE WHEN opposite.outbound THEN l.target_project_id ELSE l.source_project_id END AS project_id,
				CASE WHEN opposite.outbound THEN l.target_type_id ELSE l.source_type_id END AS type_id,
				CASE WHEN opposite.outbound THEN l.target_record_id ELSE l.source_record_id END AS id
			) endpoint
			JOIN accessible_projects project ON project.id = endpoint.project_id
			JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, project.id, endpoint.type_id, endpoint.id)
			WHERE l.tenant_id = $1 AND definition.state = 'active'
			AND ((l.source_project_id,l.source_record_id) = ($3,$4) OR (l.target_project_id,l.target_record_id) = ($3,$4))
			AND ($8 = '' OR l.relation_id = $8)
			AND ($9 = '' OR opposite.outbound = ($9 = 'outbound'))
			AND r.archived_at IS NULL
			AND (cardinality(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END) = 0
				OR $6 = ANY(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END))
			AND (cardinality(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END) = 0
				OR r.flow_key = ANY(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END))`
		const csTail = ` AND ($11::timestamptz IS NULL OR (r.created_at,r.project_id COLLATE "C",r.id) < ($11,$10::text COLLATE "C",$5::uuid))
			AND (COALESCE(cardinality($12::text[]), 0) = 0 OR r.flow_key = ANY($12::text[]))`
		var (
			rows *sql.Rows
			qErr error
		)
		if actor.IsApplication() {
			rowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("''"), authzsql.Ref("project.admin"), authzsql.NotDeleted)
			portRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
			rows, qErr = access.tx.QueryContext(ctx, `WITH `+sqlCrossSpaceAppProjectsCTE+` `+projection+csBody+
				` AND `+rowVis+csTail+
				` AND ($13::jsonb IS NULL OR (`+sqlPortableFilterInlinePrefix+`$13::jsonb`+sqlPortableFilterInlineMid1+portRead+sqlPortableFilterInlineSuffix+`))`+
				order+` LIMIT $7`, args...)
		} else {
			rowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("project.admin"), authzsql.NotDeleted)
			portRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(2), authzsql.Ref("project.admin"))
			rows, qErr = access.tx.QueryContext(ctx, `WITH `+sqlCrossSpaceMemberProjectsCTE+` `+projection+csBody+
				` AND `+rowVis+csTail+
				` AND ($13::jsonb IS NULL OR (`+sqlPortableFilterInlinePrefix+`$13::jsonb`+sqlPortableFilterInlineMid1+portRead+sqlPortableFilterInlineSuffix+`))`+
				order+` LIMIT $7`, args...)
		}
		return scanRows(rows, qErr, scanDetailRelatedRow)
	}
	local := source.local
	filterJSON, err := compileLocalFilterNodes(local.source.Filter, local.fields)
	if err != nil {
		return nil, err
	}
	rowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	selReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))
	selReadAnchor := authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))
	localTail := ` AND (COALESCE(cardinality($7::text[]), 0) = 0 OR r.flow_key = ANY($7::text[]))
		AND ($8::jsonb IS NULL OR (` + sqlLocalFilterInlinePrefix + `$8::jsonb` + sqlLocalFilterInlineMid1 + filterRead + sqlLocalFilterInlineSuffix + `))
		AND ($9::timestamptz IS NULL OR (r.created_at,r.project_id COLLATE "C",r.id) < ($9::timestamptz,$10::text COLLATE "C",$11::uuid))` +
		order + ` LIMIT $12`

	var (
		rows *sql.Rows
		qErr error
	)
	switch {
	case local.source.TypeID != "":
		rows, qErr = access.tx.QueryContext(ctx, projection+` FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.type_id = $5 AND r.archived_at IS NULL AND $6::text IS NOT NULL AND `+rowVis+localTail,
			access.actor.TenantID(), access.projectID, access.memberID(), access.admin, local.source.TypeID, "",
			local.source.WorkflowIDs, filterJSON, at, position.ProjectID, recordID, limit)
	case local.source.Direction == recordLinkOutbound:
		rows, qErr = access.tx.QueryContext(ctx, projection+` FROM record_links l
			JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
			JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
			JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
			WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.source_id = $5 AND l.relation_id = $6
			AND anchor.archived_at IS NULL AND r.archived_at IS NULL AND `+rowVis+`
			AND (definition.target_field_id IS NULL OR $4::boolean OR EXISTS (
				SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
					(r.tenant_id, r.project_id, r.type_id, definition.target_field_id) AND `+selReadR+`))`+localTail,
			access.actor.TenantID(), access.projectID, access.memberID(), access.admin, anchor.ID, local.source.RelationID,
			local.source.WorkflowIDs, filterJSON, at, position.ProjectID, recordID, limit)
	default:
		rows, qErr = access.tx.QueryContext(ctx, projection+` FROM record_links l
			JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
			JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
			JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
			WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.target_id = $5 AND l.relation_id = $6
			AND anchor.archived_at IS NULL AND r.archived_at IS NULL AND `+rowVis+`
			AND (definition.target_field_id IS NULL OR $4::boolean OR EXISTS (
				SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
					(anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id) AND `+selReadAnchor+`))`+localTail,
			access.actor.TenantID(), access.projectID, access.memberID(), access.admin, anchor.ID, local.source.RelationID,
			local.source.WorkflowIDs, filterJSON, at, position.ProjectID, recordID, limit)
	}
	return scanRows(rows, qErr, scanDetailRelatedRow)
}

func scanDetailRelatedRow(row scanner) (detailRelatedRow, error) {
	var candidate detailRelatedRow
	err := row.Scan(&candidate.ProjectID, &candidate.RecordID, &candidate.at)
	return candidate, err
}

func effectiveRecordRelatedViewOperations(settings RecordRelatedViewSettings, view configmodel.ProjectDetailRelatedView) *RecordRelatedViewOperations {
	if settings.HasOverride {
		return settings.Operations
	}
	return view.DefaultOperations
}

func readRecordRelatedViewSettings(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView) (RecordRelatedViewSettings, error) {
	settings := RecordRelatedViewSettings{ViewID: view.definition.ID, FormID: view.formID, ConfigRevision: anchor.configRevision}
	if view.definition.Collaborators == nil {
		return settings, nil
	}
	var raw []byte
	err := anchor.access.tx.QueryRowContext(ctx, `SELECT revision,operations FROM record_related_view_settings
		WHERE (tenant_id,project_id,record_id,config_revision,form_id,view_id) = ($1,$2,$3,$4,$5,$6)`,
		anchor.access.actor.TenantID(), anchor.ProjectID, anchor.ID, anchor.configRevision, view.formID, view.definition.ID).
		Scan(&settings.Revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	if err == nil && raw != nil {
		settings.HasOverride = true
		settings.Operations = &RecordRelatedViewOperations{}
		err = json.Unmarshal(raw, settings.Operations)
	}
	return settings, err
}

func normalizeRecordRelatedViewOperations(input workitembiz.RecordRelatedViewQuery) (RecordRelatedViewOperations, error) {
	filter, err := configengine.NormalizeRecordQueryFilter(input.Filter)
	if err != nil {
		return RecordRelatedViewOperations{}, err
	}
	if (input.GroupColumnID != "" && !workitembiz.ConfigIdentifier.MatchString(input.GroupColumnID)) ||
		(input.SortColumnID != "" && !workitembiz.ConfigIdentifier.MatchString(input.SortColumnID)) {
		return RecordRelatedViewOperations{}, invalidRelatedViewOperationColumn()
	}
	direction := input.SortDirection
	if input.SortColumnID != "" && direction == "" {
		direction = "asc"
	}
	if (input.SortColumnID == "" && direction != "") || (direction != "" && direction != "asc" && direction != "desc") {
		return RecordRelatedViewOperations{}, invalid("invalid_related_view_sort", "请选择有效的关联视图排序方向")
	}
	return RecordRelatedViewOperations{Filter: filter, SortColumnID: input.SortColumnID, SortDirection: direction, GroupColumnID: input.GroupColumnID}, nil
}

func invalidRelatedViewOperationColumn() error {
	return invalid("invalid_related_view_column", "关联视图中没有可用于当前操作的列")
}

func recordRelatedViewOperationsScope(operations RecordRelatedViewOperations, base string) string {
	raw, _ := json.Marshal(operations)
	return recordQueryChecksum(append(append([]byte(base), 0), raw...))
}

type relatedViewOperationColumn struct {
	id, kind string
	mapped   bool
}

func recordRelatedViewOperationsColumns(operations RecordRelatedViewOperations, available []RecordRelatedViewColumn) ([]relatedViewOperationColumn, error) {
	var ids []string
	if operations.Filter != nil {
		ids = configengine.CollectRecordFilterFields(*operations.Filter, nil)
	}
	for _, id := range []string{operations.SortColumnID, operations.GroupColumnID} {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	columns := make([]relatedViewOperationColumn, 0, len(ids))
	for _, id := range ids {
		index := slices.IndexFunc(available, func(column RecordRelatedViewColumn) bool { return column.ID == id })
		if index < 0 {
			return nil, invalidRelatedViewOperationColumn()
		}
		definition := available[index]
		kind := definition.FieldKind
		if definition.Kind != "field" {
			kind = "text"
		}
		columns = append(columns, relatedViewOperationColumn{id: id, kind: kind, mapped: definition.Kind == "field"})
	}
	return columns, nil
}

type relatedViewOperationCursor struct {
	Version int    `json:"v"`
	Scope   string `json:"scope"`
	Graph   string `json:"revision"`
	Digest  string `json:"anchor"`
	detailRelatedRecordKey
}

func decodeRelatedViewOperationCursor(value, scope, graph string) (relatedViewOperationCursor, error) {
	if value == "" {
		return relatedViewOperationCursor{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "关联视图分页标识无效或不属于此查询")
	if len(value) > 2048 {
		return relatedViewOperationCursor{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return relatedViewOperationCursor{}, invalidCursor
	}
	var cursor relatedViewOperationCursor
	if err := json.Unmarshal(raw, &cursor); err != nil || cursor.Version != 2 || cursor.Scope != scope ||
		len(cursor.Digest) != len(recordQueryChecksum(nil)) || !workitembiz.ConfigIdentifier.MatchString(cursor.ProjectID) || !workitembiz.ValidWorkItemID(cursor.RecordID) {
		return relatedViewOperationCursor{}, invalidCursor
	}
	if cursor.Graph != graph {
		return relatedViewOperationCursor{}, conflict("stale_query_cursor", "关联视图的配置、关系或项目授权已更改，请重新加载")
	}
	return cursor, nil
}

func relatedViewOperationDigest(row detailRelatedRow) string {
	raw, _ := json.Marshal([]any{row.at.UTC(), row.groupKey, row.sortKey})
	return recordQueryChecksum(raw)
}

func scanRelatedViewOperationRow(row scanner) (detailRelatedRow, error) {
	var result detailRelatedRow
	var sources []byte
	if err := row.Scan(&result.ProjectID, &result.RecordID, &result.at, &sources, &result.groupKey, &result.groupLabel, &result.sortKey); err != nil {
		return detailRelatedRow{}, err
	}
	return result, json.Unmarshal(sources, &result.sourceIDs)
}

func projectDetailRelatedRows(ctx context.Context, anchor crossSpaceLinkReadAnchor, definitions []configmodel.ProjectRelatedViewColumn,
	rows []detailRelatedRow) ([]RecordRelatedViewItem, []RecordRelatedViewColumn, error) {
	items, err := projectDetailRelatedSummaries(ctx, anchor, rows)
	if err != nil {
		return nil, nil, err
	}
	readable, err := projectDetailRelatedCells(ctx, anchor.access, definitions, items)
	if err != nil {
		return nil, nil, err
	}
	columns := make([]RecordRelatedViewColumn, 0, len(definitions))
	for position, column := range definitions {
		if column.Kind == "field" && !readable[column.ID] {
			continue
		}
		columns = append(columns, relatedViewColumnDescriptor(column, position))
	}
	return items, columns, nil
}

func relatedViewColumnDescriptor(column configmodel.ProjectRelatedViewColumn, position int) RecordRelatedViewColumn {
	if column.Kind == "field" {
		return RecordRelatedViewColumn{ID: column.ID, Kind: column.Kind, Name: column.Name, Position: position, FieldKind: column.FieldKind}
	}
	name := map[string]string{"title": "工作项名称", "status": "状态", "type": "工作项类型", "project": "所属项目"}[column.Kind]
	return RecordRelatedViewColumn{ID: column.Kind, Kind: column.Kind, Name: name, Position: position}
}

func configuredRelatedViewColumns(definitions []configmodel.ProjectRelatedViewColumn) []RecordRelatedViewColumn {
	columns := make([]RecordRelatedViewColumn, len(definitions))
	for i, column := range definitions {
		columns[i] = relatedViewColumnDescriptor(column, i)
	}
	return columns
}

func projectDetailRelatedSummaries(ctx context.Context, anchor crossSpaceLinkReadAnchor, rows []detailRelatedRow) ([]RecordRelatedViewItem, error) {
	items := make([]RecordRelatedViewItem, len(rows))
	if len(rows) == 0 {
		return items, nil
	}
	projectIDs := make([]string, 0, len(rows))
	recordIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		projectIDs = append(projectIDs, row.ProjectID)
		recordIDs = append(recordIDs, row.RecordID)
	}
	const body = ` SELECT selected.ordinality, r.project_id, project.name,
		r.id,r.type_id,kind.name,r.title,r.status,` + recordLinkStatusLabelSQL + `,project.admin
		FROM unnest($3::text[],$4::uuid[]) WITH ORDINALITY AS selected(project_id,record_id,ordinality)
		JOIN accessible_projects project ON project.id = selected.project_id
		JOIN records r ON (r.tenant_id,r.project_id,r.id) = ($1,selected.project_id,selected.record_id)
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id) = (r.tenant_id,r.project_id,r.type_id)
		JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision) = (r.tenant_id,r.project_id,r.config_revision)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key) =
			(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE r.archived_at IS NULL AND `
	var (
		result *sql.Rows
		err    error
	)
	if anchor.access.actor.IsApplication() {
		result, err = anchor.access.tx.QueryContext(ctx, `WITH `+sqlCrossSpaceAppProjectsCTE+body+
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("''"), authzsql.Ref("project.admin"), authzsql.NotDeleted),
			anchor.access.actor.TenantID(), anchor.access.actor.InstallationID(), projectIDs, recordIDs)
	} else {
		result, err = anchor.access.tx.QueryContext(ctx, `WITH `+sqlCrossSpaceMemberProjectsCTE+body+
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("project.admin"), authzsql.NotDeleted),
			anchor.access.actor.TenantID(), anchor.access.actor.MemberID(), projectIDs, recordIDs)
	}
	if err != nil {
		return nil, err
	}
	defer result.Close()
	targets := make([]workItemRevisionTarget, 0, len(rows))
	for result.Next() {
		var position int
		var item RecordRelatedViewItem
		var admin bool
		if err := result.Scan(&position, &item.ProjectID, &item.ProjectName, &item.RecordID, &item.TypeID, &item.TypeName,
			&item.Title, &item.Status, &item.StatusLabel, &admin); err != nil {
			return nil, err
		}
		item.SourceIDs = rows[position-1].sourceIDs
		item.GroupKey, item.GroupLabel = rows[position-1].groupKey, rows[position-1].groupLabel
		item.Values = make(map[string]json.RawMessage)
		items[position-1] = item
		targets = append(targets, workItemRevisionTarget{
			workItemRevisionKey: workItemRevisionKey{projectID: item.ProjectID, recordID: item.RecordID},
			admin:               admin,
		})
	}
	if err := result.Err(); err != nil {
		return nil, err
	}
	revisions, err := loadWorkItemRevisionScope(ctx, anchor.access.tx, anchor.access.actor, targets, authzsql.Active)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Revision = revisions[workItemRevisionKey{projectID: items[i].ProjectID, recordID: items[i].RecordID}]
	}
	return slices.DeleteFunc(items, func(item RecordRelatedViewItem) bool { return item.Revision == "" }), nil
}

type detailRelatedCells struct {
	positions  []int
	projectIDs []string
	recordIDs  []string
	columnIDs  []string
	fieldIDs   []string
	fieldKeys  []string
	fieldKinds []string
}

func collectDetailRelatedCells(columns []configmodel.ProjectRelatedViewColumn, items []RecordRelatedViewItem) detailRelatedCells {
	var selected detailRelatedCells
	for position, item := range items {
		for _, sourceID := range item.SourceIDs {
			for _, column := range columns {
				for _, mapping := range column.Mappings {
					if mapping.SourceID != sourceID {
						continue
					}
					selected.positions = append(selected.positions, position)
					selected.projectIDs = append(selected.projectIDs, item.ProjectID)
					selected.recordIDs = append(selected.recordIDs, item.RecordID)
					selected.columnIDs = append(selected.columnIDs, column.ID)
					selected.fieldIDs = append(selected.fieldIDs, mapping.FieldID)
					selected.fieldKeys = append(selected.fieldKeys, mapping.FieldKey)
					selected.fieldKinds = append(selected.fieldKinds, column.FieldKind)
				}
			}
		}
	}
	return selected
}

func projectDetailRelatedCells(ctx context.Context, access recordAccess, columns []configmodel.ProjectRelatedViewColumn,
	items []RecordRelatedViewItem) (map[string]bool, error) {
	selected := collectDetailRelatedCells(columns, items)
	readable := make(map[string]bool)
	if len(selected.positions) == 0 {
		return readable, nil
	}
	const body = ` SELECT wanted.item, wanted.column_id, field.kind, r.attributes->field.id,
		CASE WHEN field.kind IN ('select','multi_select') THEN COALESCE((SELECT jsonb_agg(jsonb_build_object('id',opt.id,'label',opt.label))
			FROM field_options opt WHERE (opt.tenant_id,opt.project_id,opt.type_id,opt.field_id) =
			(field.tenant_id,field.project_id,field.type_id,field.id)), '[]'::jsonb) ELSE '[]'::jsonb END
		FROM unnest($3::integer[],$4::text[],$5::uuid[],$6::text[],$7::text[],$8::text[],$9::text[]) WITH ORDINALITY AS
			wanted(item,project_id,record_id,column_id,field_id,field_key,field_kind,ordinality)
		JOIN accessible_projects project ON project.id = wanted.project_id
		JOIN records r ON (r.tenant_id,r.project_id,r.id) = ($1,wanted.project_id,wanted.record_id)
		JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id) = (r.tenant_id,r.project_id,r.type_id)
			AND field.kind = wanted.field_kind
			AND ((wanted.field_id <> '' AND field.id = wanted.field_id) OR (wanted.field_key <> '' AND field.key = wanted.field_key))
		WHERE `
	var (
		rows *sql.Rows
		err  error
	)
	if access.actor.IsApplication() {
		rows, err = access.tx.QueryContext(ctx, `WITH `+sqlCrossSpaceAppProjectsCTE+body+
			authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))+` ORDER BY wanted.ordinality`,
			access.actor.TenantID(), access.actor.InstallationID(), selected.positions, selected.projectIDs, selected.recordIDs, selected.columnIDs, selected.fieldIDs, selected.fieldKeys, selected.fieldKinds)
	} else {
		rows, err = access.tx.QueryContext(ctx, `WITH `+sqlCrossSpaceMemberProjectsCTE+body+
			authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("project.admin"))+` ORDER BY wanted.ordinality`,
			access.actor.TenantID(), access.actor.MemberID(), selected.positions, selected.projectIDs, selected.recordIDs, selected.columnIDs, selected.fieldIDs, selected.fieldKeys, selected.fieldKinds)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type cellKey struct {
		item   int
		column string
	}
	seen := make(map[cellKey]bool)
	for rows.Next() {
		var itemIndex int
		var columnID, kind string
		var payload, rawOptions []byte
		if err := rows.Scan(&itemIndex, &columnID, &kind, &payload, &rawOptions); err != nil {
			return nil, err
		}
		key := cellKey{itemIndex, columnID}
		if seen[key] {
			continue
		}
		seen[key], readable[columnID] = true, true
		if len(payload) == 0 {
			continue
		}
		item := &items[itemIndex]
		item.Values[columnID] = json.RawMessage(payload)
		field := configmodel.Field{Kind: kind}
		if kind == "select" || kind == "multi_select" {
			if err := json.Unmarshal(rawOptions, &field.Options); err != nil {
				return nil, err
			}
		}
		if label, ok := panoramaDisplayValue(field, payload); ok {
			if item.DisplayValues == nil {
				item.DisplayValues = make(map[string]string)
			}
			item.DisplayValues[columnID] = label
		}
	}
	return readable, rows.Err()
}

func hasRelatedViewWriteFilter(view configmodel.ProjectDetailRelatedView) bool {
	return view.Collaborators != nil || (view.DefaultOperations != nil && view.DefaultOperations.Filter != nil)
}

func requireLocalRelatedViewWriteFilter(ctx context.Context, access recordAccess, anchorID string, configRevision int64, viewID string, recordIDs []string) error {
	view, err := findConfiguredDetailLinkView(ctx, access, anchorID, configRevision, viewID)
	if err != nil {
		return err
	}
	if !hasRelatedViewWriteFilter(view.definition) {
		return nil
	}
	record, err := loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, anchorID)
	if err != nil {
		return err
	}
	anchor := crossSpaceLinkReadAnchor{crossSpaceLinkRecord: record, access: access, configRevision: configRevision}
	targets := make([]workitembiz.RelatedViewAttachTarget, len(recordIDs))
	for i, id := range recordIDs {
		targets[i] = workitembiz.RelatedViewAttachTarget{ProjectID: access.projectID, RecordID: id}
	}
	return requireRelatedViewWriteFilter(ctx, anchor, view, targets)
}

func requireRelatedViewWriteFilter(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView, targets []workitembiz.RelatedViewAttachTarget) error {
	settings, err := readRecordRelatedViewSettings(ctx, anchor, view)
	if err != nil {
		return err
	}
	effective := effectiveRecordRelatedViewOperations(settings, view.definition)
	if effective == nil || effective.Filter == nil {
		return nil
	}
	if anchor.access.actor.IsApplication() {
		if err := appInstallationAccess(ctx, anchor.access.tx, anchor.access.actor, applicationScopeWorkItemsRead, false); err != nil {
			return err
		}
	}
	sources, _, err := resolveDetailRelatedSources(ctx, anchor, view)
	if err != nil {
		return err
	}
	matches, err := countMatchedRelatedViewTargetsStatic(ctx, anchor, sources, targets, view.definition.Columns, effective.Filter)
	if err != nil {
		return err
	}
	if matches != len(targets) {
		return conflict("related_view_saved_filter_mismatch", "工作项不符合关联视图当前的共享筛选条件，或当前身份无权读取筛选字段")
	}
	return nil
}

type crossSpaceLinkRecord struct {
	crossspacemodel.CrossSpaceRecordEndpoint
	flowKey        string
	businessLineID string
	draftValues    []byte
	draftPathLinks []byte
	typeDisabled   bool
}

func (record crossSpaceLinkRecord) matches(endpoint crossspacemodel.CrossSpaceRelationEndpoint) bool {
	return record.SpaceID == endpoint.SpaceID && record.ProjectID == endpoint.ProjectID && record.TypeID == endpoint.TypeID &&
		(len(endpoint.WorkflowIDs) == 0 || slices.Contains(endpoint.WorkflowIDs, record.flowKey))
}

type crossSpaceLinkReadAnchor struct {
	crossSpaceLinkRecord
	access         recordAccess
	configRevision int64
}

type crossSpaceLinkSelection struct {
	relationID string
	direction  string
}

type crossSpaceResolvedRelatedView struct {
	configured      configuredDetailLinkView
	source          configmodel.ProjectDetailRelatedViewSource
	bindingRevision int64
	relation        crossspacemodel.CrossSpaceRelation
	selection       crossSpaceLinkSelection
	peer            crossspacemodel.CrossSpaceRelationEndpoint
}

func loadCrossSpaceLinkRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (crossSpaceLinkRecord, error) {
	var row crossSpaceLinkRecord
	err := tx.QueryRowContext(ctx, `SELECT r.id, r.type_id, r.title, r.status, r.revision, p.id, p.name, p.space_id,
		COALESCE(r.flow_key, ''), COALESCE(r.business_line_id, ''), kind.disabled
		FROM records r JOIN active_projects p ON (p.tenant_id, p.id) = (r.tenant_id, r.project_id)
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND r.archived_at IS NULL`, tenantID, projectID, recordID).
		Scan(&row.ID, &row.TypeID, &row.Title, &row.Status, &row.Revision, &row.ProjectID, &row.ProjectName,
			&row.SpaceID, &row.flowKey, &row.businessLineID, &row.typeDisabled)
	if errors.Is(err, sql.ErrNoRows) {
		return row, invisibleRecord()
	}
	return row, err
}

func readCrossSpaceLinkAnchorAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, recordID string) (crossSpaceLinkReadAnchor, error) {
	if automationExecutionForActor(ctx, actor) != nil {
		return crossSpaceLinkReadAnchor{}, applicationOperationForbidden()
	}
	if !workitembiz.ConfigIdentifier.MatchString(projectID) || !workitembiz.ValidWorkItemID(recordID) {
		return crossSpaceLinkReadAnchor{}, invalid("invalid_cross_space_link", "跨空间关联或工作项标识无效")
	}
	revision, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return crossSpaceLinkReadAnchor{}, err
	}
	access := newRecordAccess(tx, actor, projectID)
	access.admin = admin
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return crossSpaceLinkReadAnchor{}, err
	}
	record, err := loadCrossSpaceLinkRecord(ctx, tx, actor.TenantID(), projectID, recordID)
	return crossSpaceLinkReadAnchor{crossSpaceLinkRecord: record, access: access, configRevision: revision}, err
}

func crossSpaceCursorScope(actor workitembiz.Actor, projectID, recordID, relationID, search string, revisions ...string) string {
	data, _ := json.Marshal(append([]string{"cross_space_record_links", actor.TenantID(), actor.MemberID(),
		actor.ApplicationID(), actor.InstallationID(), projectID, recordID, relationID, search}, revisions...))
	return recordQueryChecksum(data)
}

func resolveConfiguredCrossSpaceRelatedView(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView,
	source configmodel.ProjectDetailRelatedViewSource) (crossSpaceResolvedRelatedView, error) {
	if source.CrossSpaceFieldID == "" {
		return crossSpaceResolvedRelatedView{}, recordLinkViewUnavailable()
	}
	bindingRevision, relation, err := crossSpaceRelatedViewBinding(ctx, anchor, view.anchorType, source.CrossSpaceFieldID)
	if err != nil {
		return crossSpaceResolvedRelatedView{}, err
	}
	resolved := crossSpaceResolvedRelatedView{configured: view, source: source, bindingRevision: bindingRevision, relation: relation}
	if relation.State == crossSpaceRelationActive {
		switch {
		case anchor.matches(relation.Source):
			resolved.selection = crossSpaceLinkSelection{relationID: relation.ID, direction: recordLinkOutbound}
			resolved.peer = relation.Target
		case anchor.matches(relation.Target):
			resolved.selection = crossSpaceLinkSelection{relationID: relation.ID, direction: recordLinkInbound}
			resolved.peer = relation.Source
		}
	}
	if resolved.selection.relationID != "" && len(source.WorkflowIDs) != 0 {
		workflowIDs := source.WorkflowIDs
		if len(resolved.peer.WorkflowIDs) != 0 {
			workflowIDs = slices.DeleteFunc(slices.Clone(workflowIDs), func(id string) bool {
				return !slices.Contains(resolved.peer.WorkflowIDs, id)
			})
		}
		if len(workflowIDs) == 0 {
			resolved.selection = crossSpaceLinkSelection{}
		}
		resolved.peer.WorkflowIDs = workflowIDs
	}
	return resolved, nil
}

func crossSpaceRelatedViewBinding(ctx context.Context, anchor crossSpaceLinkReadAnchor, kind configmodel.ProjectWorkItemType, fieldID string) (int64, crossspacemodel.CrossSpaceRelation, error) {
	if !slices.ContainsFunc(kind.CrossSpaceFields, func(field crossspacemodel.ProjectCrossSpaceFieldDefinition) bool {
		return field.ID == fieldID && field.Applies(crossSpaceFieldDetail, anchor.flowKey)
	}) {
		return 0, crossspacemodel.CrossSpaceRelation{}, nil
	}
	tx, tenantID := anchor.access.tx, anchor.access.actor.TenantID()
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_cross_space_field_binding_revisions
		WHERE tenant_id = $1 AND project_id = $2), 0)`, tenantID, anchor.ProjectID).Scan(&revision); err != nil {
		return 0, crossspacemodel.CrossSpaceRelation{}, err
	}
	var relationID string
	err := tx.QueryRowContext(ctx, `SELECT relation_id FROM project_cross_space_field_bindings
		WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3 AND field_id = $4`,
		tenantID, anchor.ProjectID, anchor.TypeID, fieldID).Scan(&relationID)
	if errors.Is(err, sql.ErrNoRows) || relationID == "" {
		return revision, crossspacemodel.CrossSpaceRelation{}, nil
	}
	if err != nil {
		return 0, crossspacemodel.CrossSpaceRelation{}, err
	}
	relation, err := loadCrossSpaceRelation(ctx, tx, tenantID, relationID)
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Code == "cross_space_relation_not_found" {
		return revision, crossspacemodel.CrossSpaceRelation{ID: relationID}, nil
	}
	return revision, relation, err
}

func loadCrossSpaceRelation(ctx context.Context, tx *sql.Tx, tenantID, relationID string) (crossspacemodel.CrossSpaceRelation, error) {
	relation, err := crossspacemodel.ScanRelation(tx.QueryRowContext(ctx,
		`SELECT `+crossSpaceRelationColumns+` FROM cross_space_relations WHERE tenant_id = $1 AND id = $2`,
		tenantID, relationID))
	if errors.Is(err, sql.ErrNoRows) {
		return crossspacemodel.CrossSpaceRelation{}, missing("cross_space_relation_not_found", "跨空间关系不存在或无法访问")
	}
	return relation, err
}
