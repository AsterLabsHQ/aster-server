package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

func (s *Store) QueryPanoramaWorkloadTimeline(ctx context.Context, actor Principal, viewID string,
	input PanoramaWorkloadTimelineInput,
) (PanoramaWorkloadTimelinePage, error) {
	if actor.IsApplication() {
		return PanoramaWorkloadTimelinePage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) {
		return PanoramaWorkloadTimelinePage{}, invalid("invalid_panorama_view", "请提供有效的全景视图标识")
	}
	if err := normalizePanoramaWorkloadTimelineInput(&input); err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	defer tx.Rollback()
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	sources, err := loadPanoramaQuerySources(ctx, tx, actor, view, true)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	projectIDs := panoramaWorkloadTimelineProjectIDs(sources)
	requested := input
	if input.UseViewDefaults {
		defaults := view.WorkloadTimelineDefaults
		if defaults == nil {
			return PanoramaWorkloadTimelinePage{}, panoramaWorkloadDefaultsUnavailable()
		}
		memberPreferences := *defaults
		// The live roster query below authorizes team selectors along with loading their members.
		memberPreferences.TeamIDs = nil
		available, err := panoramaWorkloadTimelineDefaultsAvailable(ctx, tx, actor, view.SpaceID, projectIDs, memberPreferences)
		if err != nil {
			return PanoramaWorkloadTimelinePage{}, err
		}
		if !available {
			return PanoramaWorkloadTimelinePage{}, panoramaWorkloadDefaultsUnavailable()
		}
		input.applyPreferences(*defaults)
	}
	if err := validatePanoramaWorkloadQuerySources(input.NodeFilters, sources, requested.UseViewDefaults); err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	teams, rosterFingerprint, err := loadPanoramaWorkloadTimelineMemberScope(ctx, tx, actor, view.SpaceID, projectIDs, input)
	if err != nil {
		var unavailable *Error
		if requested.UseViewDefaults && errors.As(err, &unavailable) && unavailable.Code == "planning_team_unavailable" {
			return PanoramaWorkloadTimelinePage{}, panoramaWorkloadDefaultsUnavailable()
		}
		return PanoramaWorkloadTimelinePage{}, err
	}
	page, err := queryPanoramaWorkloadTimeline(ctx, tx, actor, view, sources, requested, input, teams, rosterFingerprint)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	return page, tx.Commit()
}

func validatePanoramaWorkloadQuerySources(filters []PanoramaWorkloadTimelineNodeFilter, sources []panoramaQuerySource, saved bool) error {
	if len(filters) == 0 {
		return nil
	}
	readable := make([]PanoramaViewSource, 0, len(sources))
	for _, source := range sources {
		readable = append(readable, source.source)
	}
	if validatePanoramaWorkloadTimelineNodeFilterSources(filters, readable) {
		return nil
	}
	if saved {
		return panoramaWorkloadDefaultsUnavailable()
	}
	return invalid("invalid_panorama_workload_node_filters", "节点筛选须使用本次查询中可访问的来源")
}

func queryPanoramaWorkloadTimeline(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, sources []panoramaQuerySource,
	requested, input PanoramaWorkloadTimelineInput, teams panoramaWorkloadTeamScope, rosterFingerprint string,
) (PanoramaWorkloadTimelinePage, error) {
	scope, state, err := panoramaWorkloadTimelineFingerprints(actor, view.ID, sources, requested, rosterFingerprint)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	if _, err := decodePanoramaWorkloadTimelineCursor(input.Cursor, scope); err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	calendar, err := loadTenantWorkCalendar(ctx, tx, actor.TenantID)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	rows, err := loadPanoramaWorkloadTimelineRows(ctx, tx, actor, sources, input, teams, calendar)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	labels, err := loadPanoramaWorkloadTimelineMemberLabels(ctx, tx, actor.TenantID, rows)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	return renderPanoramaWorkloadTimeline(ctx, input, view, sources, rows, labels, calendar, scope, state)
}

func normalizePanoramaWorkloadTimelineInput(input *PanoramaWorkloadTimelineInput) error {
	preferences := PanoramaWorkloadTimelineDefaults{
		Scope: input.Scope, TeamIDs: input.TeamIDs, MemberIDs: input.MemberIDs,
		IncludeDirectSubtasks: input.IncludeDirectSubtasks, IncludeUnscheduled: input.IncludeUnscheduled,
		IncludeNodeTasks: input.IncludeNodeTasks, OnlyScheduledMembers: input.OnlyScheduledMembers,
		NodeFilters: input.NodeFilters, MemberSort: input.MemberSort,
	}
	if input.UseViewDefaults && (preferences.Scope != "" || preferences.TeamIDs != nil || preferences.MemberIDs != nil ||
		preferences.IncludeDirectSubtasks || preferences.IncludeUnscheduled || preferences.IncludeNodeTasks || preferences.OnlyScheduledMembers ||
		preferences.NodeFilters != nil || preferences.MemberSort != "") {
		return invalid("invalid_panorama_workload_timeline", "使用视图的排期设置时，请省略本次查询的人员范围和显示设置")
	}
	if err := normalizePanoramaWorkloadTimelinePreferences(&preferences); err != nil {
		return err
	}
	input.applyPreferences(preferences)
	start, end, valid := panoramaMetricAllocationDates(input.DateRange.StartDate, input.DateRange.EndDate)
	if !valid || end-start+1 > 366 {
		return invalid("invalid_panorama_workload_timeline", "工作量时间表须提供有效的起止日期，最多包含 366 天")
	}
	query := RecordQueryInput{Search: input.Search}
	if err := normalizeRecordQuery(&query); err != nil {
		return invalid("invalid_panorama_workload_timeline", "搜索词无效或超过 200 字")
	}
	input.Search = query.Search
	if input.Limit == 0 {
		input.Limit = 100
	}
	if input.Limit < 1 || input.Limit > 200 {
		return invalid("invalid_panorama_workload_timeline", "每页须请求 1 至 200 条工作量")
	}
	if len(input.Cursor) > maxPanoramaWorkloadTimelineCursorBytes {
		return invalidPanoramaWorkloadTimelineCursor()
	}
	return nil
}

func (input *PanoramaWorkloadTimelineInput) applyPreferences(preferences PanoramaWorkloadTimelineDefaults) {
	input.Scope, input.TeamIDs, input.MemberIDs = preferences.Scope, preferences.TeamIDs, preferences.MemberIDs
	input.IncludeDirectSubtasks, input.IncludeUnscheduled = preferences.IncludeDirectSubtasks, preferences.IncludeUnscheduled
	input.IncludeNodeTasks, input.OnlyScheduledMembers = preferences.IncludeNodeTasks, preferences.OnlyScheduledMembers
	input.NodeFilters, input.MemberSort = preferences.NodeFilters, preferences.MemberSort
}

func normalizePanoramaWorkloadTimelinePreferences(input *PanoramaWorkloadTimelineDefaults) error {
	if input.Scope == "" {
		input.Scope = "personal"
	}
	if input.Scope != "personal" && input.Scope != "team" {
		return invalid("invalid_panorama_workload_timeline", "请选择个人或团队工作量")
	}
	if input.TeamIDs != nil {
		if input.Scope != "team" || len(input.TeamIDs) == 0 || !validDefinitionIDs(input.TeamIDs, maxPanoramaMetricTeams) ||
			slices.ContainsFunc(input.TeamIDs, func(id string) bool { return !validPlanningTeamID(id) }) {
			return invalid("invalid_panorama_workload_timeline", "团队时间表须选择 1 至 20 个不同且有效的规划团队标识")
		}
		input.TeamIDs = slices.Sorted(slices.Values(input.TeamIDs))
	}
	if input.MemberIDs != nil {
		if input.Scope != "team" || len(input.MemberIDs) == 0 || !validDefinitionIDs(input.MemberIDs, 100) {
			return invalid("invalid_panorama_workload_timeline", "团队时间表须选择 1 至 100 个不同且有效的成员标识")
		}
		input.MemberIDs = slices.Sorted(slices.Values(input.MemberIDs))
	}
	switch input.MemberSort {
	case "", "allocated_minutes_asc", "allocated_minutes_desc", "scheduled_work_items_asc", "scheduled_work_items_desc":
	default:
		return invalid("invalid_panorama_workload_timeline", "请选择有效的排期人员排序方式")
	}
	filters, err := normalizePanoramaWorkloadTimelineNodeFilters(input.NodeFilters)
	if err != nil {
		return err
	}
	input.NodeFilters = filters
	return nil
}

func panoramaWorkloadDefaultsUnavailable() error {
	return conflict("panorama_workload_defaults_unavailable", "当前无法使用已保存的排期设置，请手动选择人员范围或更新视图设置")
}

func panoramaWorkloadTimelineProjectIDs(sources []panoramaQuerySource) []string {
	projects := make(map[string]bool)
	for _, source := range sources {
		projects[source.access.projectID] = true
	}
	return slices.Sorted(maps.Keys(projects))
}

func loadPanoramaWorkloadTimelineMemberScope(ctx context.Context, tx *sql.Tx, actor Principal, homeSpaceID string,
	projectIDs []string, input PanoramaWorkloadTimelineInput,
) (panoramaWorkloadTeamScope, string, error) {
	if len(input.TeamIDs) == 0 && len(input.MemberIDs) == 0 {
		return nil, "", nil
	}
	roster, fingerprint, err := resolvePanoramaPlanningTeamMembers(ctx, tx, actor, homeSpaceID, projectIDs, input.TeamIDs)
	if err != nil {
		return nil, "", err
	}
	if len(input.MemberIDs) == 0 {
		return panoramaWorkloadTeamScope(roster), fingerprint, nil
	}
	members := make(panoramaWorkloadTeamScope, len(projectIDs))
	for _, projectID := range projectIDs {
		selected := make(map[string]bool)
		for _, memberID := range input.MemberIDs {
			if roster == nil || roster[projectID][memberID] {
				selected[memberID] = true
			}
		}
		members[projectID] = selected
	}
	return members, fingerprint, nil
}

func panoramaWorkloadTimelineFingerprints(actor Principal, viewID string, sources []panoramaQuerySource,
	input PanoramaWorkloadTimelineInput, rosterFingerprint string,
) (string, string, error) {
	// Limit is deliberately absent so clients may change page size while
	// reading the same authorized query.
	query := []any{"panorama_workload_timeline", actor.TenantID, actor.MemberID, viewID, input.Scope,
		input.DateRange, input.TeamIDs, input.MemberIDs, input.Search, input.IncludeDirectSubtasks, input.IncludeUnscheduled}
	if input.IncludeNodeTasks {
		query = append(query, true)
	}
	if input.OnlyScheduledMembers {
		query = append(query, "onlyScheduledMembers")
	}
	if input.UseViewDefaults {
		query = append(query, "useViewDefaults")
	}
	if len(input.NodeFilters) != 0 {
		query = append(query, input.NodeFilters)
	}
	if input.MemberSort != "" {
		query = append(query, input.MemberSort)
	}
	scope, err := json.Marshal(query)
	if err != nil {
		return "", "", err
	}
	type sourceAccess struct {
		ProjectID, TypeID, SpaceName string
		Revision                     int64
		Admin, Editor                bool
	}
	authorized := make([]sourceAccess, 0, len(sources))
	for _, source := range sources {
		authorized = append(authorized, sourceAccess{ProjectID: source.access.projectID, TypeID: source.source.TypeID,
			SpaceName: source.spaceName, Revision: source.configRevision, Admin: source.access.admin, Editor: source.access.projectEditor})
	}
	state, err := json.Marshal([]any{authorized, rosterFingerprint})
	if err != nil {
		return "", "", err
	}
	return recordQueryChecksum(scope), recordQueryChecksum(state), nil
}

func loadPanoramaWorkloadTimelineRows(ctx context.Context, tx *sql.Tx, actor Principal, sources []panoramaQuerySource,
	input PanoramaWorkloadTimelineInput, teams panoramaWorkloadTeamScope, calendar TenantWorkCalendar,
) ([]panoramaWorkloadTimelineRow, error) {
	nodeMode, itemMode := panoramaMetricObjectNodePersonalWorkload, panoramaMetricObjectWorkItemPersonalWorkload
	if input.Scope == "team" {
		nodeMode, itemMode = panoramaMetricObjectNodeTeamWorkload, panoramaMetricObjectWorkItemTeamWorkload
	}
	if len(input.NodeFilters) != 0 {
		sources = slices.Clone(sources)
		for i := range sources {
			sources[i].workloadNodeIDs = panoramaWorkloadTimelineNodeIDs(input.NodeFilters, sources[i].source)
		}
	}
	nodes, err := loadPanoramaMetricObjects(ctx, tx, actor, sources, nodeMode, input.Search, false, teams, input.IncludeUnscheduled)
	if err != nil {
		return nil, err
	}
	itemSources := sources
	var sourceIndexes []int
	if len(input.NodeFilters) != 0 {
		itemSources = make([]panoramaQuerySource, 0, len(sources))
		for index, source := range sources {
			// A constrained source only contributes nodes. Exclude it before
			// ordinary task deduplication so an unrestricted parent can still
			// contribute a task that was also selected on its own.
			if source.workloadNodeIDs != nil {
				continue
			}
			itemSources = append(itemSources, source)
			sourceIndexes = append(sourceIndexes, index)
		}
	}
	items, err := loadPanoramaMetricObjects(ctx, tx, actor, itemSources, itemMode, input.Search, input.IncludeDirectSubtasks, teams, input.IncludeUnscheduled)
	if err != nil {
		return nil, err
	}
	if sourceIndexes != nil {
		for i := range items {
			items[i].SourceIndex = sourceIndexes[items[i].SourceIndex]
		}
	}
	nodes, items, err = filterPanoramaWorkloadTimelineNestedTasks(ctx, tx, actor.TenantID, sources, nodes, items)
	if err != nil {
		return nil, err
	}
	if len(nodes)+len(items) > maxPanoramaMetricObjects {
		return nil, invalid("panorama_metric_object_limit", "工作量时间表超过 5000 条，请缩小查询范围")
	}
	combined := append(nodes, items...)
	if err := allocatePanoramaWorkloadTimelineRows(ctx, calendar, combined, input.DateRange); err != nil {
		return nil, err
	}
	rows := make([]panoramaWorkloadTimelineRow, 0, len(combined))
	for i, row := range combined {
		kind := "work_item"
		if i < len(nodes) {
			kind = "node"
		} else if row.workloadTask {
			kind = "subtask"
		}
		rows = append(rows, panoramaWorkloadTimelineRow{panoramaMetricObjectRow: row, kind: kind})
	}
	return rows, nil
}

func allocatePanoramaWorkloadTimelineRows(ctx context.Context, calendar TenantWorkCalendar, rows []panoramaMetricObjectRow,
	window PanoramaMetricDateRange,
) error {
	projected := slices.Clone(rows)
	outside := func(part Schedule) bool { return panoramaWorkloadTimelineComponentOutsideWindow(part, window) }
	for i := range projected {
		if err := ctx.Err(); err != nil {
			return err
		}
		parts := projected[i].personalWorkloadSchedules
		if slices.ContainsFunc(parts, outside) {
			// The renderer still needs the original parts and trailing residual
			// provenance. Exclude proven-disjoint work only during allocation.
			projected[i].personalWorkloadSchedules = slices.DeleteFunc(slices.Clone(parts), outside)
		}
	}
	if err := allocatePanoramaMetricObjects(ctx, calendar, projected, &window); err != nil {
		return err
	}
	for i := range rows {
		rows[i].AllocatedMinutes = projected[i].AllocatedMinutes
	}
	return nil
}

type panoramaTimelineTaskIdentity struct {
	projectID, recordID string
}

func filterPanoramaWorkloadTimelineNestedTasks(ctx context.Context, tx *sql.Tx, tenantID string, sources []panoramaQuerySource,
	nodes, items []panoramaMetricObjectRow,
) ([]panoramaMetricObjectRow, []panoramaMetricObjectRow, error) {
	selectedWithNodes := make(map[panoramaTimelineTaskIdentity]bool)
	for _, row := range nodes {
		if sources[row.SourceIndex].isTask {
			selectedWithNodes[panoramaTimelineTaskIdentity{row.ProjectID, row.RecordID}] = true
		}
	}
	for _, row := range items {
		if row.workloadTask && row.RecordID == row.ParentRecordID {
			id := panoramaTimelineTaskIdentity{row.ProjectID, row.RecordID}
			if _, exists := selectedWithNodes[id]; !exists {
				selectedWithNodes[id] = false
			}
		}
	}
	if len(selectedWithNodes) == 0 {
		return nodes, items, nil
	}
	projectIDs, recordIDs := make([]string, 0, len(selectedWithNodes)), make([]string, 0, len(selectedWithNodes))
	for task := range selectedWithNodes {
		projectIDs, recordIDs = append(projectIDs, task.projectID), append(recordIDs, task.recordID)
	}
	// Selected tasks with node workflows use their node shares. A task already
	// attributed to an outer node contributes neither its whole-record plan nor
	// its own node shares. A task reached only through unrestricted parent
	// expansion keeps its existing plan when it has no selected node rows.
	type placement struct {
		id                   panoramaTimelineTaskIdentity
		nodeFlow, outerBound bool
	}
	placements, err := queryRows(ctx, tx, func(row scanner) (placement, error) {
		var task placement
		err := row.Scan(&task.id.projectID, &task.id.recordID, &task.nodeFlow, &task.outerBound)
		return task, err
	}, `SELECT r.project_id,r.id,EXISTS (SELECT 1 FROM project_record_flows flow
		WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key) AND jsonb_typeof(flow.snapshot->'nodeFlow')='object'),
		NOT (`+panoramaTaskWorkloadUnboundSQL+`)
		FROM unnest($2::text[],$3::uuid[]) picked(project_id,record_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,picked.project_id,picked.record_id)
		WHERE r.archived_at IS NULL`, tenantID, projectIDs, recordIDs)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[panoramaTimelineTaskIdentity]placement, len(placements))
	for _, task := range placements {
		byID[task.id] = task
	}
	nodes = slices.DeleteFunc(nodes, func(row panoramaMetricObjectRow) bool {
		return byID[panoramaTimelineTaskIdentity{row.ProjectID, row.RecordID}].outerBound
	})
	items = slices.DeleteFunc(items, func(row panoramaMetricObjectRow) bool {
		id := panoramaTimelineTaskIdentity{row.ProjectID, row.RecordID}
		return row.workloadTask && (row.RecordID == row.ParentRecordID || selectedWithNodes[id]) && byID[id].nodeFlow
	})
	return nodes, items, nil
}

func loadPanoramaWorkloadTimelineMemberLabels(ctx context.Context, tx *sql.Tx, tenantID string,
	rows []panoramaWorkloadTimelineRow,
) (map[string]string, error) {
	ids := make(map[string]bool)
	for _, row := range rows {
		if row.MemberID != "" {
			ids[row.MemberID] = true
		}
	}
	labels := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return labels, nil
	}
	members, err := queryRows(ctx, tx, scanMember, `SELECT m.id,COALESCE(m.name, u.nickname, u.name) FROM tenant_members m LEFT JOIN users u ON u.id=m.user_id
		WHERE m.tenant_id=$1 AND m.id=ANY($2::text[]) AND m.disabled_at IS NULL`, tenantID, slices.Sorted(maps.Keys(ids)))
	if err != nil {
		return nil, err
	}
	for _, member := range members {
		labels[member.ID] = member.Name
	}
	return labels, nil
}
