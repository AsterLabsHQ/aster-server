package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"ones.local/backend/internal/authzsql"
)

type RecordRelatedViewColumn struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Position  int    `json:"position"`
	FieldKind string `json:"fieldKind,omitempty"`
}

type RecordRelatedViewItem struct {
	ProjectID     string                     `json:"projectId"`
	ProjectName   string                     `json:"projectName"`
	RecordID      string                     `json:"recordId"`
	TypeID        string                     `json:"typeId"`
	TypeName      string                     `json:"typeName"`
	Title         string                     `json:"title"`
	Status        string                     `json:"status"`
	StatusLabel   string                     `json:"statusLabel,omitempty"`
	Revision      WorkItemRevision           `json:"revision"`
	SourceIDs     []string                   `json:"sourceIds"`
	Values        map[string]json.RawMessage `json:"values"`
	DisplayValues map[string]string          `json:"displayValues,omitempty"`
	GroupKey      *string                    `json:"groupKey,omitempty"`
	GroupLabel    string                     `json:"groupLabel,omitempty"`
}

type RecordRelatedViewPage struct {
	Name             string                    `json:"name"`
	Tree             *RecordTreePage           `json:"tree,omitempty"`
	Items            []RecordRelatedViewItem   `json:"items"`
	Columns          []RecordRelatedViewColumn `json:"columns"`
	OperationColumns []RecordRelatedViewColumn `json:"operationColumns,omitempty"`
	FormID           string                    `json:"formId"`
	AnchorRevision   WorkItemRevision          `json:"anchorRevision"`
	ConfigRevision   int64                     `json:"configRevision"`
	DefaultsApplied  bool                      `json:"defaultsApplied,omitempty"`
	SettingsApplied  bool                      `json:"settingsApplied,omitempty"`
	SettingsRevision int64                     `json:"settingsRevision,omitempty"`
	NextCursor       string                    `json:"nextCursor,omitempty"`
}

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

func (s *Store) ReadRecordRelatedView(ctx context.Context, actor Principal, projectID, recordID, viewID string,
	input RecordPageQuery) (RecordRelatedViewPage, error) {
	return s.readRecordRelatedViewPage(ctx, actor, projectID, recordID, viewID, input, nil, false, nil)
}

func (s *Store) QueryRecordRelatedView(ctx context.Context, actor Principal, projectID, recordID, viewID string,
	input RecordRelatedViewQuery) (RecordRelatedViewPage, error) {
	operations, err := normalizeRecordRelatedViewOperations(input)
	if err != nil {
		return RecordRelatedViewPage{}, err
	}
	tree := input.treeQuery()
	return s.readRecordRelatedViewPage(ctx, actor, projectID, recordID, viewID, input.RecordPageQuery, &operations, input.SkipViewDefaults, &tree)
}

func (s *Store) readRecordRelatedViewPage(ctx context.Context, actor Principal, projectID, recordID, viewID string,
	input RecordPageQuery, requested *RecordRelatedViewOperations, skipViewDefaults bool, treeInput *RecordTreeQuery) (RecordRelatedViewPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return RecordRelatedViewPage{}, err
	}
	if !configIdentifier.MatchString(viewID) {
		return RecordRelatedViewPage{}, invalid("invalid_view_id", "请选择有效的关联视图")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordRelatedViewPage{}, err
	}
	defer tx.Rollback()
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID)
	if err != nil {
		return RecordRelatedViewPage{}, err
	}
	view, err := findConfiguredDetailLinkView(ctx, anchor.access, recordID, anchor.configRevision, viewID)
	if err != nil {
		return RecordRelatedViewPage{}, err
	}
	if view.definition.Mode == "tree" {
		if treeInput == nil {
			return RecordRelatedViewPage{}, invalid("record_related_view_tree_query_required", "详情树请使用关联视图查询接口")
		}
		if requested != nil && requested.Active() || skipViewDefaults {
			return RecordRelatedViewPage{}, invalid("invalid_related_tree_query", "详情树查询不能使用列表筛选、排序或设置覆盖")
		}
		page, err := readConfiguredDetailTree(ctx, anchor, view, *treeInput)
		if err != nil {
			return RecordRelatedViewPage{}, err
		}
		return page, tx.Commit()
	}
	if treeInput != nil && (treeInput.ParentID != "" || treeInput.ParentLevel != 0 || treeInput.ExpandDepth != 0 || treeInput.Search != "") {
		return RecordRelatedViewPage{}, invalid("invalid_related_tree_query", "树形查询选项仅适用于树模式")
	}
	sources, graph, err := resolveDetailRelatedSources(ctx, anchor, view)
	if err != nil {
		return RecordRelatedViewPage{}, err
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
			return RecordRelatedViewPage{}, err
		}
		scope = recordQueryChecksum([]byte(scope + "\x00instance-settings"))
		graph = recordQueryChecksum([]byte(graph + "\x00" + strconv.FormatInt(settings.Revision, 10)))
		if err := checkRelatedViewSettingsCursorGraph(input.Cursor, scope, graph); err != nil {
			return RecordRelatedViewPage{}, err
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
		return RecordRelatedViewPage{}, err
	}
	name, err := readRelatedViewName(ctx, anchor, view)
	if err != nil {
		return RecordRelatedViewPage{}, err
	}
	page := RecordRelatedViewPage{Name: name, FormID: view.formID, AnchorRevision: view.anchorRevision,
		ConfigRevision: anchor.configRevision, DefaultsApplied: inherited, SettingsApplied: settings.HasOverride}
	if settings.HasOverride {
		page.SettingsRevision = settings.Revision
	}
	var rows []detailRelatedRow
	if requested != nil || activeOperations {
		base := newRelatedViewSQL(anchor)
		candidates, err := base.candidates(sources, nil)
		if err != nil {
			return RecordRelatedViewPage{}, err
		}
		if requested != nil {
			page.OperationColumns, err = discoverRelatedViewOperationColumns(ctx, base, candidates, view.definition.Columns, len(sources) > 0)
			if err != nil {
				return RecordRelatedViewPage{}, err
			}
		}
		if activeOperations {
			available := page.OperationColumns
			if inherited || settings.HasOverride {
				// Saved operations use published column types. Row-level field
				// readability still applies even when the capability list is empty.
				available = configuredRelatedViewColumns(view.definition.Columns)
			}
			rows, err = queryRecordRelatedViewOperations(ctx, base, candidates, view.definition.Columns, available,
				operations, operationPosition, limit+1)
			if err != nil {
				return RecordRelatedViewPage{}, err
			}
		}
	}
	if !activeOperations {
		rows, err = readDetailRelatedCandidates(ctx, anchor, sources, position, limit+1)
		if err != nil {
			return RecordRelatedViewPage{}, err
		}
	}
	if len(rows) > limit {
		last := rows[limit-1]
		raw, err := relatedViewContinuation(last, scope, operationScope, graph)
		if err != nil {
			return RecordRelatedViewPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		rows = rows[:limit]
	}
	page.Items, page.Columns, err = projectDetailRelatedRows(ctx, anchor, view.definition.Columns, rows)
	if err != nil {
		return RecordRelatedViewPage{}, err
	}
	return page, tx.Commit()
}

func readConfiguredDetailTree(ctx context.Context, anchor crossSpaceLinkReadAnchor, configured configuredDetailLinkView,
	input RecordTreeQuery,
) (RecordRelatedViewPage, error) {
	view := SavedView{ID: configured.definition.ID, ViewInput: relatedTreeViewInput(configured.definition, configured.anchorType.ID)}
	tree, _, err := projectTreeViewDefinition(&configured.config, view.ViewInput)
	if err != nil {
		return RecordRelatedViewPage{}, conflict("stale_related_tree_view", "详情树或其层级已更改，请重新打开详情")
	}
	digest := sha256.Sum256([]byte("record-related-tree:v1\x00" + configured.formID + "\x00" + string(configured.anchorRevision)))
	viewRevision := ProjectViewReadRevision(hex.EncodeToString(digest[:]))
	page, err := queryRecordTree(ctx, anchor.access, tree, view, anchor.configRevision, viewRevision, anchor.ID, input)
	if err != nil {
		return RecordRelatedViewPage{}, err
	}
	name, err := readRelatedViewName(ctx, anchor, configured)
	if err != nil {
		return RecordRelatedViewPage{}, err
	}
	return RecordRelatedViewPage{Name: name, Tree: &page, Items: []RecordRelatedViewItem{}, Columns: []RecordRelatedViewColumn{},
		FormID: configured.formID, AnchorRevision: configured.anchorRevision, ConfigRevision: anchor.configRevision}, nil
}

func checkRelatedViewSettingsCursorGraph(value, scope, graph string) error {
	if value == "" || len(value) > 2048 {
		return nil
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return nil
	}
	// A save/reset can switch the cursor between plain and operation paging.
	// Both cursor formats use these keys, so check the graph before decoding
	// their version-specific fields.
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
		position.At.IsZero() || !configIdentifier.MatchString(position.ProjectID) || !ValidWorkItemID(position.RecordID) {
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

func detailRelatedPeerProjectStamp(ctx context.Context, access recordAccess, peer CrossSpaceRelationEndpoint) (string, error) {
	projects, identity, _ := crossSpaceAccessibleProjects(access.actor)
	var stamp string
	err := access.tx.QueryRowContext(ctx, `WITH `+projects+` SELECT COALESCE(md5(jsonb_agg(
		jsonb_build_array(p.id,p.current_config_revision,p.admin) ORDER BY p.id COLLATE "C")::text), '')
		FROM accessible_projects p
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id) = ($1,p.id,$4)
		WHERE p.space_id = $3 AND p.id = $5`,
		access.actor.TenantID, identity, peer.SpaceID, peer.TypeID, peer.ProjectID).Scan(&stamp)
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
		projects, identity, member := crossSpaceAccessibleProjects(actor)
		args := []any{actor.TenantID, identity, anchor.ProjectID, anchor.ID, recordID, anchor.flowKey, limit,
			cross.selection.relationID, cross.selection.direction, position.ProjectID, at}
		filter, err := crossSpaceRelatedViewReadClause(cross.source, member, &args)
		if err != nil {
			return nil, err
		}
		return queryRows(ctx, access.tx, scanDetailRelatedRow, `WITH `+projects+` `+projection+crossSpaceLinkReadFrom(actor)+`
			AND ($11::timestamptz IS NULL OR (r.created_at,r.project_id COLLATE "C",r.id) < ($11,$10::text COLLATE "C",$5::uuid))`+
			filter+order+` LIMIT $7`, args...)
	}
	args := []any{access.actor.TenantID, access.projectID, access.memberID(), access.admin}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	from, err := source.local.detailReadFrom(recordLinkReadParameters{
		tenant: "$1", project: "$2", member: "$3", admin: "$4",
	}, anchor.ID, bind)
	if err != nil {
		return nil, err
	}
	if at != nil {
		from += ` AND (r.created_at,r.project_id COLLATE "C",r.id) < (` + bind(*at) + `::timestamptz,` +
			bind(position.ProjectID) + `::text COLLATE "C",` + bind(*recordID) + `::uuid)`
	}
	limitParam := bind(limit)
	return queryRows(ctx, access.tx, scanDetailRelatedRow, projection+from+order+` LIMIT `+limitParam, args...)
}

func (view *recordLinkView) detailReadFrom(params recordLinkReadParameters, anchorID string, bind func(any) string) (string, error) {
	var from string
	if view.source.TypeID != "" {
		peerTable := params.peerTable
		if peerTable == "" {
			peerTable = "records"
		}
		from = ` FROM ` + peerTable + ` r WHERE r.tenant_id = ` + params.tenant + ` AND r.project_id = ` + params.project +
			` AND r.type_id = ` + bind(view.source.TypeID) + ` AND r.archived_at IS NULL AND ` +
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref(params.member), authzsql.Ref(params.admin), authzsql.NotDeleted)
	} else {
		sourceAlias, targetAlias, anchorColumn := "r", "anchor", "target_id"
		if view.source.Direction == recordLinkOutbound {
			sourceAlias, targetAlias, anchorColumn = "anchor", "r", "source_id"
		}
		params.anchor = bind(anchorID)
		from = parameterizedRecordLinkReadFrom(sourceAlias, targetAlias, anchorColumn, params) +
			" AND l.relation_id = " + bind(view.source.RelationID)
	}
	filter, err := view.filterPredicateWithReadAccess(bind, authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Ref(params.member), authzsql.Ref(params.admin)))
	return from + filter, err
}

func scanDetailRelatedRow(row scanner) (detailRelatedRow, error) {
	var candidate detailRelatedRow
	err := row.Scan(&candidate.ProjectID, &candidate.RecordID, &candidate.at)
	return candidate, err
}
