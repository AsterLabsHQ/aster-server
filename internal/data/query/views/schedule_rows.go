package views

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// ScheduleViewAccess carries the authorized project, view, and schedule settings
// resolved inside the caller's read-only transaction.
type ScheduleViewAccess struct {
	ProjectID      string
	ConfigRevision int64
	Admin          bool
	ProjectEditor  bool
	Settings       viewsquery.ProjectViewScheduleSettings
}

const (
	sqlDisableLocalJIT = `SET LOCAL jit = off`

	sqlScheduleListWherePrefix = `
		(COALESCE($5::jsonb->>'typeId', '') = '' OR r.type_id = ($5::jsonb->>'typeId'))
		AND (COALESCE($5::jsonb->>'fixedViewId', '') = '' OR EXISTS (
			SELECT 1 FROM project_view_records pinned
			WHERE (pinned.tenant_id, pinned.project_id, pinned.view_id, pinned.record_id)
				= (r.tenant_id, r.project_id, $5::jsonb->>'fixedViewId', r.id)
		))
		AND (COALESCE($5::jsonb->>'statusId', '') = '' OR CASE
			WHEN COALESCE($5::jsonb->>'typeId', '') = '' THEN EXISTS (
				SELECT 1 FROM project_record_flows flow
				CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
				WHERE (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
					= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
				  AND status_definition->>'id' = r.status
				  AND status_definition->>'category' = ($5::jsonb->>'statusId')
			)
			ELSE r.status = ($5::jsonb->>'statusId')
		END)
		AND (COALESCE($5::jsonb->>'assigneeId', '') = '' OR EXISTS (
			SELECT 1 FROM record_assignees filter_assignee
			WHERE (filter_assignee.tenant_id, filter_assignee.project_id, filter_assignee.record_id, filter_assignee.member_id)
				= (r.tenant_id, r.project_id, r.id, $5::jsonb->>'assigneeId')
		))
		AND (COALESCE($5::jsonb->>'inputSearch', '') = '' OR strpos(lower(r.title), lower($5::jsonb->>'inputSearch')) > 0)
		AND (NOT COALESCE(($5::jsonb->>'hasBusinessLine')::boolean, false)
			OR (COALESCE(($5::jsonb->>'includeUnassignedBl')::boolean, false) AND r.business_line_id IS NULL)
			OR (r.business_line_id IS NOT NULL AND COALESCE($5::jsonb->'businessLineIds', '[]'::jsonb) ? r.business_line_id))
		AND `

	sqlScheduleListWhereMid = `
		AND (NOT COALESCE(($5::jsonb->>'hasFilter')::boolean, false) OR `

	sqlScheduleListWhereSuffix = `)`
)

type scheduleListSpec struct {
	TypeID              string                                  `json:"typeId,omitempty"`
	FixedViewID         string                                  `json:"fixedViewId,omitempty"`
	StatusID            string                                  `json:"statusId,omitempty"`
	AssigneeID          string                                  `json:"assigneeId,omitempty"`
	InputSearch         string                                  `json:"inputSearch,omitempty"`
	Searches            []string                                `json:"searches,omitempty"`
	HasBusinessLine     bool                                    `json:"hasBusinessLine,omitempty"`
	BusinessLineIDs     []string                                `json:"businessLineIds,omitempty"`
	IncludeUnassignedBL bool                                    `json:"includeUnassignedBl,omitempty"`
	HasFilter           bool                                    `json:"hasFilter,omitempty"`
	FilterNodes         []configengine.CompiledRecordFilterNode `json:"filterNodes,omitempty"`
}

// QueryScheduleBaseRowsTx authorizes caller for project_view.query_schedule,
// loads the saved schedule-enabled view, disables JIT locally in tx, and reads
// the paginated list or tree base rows within tx.
func QueryScheduleBaseRowsTx(
	ctx context.Context,
	tx *sql.Tx,
	caller viewsquery.Caller,
	projectID, viewID, startDate, endDate string,
	input viewsquery.TreeQuery,
) (viewsquery.TreePage, ScheduleViewAccess, error) {
	if tx == nil {
		return viewsquery.TreePage{}, ScheduleViewAccess{}, platformdb.ErrNilTransaction
	}
	if !configIdentifier.MatchString(viewID) {
		return viewsquery.TreePage{}, ScheduleViewAccess{}, errs.Invalid("invalid_view_id", "请选择有效的视图")
	}
	access, revision, err := authorizeTreeResourceRead(ctx, tx, caller, projectID, "project_view.query_schedule")
	if err != nil {
		return viewsquery.TreePage{}, ScheduleViewAccess{}, err
	}
	view, err := findProjectTreeView(ctx, access, viewID)
	if err != nil {
		return viewsquery.TreePage{}, ScheduleViewAccess{}, err
	}
	if view.Schedule == nil || (view.Mode != projectViewModeTree && view.Mode != "list") {
		return viewsquery.TreePage{}, ScheduleViewAccess{}, errs.Invalid("invalid_schedule_view", "请选择已启用排期模式的视图")
	}
	// The bounded schedule seed reads use indexed joins. JIT compilation
	// dominated their execution time in the request benchmark.
	if _, err := tx.ExecContext(ctx, sqlDisableLocalJIT); err != nil {
		return viewsquery.TreePage{}, ScheduleViewAccess{}, err
	}
	page, err := readScheduleViewRows(ctx, access, view, revision, startDate, endDate, input)
	if err != nil {
		return viewsquery.TreePage{}, ScheduleViewAccess{}, err
	}
	return page, ScheduleViewAccess{
		ProjectID:      access.projectID,
		ConfigRevision: revision,
		Admin:          access.admin,
		ProjectEditor:  access.projectEditor,
		Settings:       *view.Schedule,
	}, nil
}

func readScheduleViewRows(
	ctx context.Context,
	access readAccess,
	view viewsquery.SavedView,
	configRevision int64,
	startDate, endDate string,
	input viewsquery.TreeQuery,
) (viewsquery.TreePage, error) {
	viewRevision, err := projectViewReadRevision(ctx, access, view)
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	scope := recordQueryChecksum([]byte(strings.Join([]string{"record-schedule:v1", view.ID, startDate, endDate}, "\x00")))
	if view.Mode == projectViewModeTree {
		definition, err := loadProjectDefinition(ctx, access.tx, access.caller.Subject.TenantID(), access.projectID, configRevision)
		if err != nil {
			return viewsquery.TreePage{}, err
		}
		tree, err := resolveProjectTreeView(&definition, view)
		if err != nil {
			return viewsquery.TreePage{}, err
		}
		settings := *view.Tree
		settings.Levels = slices.Clone(settings.Levels)
		for i := range settings.Levels {
			settings.Levels[i].Columns = view.Schedule.ColumnsForLevel(settings.Levels[i].Level)
		}
		for level := 2; level <= settings.Depth; level++ {
			columns := view.Schedule.ColumnsForLevel(level)
			if columns != nil && !slices.ContainsFunc(settings.Levels, func(item viewsquery.ProjectTreeViewLevel) bool { return item.Level == level }) {
				settings.Levels = append(settings.Levels, viewsquery.ProjectTreeViewLevel{Level: level, Columns: columns})
			}
		}
		slices.SortFunc(settings.Levels, func(a, b viewsquery.ProjectTreeViewLevel) int { return a.Level - b.Level })
		view.Tree, view.Columns = &settings, view.Schedule.ColumnsForLevel(1)
		return queryRecordTreeWithScope(ctx, access, tree, view, configRevision, viewRevision, scope, "", input)
	}
	return readScheduleListRows(ctx, access, view, configRevision, viewRevision, scope, input)
}

func readScheduleListRows(
	ctx context.Context,
	access readAccess,
	view viewsquery.SavedView,
	configRevision int64,
	viewRevision viewsquery.ProjectViewReadRevision,
	scope string,
	input viewsquery.TreeQuery,
) (viewsquery.TreePage, error) {
	if input.ParentID != "" || input.ParentLevel != 0 || (input.ExpandDepth != 0 && input.ExpandDepth != 1) {
		return viewsquery.TreePage{}, errs.Invalid("invalid_record_query", "列表排期不支持父项展开")
	}
	if err := validateWindowInput(input); err != nil {
		return viewsquery.TreePage{}, err
	}
	search, ok := normalizeRecordQuerySearch(input.Search)
	if !ok {
		return viewsquery.TreePage{}, errs.Invalid("invalid_record_query", "搜索词最多 200 字")
	}
	limit := input.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return viewsquery.TreePage{}, errs.Invalid("invalid_record_query", "每页须查询 1 至 100 条工作项")
	}
	quickFilterIDs, err := configengine.NormalizeQuickFilterIDs(input.QuickFilterIDs)
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	quickFilters, err := configengine.ResolveViewQuickFilters(view.QuickFilters, quickFilterIDs)
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	if len(quickFilters) != 0 {
		filters := make([]*viewsquery.RecordQueryFilter, 0, len(quickFilters)+1)
		filters = append(filters, view.Filter)
		filters = append(filters, quickFilters...)
		view.Filter = configengine.CombineRecordQueryFilters(filters...)
	}
	fingerprint, err := scheduleListQueryFingerprint(access.caller.Subject, access.projectID, view.ID, search, quickFilterIDs)
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	listScope := recordQueryChecksum([]byte(scope + ":" + fingerprint))

	view.Columns = view.Schedule.ColumnsForLevel(1)
	order := recordQueryOrderFor("", view)

	spec := scheduleListSpec{
		TypeID:      view.TypeID,
		StatusID:    view.StatusID,
		AssigneeID:  view.AssigneeID,
		InputSearch: search,
	}
	if view.Scope == viewScopeFixed {
		spec.FixedViewID = view.ID
	}
	if view.Search != "" && view.Search != search {
		spec.Searches = []string{view.Search}
	}
	var dirRev *int64
	if view.BusinessLineFilter != nil {
		var directory viewsquery.BusinessLineDirectory
		if view.BusinessLineFilter.UsesDirectory() {
			directory, err = readBusinessLineDirectory(ctx, access.tx, access.caller.Subject.TenantID(), access.projectID)
			if err != nil {
				return viewsquery.TreePage{}, err
			}
			rev := directory.Revision
			dirRev = &rev
		}
		spec.HasBusinessLine = true
		spec.BusinessLineIDs = sliceOrEmpty(view.BusinessLineFilter.MatchingLineIDs(directory))
		spec.IncludeUnassignedBL = view.BusinessLineFilter.IncludeUnassigned
	}

	var fplan *formulaLayerPlan
	var formulaCandidateSpec scheduleListSpec
	if view.Filter != nil || view.FormulaSort != nil {
		var fieldIDs []string
		if view.Filter != nil {
			fieldIDs = configengine.CollectRecordFilterFields(*view.Filter, nil)
		}
		if view.FormulaSort != nil {
			if view.TypeID == "" {
				return viewsquery.TreePage{}, errs.Invalid("record_formula_sort_requires_type", "按公式排序时必须选择一个工作项类型")
			}
			if !slices.Contains(fieldIDs, view.FormulaSort.FieldID) {
				fieldIDs = append(fieldIDs, view.FormulaSort.FieldID)
			}
		}
		fields, err := loadRecordFilterFields(ctx, access, view.TypeID, fieldIDs)
		if err != nil {
			return viewsquery.TreePage{}, err
		}
		view.Filter, err = ResolveRecordFilterTx(ctx, access.tx, access.caller, access.projectID, view.Filter, fields)
		if err != nil {
			return viewsquery.TreePage{}, err
		}
		if view.FormulaSort != nil && !fields[view.FormulaSort.FieldID].Formula {
			return viewsquery.TreePage{}, errs.Invalid("invalid_record_formula_sort", "排序字段须为当前工作项类型的公式字段")
		}
		formulaIDs := slices.DeleteFunc(slices.Clone(fieldIDs), func(id string) bool { return !fields[id].Formula })
		if len(formulaIDs) > 0 {
			formulaCandidateSpec = spec
			var computedNodes []configengine.CompiledRecordFilterNode
			hasComputed := false
			if view.Filter != nil {
				candidateNodes, err := configengine.CompileRecordFilter(*view.Filter, fields, configengine.RecordFilterCandidate)
				if err != nil {
					return viewsquery.TreePage{}, err
				}
				computedNodes, err = configengine.CompileRecordFilter(*view.Filter, fields, configengine.RecordFilterComputed)
				if err != nil {
					return viewsquery.TreePage{}, err
				}
				formulaCandidateSpec.HasFilter = true
				formulaCandidateSpec.FilterNodes = candidateNodes
				hasComputed = true
			}
			fplan = &formulaLayerPlan{
				filter:      view.Filter,
				sort:        view.FormulaSort,
				fields:      fields,
				ids:         formulaIDs,
				typeID:      view.TypeID,
				computed:    computedNodes,
				hasComputed: hasComputed,
			}
		} else if view.Filter != nil {
			nodes, err := configengine.CompileRecordFilter(*view.Filter, fields, configengine.RecordFilterNative)
			if err != nil {
				return viewsquery.TreePage{}, err
			}
			spec.HasFilter = true
			spec.FilterNodes = nodes
		}
	}

	plan := &treePlan{
		access:            access,
		viewID:            view.ID,
		configRevision:    configRevision,
		viewRevision:      viewRevision,
		directoryRevision: dirRev,
	}
	requested := recordQueryFields(view)

	var (
		ids        []string
		nextCursor string
	)
	if fplan != nil {
		position, err := decodeRecordQueryCursor(input.Cursor, listScope, configRevision, viewRevision, dirRev, formulaRecordCursorOrder)
		if err != nil {
			return viewsquery.TreePage{}, err
		}
		candidateIDs, err := plan.listFormulaCandidateIDsSQL(ctx, formulaCandidateSpec)
		if err != nil {
			return viewsquery.TreePage{}, err
		}
		if len(candidateIDs) > maxFormulaQueryCandidates {
			return viewsquery.TreePage{}, formulaQueryLimit()
		}
		var ranked []string
		if len(candidateIDs) > 0 {
			operands, err := plan.formulaOperands(ctx, fplan, candidateIDs)
			if err != nil {
				return viewsquery.TreePage{}, err
			}
			ranked, err = plan.formulaRankedRecordIDsSQL(ctx, fplan, operands, order)
			if err != nil {
				return viewsquery.TreePage{}, err
			}
		}
		membership := recordQueryChecksum([]byte(strings.Join(ranked, "\n")))
		if position.Title != nil {
			index := slices.Index(ranked, position.ID)
			if index < 0 || membership != *position.Title {
				return viewsquery.TreePage{}, errs.Conflict("stale_query_cursor", "公式排序结果已更新，从查询首屏重新加载")
			}
			ranked = ranked[index+1:]
		}
		if len(ranked) > limit && !input.Windowed() {
			ranked = ranked[:limit]
			nextCursor, err = encodeRecordQueryCursor(listScope, configRevision, viewRevision, dirRev,
				formulaRecordCursorOrder, ranked[len(ranked)-1], time.Time{}, membership)
			if err != nil {
				return viewsquery.TreePage{}, err
			}
		}
		ids = ranked
	} else {
		position, err := decodeRecordQueryCursor(input.Cursor, listScope, configRevision, viewRevision, dirRev, order)
		if err != nil {
			return viewsquery.TreePage{}, err
		}
		wanted := limit
		if input.Windowed() {
			wanted = maxWindowRows
		}
		picks, err := plan.selectScheduleListPicks(ctx, spec, order, wanted+1, position)
		if err != nil {
			return viewsquery.TreePage{}, err
		}
		if len(picks) > limit && !input.Windowed() {
			picks = picks[:limit]
			last := picks[len(picks)-1]
			nextCursor, err = encodeRecordQueryCursor(listScope, configRevision, viewRevision, dirRev,
				order, last.id, last.createdAt, last.titleKey)
			if err != nil {
				return viewsquery.TreePage{}, err
			}
		}
		ids = make([]string, len(picks))
		for i, pick := range picks {
			ids[i] = pick.id
		}
	}

	result := viewsquery.TreePage{
		Rows:           make([]viewsquery.TreeRow, 0, len(ids)),
		NextCursor:     nextCursor,
		ConfigRevision: configRevision,
		ViewRevision:   viewRevision,
	}
	var window []displayedRow
	if input.Windowed() {
		if len(ids) > maxWindowRows {
			return viewsquery.TreePage{}, windowTooLarge()
		}
		window = make([]displayedRow, len(ids))
		for i, id := range ids {
			window[i] = displayedRow{pick: treePick{id: id}, place: i + 1, siblings: len(ids)}
		}
		input.Limit = limit
		window = cutWindow(&result, window, input)
		ids = ids[:0]
		for _, row := range window {
			ids = append(ids, row.pick.id)
		}
	}
	if len(ids) == 0 {
		return result, nil
	}
	projected, fields, err := plan.readProjectedRows(ctx, ids, requested, nil, true)
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	if err := access.projectQueryFormulas(ctx, projected, fields, requested); err != nil {
		return viewsquery.TreePage{}, err
	}
	revisions, err := access.loadWorkItemRevisions(ctx, ids)
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	byID := indexBy(projected, func(row projectedRecordRow) string { return row.ID })
	canEdit := access.admin || access.projectEditor
	for i, id := range ids {
		row, ok := byID[id]
		if !ok {
			return viewsquery.TreePage{}, invisibleRecord()
		}
		row.CanEdit = canEdit
		row.Revision = revisions[id]
		if !row.Revision.Valid() {
			return viewsquery.TreePage{}, invisibleRecord()
		}
		result.Rows = append(result.Rows, viewsquery.TreeRow{
			Record:    row.WorkItemQuerySnapshot,
			ProjectID: access.projectID,
			Level:     1,
		})
		if window != nil {
			result.Rows[i].PosInSet, result.Rows[i].SetSize = window[i].place, window[i].siblings
		}
	}
	return result, access.completeRows(ctx, result.Rows)
}

func scheduleListQueryFingerprint(subject authz.Subject, projectID, viewID, search string, quickFilterIDs []string) (string, error) {
	memberID, appID, installationID := "", "", ""
	switch subject.Kind() {
	case authz.Member:
		memberID = subject.MemberID()
	case authz.Installation:
		appID = subject.ApplicationID()
		installationID = subject.InstallationID()
	}
	type queryDigest struct {
		Search         string   `json:"search,omitempty"`
		ViewID         string   `json:"viewId,omitempty"`
		QuickFilterIDs []string `json:"quickFilterIds,omitempty"`
	}
	payload := struct {
		Identity [5]string
		Query    queryDigest
	}{
		Identity: [5]string{subject.TenantID(), projectID, memberID, appID, installationID},
		Query:    queryDigest{Search: search, ViewID: viewID, QuickFilterIDs: quickFilterIDs},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return recordQueryChecksum(raw), nil
}

func (spec scheduleListSpec) isUnfiltered() bool {
	return spec.FixedViewID == "" && spec.StatusID == "" && spec.AssigneeID == "" &&
		spec.InputSearch == "" && len(spec.Searches) == 0 && !spec.HasBusinessLine && !spec.HasFilter
}

func (plan *treePlan) selectScheduleListPicks(
	ctx context.Context,
	spec scheduleListSpec,
	order recordQueryOrder,
	limit int,
	position recordQueryPosition,
) ([]treePick, error) {
	tenantID, projectID := plan.access.caller.Subject.TenantID(), plan.access.projectID
	if spec.isUnfiltered() {
		if spec.TypeID != "" {
			if plan.access.admin {
				return plan.picksFastRootAdmin(ctx, tenantID, projectID, spec.TypeID, order, limit, position)
			}
			return plan.picksFastRootMember(ctx, tenantID, projectID, plan.access.memberID(), spec.TypeID, order, limit, position)
		}
		if plan.access.admin {
			return plan.picksFastListAllTypesAdmin(ctx, tenantID, projectID, order, limit, position)
		}
		return plan.picksFastListAllTypesMember(ctx, tenantID, projectID, plan.access.memberID(), order, limit, position)
	}
	return plan.picksFilteredList(ctx, spec, order, limit, position)
}

func (plan *treePlan) picksFastListAllTypesAdmin(
	ctx context.Context,
	tenantID, projectID string,
	order recordQueryOrder,
	limit int,
	position recordQueryPosition,
) ([]treePick, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	base := `SELECT r.id, ''::text, r.created_at, lower(r.title), true FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + lifecycle
	var (
		rows *sql.Rows
		err  error
	)
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC LIMIT $3`, tenantID, projectID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $3`, tenantID, projectID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $3`, tenantID, projectID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $3`, tenantID, projectID, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($3::timestamptz, $4::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $5`,
				tenantID, projectID, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($3::text COLLATE "C", $4::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $5`,
				tenantID, projectID, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($3::text COLLATE "C", $4::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $5`,
				tenantID, projectID, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($3::timestamptz, $4::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $5`,
				tenantID, projectID, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) picksFastListAllTypesMember(
	ctx context.Context,
	tenantID, projectID, memberID string,
	order recordQueryOrder,
	limit int,
	position recordQueryPosition,
) ([]treePick, error) {
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)
	base := `SELECT r.id, ''::text, r.created_at, lower(r.title), true FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible
	var (
		rows *sql.Rows
		err  error
	)
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC LIMIT $4`, tenantID, projectID, memberID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $4`, tenantID, projectID, memberID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $4`, tenantID, projectID, memberID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $4`, tenantID, projectID, memberID, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($4::timestamptz, $5::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $6`,
				tenantID, projectID, memberID, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($4::text COLLATE "C", $5::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $6`,
				tenantID, projectID, memberID, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($4::text COLLATE "C", $5::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $6`,
				tenantID, projectID, memberID, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($4::timestamptz, $5::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $6`,
				tenantID, projectID, memberID, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) picksFilteredList(
	ctx context.Context,
	spec scheduleListSpec,
	order recordQueryOrder,
	limit int,
	position recordQueryPosition,
) ([]treePick, error) {
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))

	whereExpr := sqlScheduleListWherePrefix +
		sqlSearchRPrefix + `($5::jsonb)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
		sqlScheduleListWhereMid +
		sqlFilterNodesCTEPrefix + `COALESCE($5::jsonb->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
		sqlScheduleListWhereSuffix

	base := `SELECT r.id, ''::text, r.created_at, lower(r.title), true
		FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR + ` AND ` + whereExpr

	tenantID, projectID, memberID, admin := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin
	var rows *sql.Rows
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC LIMIT $6`,
				tenantID, projectID, memberID, admin, string(specJSON), limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $6`,
				tenantID, projectID, memberID, admin, string(specJSON), limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $6`,
				tenantID, projectID, memberID, admin, string(specJSON), limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $6`,
				tenantID, projectID, memberID, admin, string(specJSON), limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($6::timestamptz, $7::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($6::text COLLATE "C", $7::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($6::text COLLATE "C", $7::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($6::timestamptz, $7::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) listFormulaCandidateIDsSQL(ctx context.Context, candidateSpec scheduleListSpec) ([]string, error) {
	specJSON, err := json.Marshal(candidateSpec)
	if err != nil {
		return nil, err
	}
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))

	whereExpr := sqlScheduleListWherePrefix +
		sqlSearchRPrefix + `($5::jsonb)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
		sqlScheduleListWhereMid +
		sqlFilterNodesCTEPrefix + `COALESCE($5::jsonb->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
		sqlScheduleListWhereSuffix

	rows, err := plan.access.tx.QueryContext(ctx, `SELECT r.id FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+visibleR+` AND `+whereExpr+`
		ORDER BY r.id LIMIT $6`,
		plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin,
		string(specJSON), maxFormulaQueryCandidates+1)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}
