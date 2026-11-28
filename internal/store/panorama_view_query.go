package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

type PanoramaViewQueryInput struct {
	Search           string             `json:"search,omitempty"`
	Limit            int                `json:"limit,omitempty"`
	Cursor           string             `json:"cursor,omitempty"`
	Filter           *RecordQueryFilter `json:"filter,omitempty"`
	SortColumnID     string             `json:"sortColumnId,omitempty"`
	SortDirection    string             `json:"sortDirection,omitempty"`
	GroupColumnID    string             `json:"groupColumnId,omitempty"`
	SkipViewDefaults bool               `json:"skipViewDefaults,omitempty"`
}

type PanoramaViewItem struct {
	Project        Project           `json:"project"`
	SpaceName      string            `json:"spaceName"`
	TypeName       string            `json:"typeName"`
	StatusName     string            `json:"statusName,omitempty"`
	StatusCategory string            `json:"statusCategory,omitempty"`
	GroupValue     *string           `json:"groupValue,omitempty"`
	Record         RecordQueryItem   `json:"record"`
	DisplayValues  map[string]string `json:"displayValues,omitempty"`
}

type PanoramaViewPage struct {
	Items        []PanoramaViewItem `json:"items"`
	ViewRevision int64              `json:"viewRevision"`
	NextCursor   string             `json:"nextCursor,omitempty"`
}

type panoramaQuerySource struct {
	source               PanoramaViewSource
	access               recordAccess
	fixedViewID          string
	project              Project
	spaceName            string
	typeName             string
	configRevision       int64
	mappings             []panoramaQueryColumn
	operationsDisallowed bool
	teamWorkloadEnabled  bool
	workloadNodeIDs      []string
	overallSchedule      *WorkItemOverallSchedule
	isTask               bool
}

type panoramaQueryColumn struct {
	id    string
	field Field
}

type panoramaQueryRow struct {
	source int
	recordQueryRow
	displayValues              map[string]string
	statusName, statusCategory string
	groupValue, sortValue      *string
}

func (s *Store) QueryPanoramaView(ctx context.Context, actor Principal, viewID string, input PanoramaViewQueryInput) (PanoramaViewPage, error) {
	if actor.IsApplication() {
		return PanoramaViewPage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) {
		return PanoramaViewPage{}, invalid("invalid_panorama_view", "请提供有效的全景视图标识")
	}
	queryInput := RecordQueryInput{Search: input.Search, Limit: input.Limit}
	if err := normalizeRecordQuery(&queryInput); err != nil {
		return PanoramaViewPage{}, err
	}
	requested, err := normalizePanoramaOperations(PanoramaViewOperations{
		Filter: input.Filter, SortColumnID: input.SortColumnID, SortDirection: input.SortDirection, GroupColumnID: input.GroupColumnID,
	})
	if err != nil {
		return PanoramaViewPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaViewPage{}, err
	}
	defer tx.Rollback()
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaViewPage{}, err
	}
	order := recordQueryOrderFor(view.Sort, SavedView{})
	sources, err := loadPanoramaQuerySources(ctx, tx, actor, view, true)
	if err != nil {
		return PanoramaViewPage{}, err
	}
	scope, state, err := panoramaQueryFingerprints(actor, view, queryInput.Search, sources, requested, input.SkipViewDefaults)
	if err != nil {
		return PanoramaViewPage{}, err
	}
	operations := requested
	inherited := !requested.active() && !input.SkipViewDefaults && view.DefaultOperations != nil
	if inherited {
		operations = *view.DefaultOperations
	}
	var candidates []panoramaQueryRow
	if operations.active() {
		position, err := decodePanoramaOperationCursor(input.Cursor, scope, state, view.Revision, true)
		if err != nil {
			return PanoramaViewPage{}, err
		}
		kinds := panoramaOperationKinds(view, sources)
		if inherited && !validPanoramaDefaultOperations(operations, kinds) {
			return PanoramaViewPage{}, conflict("panorama_view_defaults_unavailable", "部分默认筛选、排序或分组已不可用，可在当前查询中跳过默认设置")
		}
		candidates, err = queryPanoramaOperationCandidates(ctx, tx, sources, queryInput, order, operations, kinds, position)
		if err != nil {
			return PanoramaViewPage{}, err
		}
	} else {
		position, err := decodePanoramaViewCursor(input.Cursor, scope, state, view.Revision, order)
		if err != nil {
			return PanoramaViewPage{}, err
		}
		candidates, err = queryPanoramaCandidates(ctx, tx, sources, queryInput, order, position)
		if err != nil {
			return PanoramaViewPage{}, err
		}
	}
	page := PanoramaViewPage{Items: make([]PanoramaViewItem, 0, min(len(candidates), queryInput.Limit)), ViewRevision: view.Revision}
	if len(candidates) > queryInput.Limit {
		candidates = candidates[:queryInput.Limit]
		last := candidates[len(candidates)-1]
		projectID := sources[last.source].source.ProjectID
		if operations.active() {
			page.NextCursor, err = encodePanoramaOperationCursor(scope, state, view.Revision, last, projectID)
		} else {
			page.NextCursor, err = encodePanoramaViewCursor(scope, state, view.Revision, order, last, projectID)
		}
		if err != nil {
			return PanoramaViewPage{}, err
		}
	}
	if err := populatePanoramaQueryCells(ctx, tx, sources, candidates); err != nil {
		return PanoramaViewPage{}, err
	}
	if err := populatePanoramaQueryStatuses(ctx, tx, actor.TenantID, sources, candidates); err != nil {
		return PanoramaViewPage{}, err
	}
	for _, row := range candidates {
		source := sources[row.source]
		page.Items = append(page.Items, PanoramaViewItem{Project: source.project, SpaceName: source.spaceName,
			TypeName: source.typeName, StatusName: row.statusName, StatusCategory: row.statusCategory,
			GroupValue: row.groupValue, Record: row.RecordQueryItem, DisplayValues: row.displayValues})
	}
	return page, tx.Commit()
}

func loadPanoramaQuerySources(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, includeProject bool) ([]panoramaQuerySource, error) {
	sources := make([]panoramaQuerySource, 0, len(view.Sources))
	for _, source := range view.Sources {
		access, kind, revision, err := panoramaViewSourceAccess(ctx, tx, actor, source)
		if err != nil {
			if panoramaSourceUnavailable(err) {
				continue
			}
			return nil, err
		}
		entry := panoramaQuerySource{source: source, access: access, configRevision: revision, typeName: kind.Name,
			operationsDisallowed: kind.Visibility == participantsRecordVisibility || len(kind.ReadGroupIDs) != 0,
			teamWorkloadEnabled:  kind.ActionPolicy != nil && kind.ActionPolicy.TeamWorkload != nil,
			overallSchedule:      kind.OverallSchedule, isTask: kind.IsTask}
		if view.Scope == viewScopeFixed {
			entry.fixedViewID = view.ID
		}
		if includeProject {
			var project projectRow
			if err := tx.QueryRowContext(ctx, `SELECT `+projectRowColumns+`, CASE WHEN EXISTS (
				SELECT 1 FROM space_effective_members member WHERE (member.tenant_id, member.space_id, member.member_id) =
				(p.tenant_id, p.space_id, $3)) THEN space.name ELSE '' END
			FROM projects p JOIN spaces space ON (space.tenant_id, space.id) = (p.tenant_id, p.space_id)
			WHERE p.tenant_id = $1 AND p.id = $2`, actor.TenantID, source.ProjectID, actor.MemberID).
				Scan(append(project.targets(), &entry.spaceName)...); err != nil {
				return nil, err
			}
			entry.project = project.value()
		}
		fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
		for _, column := range view.Columns {
			for _, mapping := range column.Mappings {
				if mapping.ProjectID == source.ProjectID && mapping.TypeID == source.TypeID {
					field, exists := fields[mapping.FieldID]
					if exists && panoramaFieldKind(field) == view.columnKinds[column.ID] {
						entry.mappings = append(entry.mappings, panoramaQueryColumn{id: column.ID, field: field})
					}
					break
				}
			}
		}
		sources = append(sources, entry)
	}
	return sources, nil
}

func newPanoramaCandidateQuery(source panoramaQuerySource, argOffset int) *recordQueryStatement {
	query := newRecordQueryStatementAt(source.access, argOffset)
	if source.fixedViewID != "" {
		query.predicates = append(query.predicates, `EXISTS (SELECT 1 FROM panorama_view_records pinned
			WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) =
			(r.tenant_id, `+query.bind(source.fixedViewID)+`, r.project_id, r.id))`)
	}
	return query
}

func queryPanoramaCandidates(ctx context.Context, tx *sql.Tx, sources []panoramaQuerySource, input RecordQueryInput,
	order recordQueryOrder, position panoramaViewCursor) ([]panoramaQueryRow, error) {
	var candidates []panoramaQueryRow
	noFields := []string{}
	for i, source := range sources {
		query := newPanoramaCandidateQuery(source, 0)
		input.TypeIDs, input.Filter, input.FieldIDs = []string{source.source.TypeID}, source.source.Filter, &noFields
		if err := query.addCriteria(ctx, source.access, input, SavedView{}); err != nil {
			return nil, err
		}
		localPosition := query.addPanoramaCursor(position, order, source.source.ProjectID)
		statement := query.statement(input, SavedView{}, order, localPosition)
		rows, err := queryRows(ctx, tx, scanRecordQueryRow, statement, query.args...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			candidates = append(candidates, panoramaQueryRow{source: i, recordQueryRow: row})
		}
	}
	slices.SortFunc(candidates, func(a, b panoramaQueryRow) int {
		comparison := a.CreatedAt.Compare(b.CreatedAt)
		if order.title {
			comparison = strings.Compare(a.titleKey, b.titleKey)
		}
		if comparison == 0 {
			comparison = strings.Compare(sources[a.source].source.ProjectID, sources[b.source].source.ProjectID)
		}
		if comparison == 0 {
			comparison = strings.Compare(a.ID, b.ID)
		}
		if order.direction == "DESC" {
			return -comparison
		}
		return comparison
	})
	return candidates, nil
}

func (query *recordQueryStatement) addPanoramaCursor(position panoramaViewCursor, order recordQueryOrder, projectID string) recordQueryPosition {
	if position.ID == "" || position.ProjectID == projectID {
		return position.recordQueryPosition
	}
	comparison := cmp.Compare(projectID, position.ProjectID)
	if order.direction == "DESC" {
		comparison = -comparison
	}
	operator := order.comparison
	if comparison > 0 {
		operator += "="
	}
	query.predicates = append(query.predicates, order.key+" "+operator+" "+query.bindPositionKey(position.recordQueryPosition, order))
	return recordQueryPosition{}
}

// Read projected values only for the merged page so a wide column cannot be
// loaded once per candidate across every project.
func populatePanoramaQueryCells(ctx context.Context, tx *sql.Tx, sources []panoramaQuerySource, rows []panoramaQueryRow) error {
	indices := make(map[int][]int)
	for i, row := range rows {
		if len(sources[row.source].mappings) > 0 {
			indices[row.source] = append(indices[row.source], i)
		}
	}
	for sourceIndex, rowIndices := range indices {
		source := sources[sourceIndex]
		ids := make([]string, 0, len(rowIndices))
		for _, i := range rowIndices {
			ids = append(ids, rows[i].ID)
		}
		fieldIDs := make([]string, 0, len(source.mappings))
		for _, column := range source.mappings {
			fieldIDs = append(fieldIDs, column.field.ID)
		}
		input := RecordQueryInput{Limit: len(ids), FieldIDs: &fieldIDs}
		query := newRecordQueryStatement(source.access)
		query.predicates = append(query.predicates, "r.id = ANY("+query.bind(ids)+"::uuid[])")
		formulas, err := query.prepareFormulaProjection(ctx, source.access, &fieldIDs)
		if err != nil {
			return err
		}
		statement := query.statement(input, SavedView{}, recordQueryOrderFor(recordQueryCreatedDesc, SavedView{}), recordQueryPosition{})
		projected, err := queryRows(ctx, tx, scanRecordQueryRow, statement, query.args...)
		if err != nil {
			return err
		}
		if err := source.access.projectRecordQueryFormulas(ctx, projected, formulas, &fieldIDs, false); err != nil {
			return err
		}
		byID := indexBy(projected, func(row recordQueryRow) string { return row.ID })
		for _, i := range rowIndices {
			for _, column := range source.mappings {
				if value := byID[rows[i].ID].Values[column.field.ID]; len(value) != 0 {
					rows[i].Values[column.id] = value
					if label, ok := panoramaDisplayValue(column.field, value); ok {
						if rows[i].displayValues == nil {
							rows[i].displayValues = make(map[string]string)
						}
						rows[i].displayValues[column.id] = label
					}
				}
			}
		}
	}
	return nil
}

func panoramaDisplayValue(field Field, value json.RawMessage) (string, bool) {
	if (field.Kind == "number" || field.Kind == "percentage") && len(value) > 0 &&
		(value[0] == '-' || (value[0] >= '0' && value[0] <= '9')) {
		return string(value), true
	}
	return panoramaOptionLabel(field, value)
}

func panoramaOptionLabel(field Field, value json.RawMessage) (string, bool) {
	var ids []string
	switch field.Kind {
	case "select":
		var id string
		if err := json.Unmarshal(value, &id); err != nil || id == "" {
			return "", false
		}
		ids = []string{id}
	case "multi_select":
		if err := json.Unmarshal(value, &ids); err != nil || len(ids) == 0 {
			return "", false
		}
	default:
		return "", false
	}
	options := indexBy(field.Options, func(option Option) string { return option.ID })
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		option, exists := options[id]
		if !exists {
			return "", false
		}
		labels = append(labels, option.Label)
	}
	return strings.Join(labels, "、"), true
}

func populatePanoramaQueryStatuses(ctx context.Context, tx *sql.Tx, tenantID string, sources []panoramaQuerySource, rows []panoramaQueryRow) error {
	if len(rows) == 0 {
		return nil
	}
	projects, ids := make([]string, 0, len(rows)), make([]string, 0, len(rows))
	for _, row := range rows {
		projects = append(projects, sources[row.source].source.ProjectID)
		ids = append(ids, row.ID)
	}
	defaults, _ := json.Marshal(defaultWorkflow().Statuses)
	type status struct {
		projectID, recordID, name, category string
	}
	entries, err := queryRows(ctx, tx, func(row scanner) (status, error) {
		var result status
		err := row.Scan(&result.projectID, &result.recordID, &result.name, &result.category)
		return result, err
	}, `SELECT r.project_id, r.id, COALESCE(status_definition->>'name', ''), COALESCE(status_definition->>'category', '')
		FROM unnest($2::text[], $3::uuid[]) requested(project_id, record_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, requested.project_id, requested.record_id)
		JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision)
			= (r.tenant_id, r.project_id, r.config_revision)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(`+pinnedRecordStatusesSQL("$4")+`) AS status_definition
		WHERE status_definition->>'id' = r.status`, tenantID, projects, ids, string(defaults))
	if err != nil {
		return err
	}
	byRecord := make(map[[2]string]status, len(entries))
	for _, entry := range entries {
		byRecord[[2]string{entry.projectID, entry.recordID}] = entry
	}
	for i, row := range rows {
		entry := byRecord[[2]string{projects[i], row.ID}]
		rows[i].statusName, rows[i].statusCategory = entry.name, entry.category
	}
	return nil
}

type panoramaViewCursor struct {
	recordQueryPosition
	ProjectID string `json:"projectId"`
	State     string `json:"state"`
	Anchor    string `json:"anchor,omitempty"`
}

func panoramaQueryFingerprints(actor Principal, view PanoramaView, search string, sources []panoramaQuerySource, requested PanoramaViewOperations, skipDefaults bool) (string, string, error) {
	scopeParts := []any{"panorama_view", actor.TenantID, actor.MemberID, view.ID, search}
	if requested.active() {
		// Keep the original cursor fingerprint for explicit S63 queries.
		scopeParts = append(scopeParts, struct {
			Filter                                     *RecordQueryFilter
			SortColumnID, SortDirection, GroupColumnID string
		}(requested))
	}
	if skipDefaults {
		scopeParts = append(scopeParts, "skip_view_defaults")
	}
	scope, err := json.Marshal(scopeParts)
	if err != nil {
		return "", "", err
	}
	type sourceState struct {
		ProjectID, TypeID string
		Revision          int64
	}
	state := struct {
		Sort    string
		Sources []sourceState
	}{Sort: view.Sort, Sources: make([]sourceState, 0, len(sources))}
	for _, source := range sources {
		state.Sources = append(state.Sources, sourceState{source.source.ProjectID, source.source.TypeID, source.configRevision})
	}
	slices.SortFunc(state.Sources, func(a, b sourceState) int {
		if comparison := strings.Compare(a.ProjectID, b.ProjectID); comparison != 0 {
			return comparison
		}
		return strings.Compare(a.TypeID, b.TypeID)
	})
	raw, err := json.Marshal(state)
	return recordQueryChecksum(scope), recordQueryChecksum(raw), err
}

func encodePanoramaViewCursor(scope, state string, revision int64, order recordQueryOrder, row panoramaQueryRow, projectID string) (string, error) {
	position := panoramaViewCursor{
		recordQueryPosition: recordQueryPosition{Version: 1, Scope: scope, ViewRevision: revision, ID: row.ID},
		ProjectID:           projectID,
		State:               state,
	}
	if order.title {
		position.Title = &row.titleKey
	} else {
		position.At = &row.CreatedAt
	}
	raw, err := json.Marshal(position)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodePanoramaViewCursor(cursor, scope, state string, revision int64, order recordQueryOrder) (panoramaViewCursor, error) {
	position, err := readPanoramaViewCursor(cursor, scope, state, revision, 1)
	if err != nil || cursor == "" {
		return position, err
	}
	invalidCursor := invalid("invalid_cursor", "全景视图分页标识无效或不属于此查询")
	if !ValidWorkItemID(position.ID) || (position.At == nil) == (position.Title == nil) || position.Anchor != "" ||
		order.title != (position.Title != nil) || (position.At != nil && position.At.IsZero()) ||
		(position.Title != nil && strings.ContainsRune(*position.Title, 0)) {
		return panoramaViewCursor{}, invalidCursor
	}
	return position, nil
}

func readPanoramaViewCursor(cursor, scope, state string, revision int64, version int) (panoramaViewCursor, error) {
	if cursor == "" {
		return panoramaViewCursor{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "全景视图分页标识无效或不属于此查询")
	if len(cursor) > 4096 {
		return panoramaViewCursor{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || !utf8.Valid(raw) {
		return panoramaViewCursor{}, invalidCursor
	}
	var position panoramaViewCursor
	if err := json.Unmarshal(raw, &position); err != nil || (position.Version != 1 && position.Version != 2) ||
		position.Scope != scope || !configIdentifier.MatchString(position.ProjectID) || !configIdentifier.MatchString(position.ID) ||
		position.ViewRevision < 1 {
		return panoramaViewCursor{}, invalidCursor
	}
	if position.State != state || position.ViewRevision != revision {
		return panoramaViewCursor{}, conflict("stale_query_cursor", "视图或可访问的数据源已更新，请从首屏重新加载")
	}
	if position.Version != version {
		return panoramaViewCursor{}, invalidCursor
	}
	return position, nil
}
