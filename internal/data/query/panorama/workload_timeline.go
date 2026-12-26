package panorama

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"math/big"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/statussql"
)

const (
	maxPanoramaWorkloadTimelineCursorBytes = 512
	maxPanoramaWorkloadTimelineSegments    = 20000
	maxPanoramaWorkloadTimelineNodeTasks   = 5000
	timelineScheduled                      = "scheduled"
	timelineIncomplete                     = "incomplete"
	timelineUnscheduled                    = "unscheduled"
)

// QueryPanoramaWorkloadTimeline queries the workload timeline for a saved panorama view.
func (s *Service) QueryPanoramaWorkloadTimeline(ctx context.Context, subject authz.Subject, viewID string,
	input panoramaquery.WorkloadTimelineInput,
) (panoramaquery.PanoramaWorkloadTimelinePage, error) {
	if err := requireMemberSubject(subject, panoramaViewMissing()); err != nil {
		return panoramaquery.PanoramaWorkloadTimelinePage{}, err
	}
	if !configIdentifier.MatchString(viewID) {
		return panoramaquery.PanoramaWorkloadTimelinePage{}, errs.Invalid("invalid_panorama_view", "请提供有效的全景视图标识")
	}
	if err := normalizePanoramaWorkloadTimelineInput(&input); err != nil {
		return panoramaquery.PanoramaWorkloadTimelinePage{}, err
	}
	var result panoramaquery.PanoramaWorkloadTimelinePage
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		view, err := findPanoramaView(ctx, tx, subject, viewID)
		if err != nil {
			return err
		}
		sources, err := loadPanoramaQuerySources(ctx, tx, subject, view, true)
		if err != nil {
			return err
		}
		projectIDs := panoramaWorkloadTimelineProjectIDs(sources)
		requested := input
		if input.UseViewDefaults {
			defaults := view.WorkloadTimelineDefaults
			if defaults == nil {
				return panoramaWorkloadDefaultsUnavailable()
			}
			memberPreferences := *defaults
			memberPreferences.TeamIDs = nil
			available, err := panoramaWorkloadTimelineDefaultsAvailable(ctx, tx, subject, view.SpaceID, projectIDs, memberPreferences)
			if err != nil {
				return err
			}
			if !available {
				return panoramaWorkloadDefaultsUnavailable()
			}
			input.ApplyPreferences(*defaults)
		}
		if err := validatePanoramaWorkloadQuerySources(input.NodeFilters, sources, requested.UseViewDefaults); err != nil {
			return err
		}
		teams, err := loadPanoramaWorkloadTimelineMemberScope(ctx, tx, subject, view.SpaceID, projectIDs, input)
		if err != nil {
			if requested.UseViewDefaults && errs.HasCode(err, "planning_team_unavailable") {
				return panoramaWorkloadDefaultsUnavailable()
			}
			return err
		}
		page, revision, err := queryPanoramaWorkloadTimeline(ctx, tx, subject, view.ID, sources, requested, input, teams)
		if err != nil {
			return err
		}
		result = panoramaquery.PanoramaWorkloadTimelinePage{WorkloadTimelinePage: page, ViewRevision: revision}
		return nil
	})
	return result, err
}

// QuerySpaceWorkloadTimeline queries the ad-hoc team workload timeline across all readable space sources.
func (s *Service) QuerySpaceWorkloadTimeline(ctx context.Context, subject authz.Subject, spaceID string,
	input panoramaquery.WorkloadTimelineInput,
) (panoramaquery.WorkloadTimelinePage, error) {
	if err := requireMemberSubject(subject, errs.Concealed("space_not_found", "空间不存在或无法访问")); err != nil {
		return panoramaquery.WorkloadTimelinePage{}, err
	}
	if !configIdentifier.MatchString(spaceID) || input.Scope != "team" {
		return panoramaquery.WorkloadTimelinePage{}, errs.Invalid("invalid_panorama_workload_timeline", "查询全部排期须指定空间，并使用团队范围")
	}
	if input.UseViewDefaults || input.IncludeDirectSubtasks {
		return panoramaquery.WorkloadTimelinePage{}, errs.Invalid("invalid_panorama_workload_timeline", "全部排期使用当次设置，并直接统计范围内的普通任务，请省略 useViewDefaults 和 includeDirectSubtasks")
	}
	if err := normalizePanoramaWorkloadTimelineInput(&input); err != nil {
		return panoramaquery.WorkloadTimelinePage{}, err
	}
	var page panoramaquery.WorkloadTimelinePage
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAccess(ctx, tx, subject, spaceID); err != nil {
			return err
		}
		people := input
		if len(input.TeamIDs) == 0 && len(input.MemberIDs) == 0 {
			var err error
			if people.MemberIDs, err = loadSpaceWorkloadMemberIDs(ctx, tx, subject.TenantID(), spaceID); err != nil {
				return err
			}
		}
		projectIDs, err := loadSpaceWorkloadProjectIDs(ctx, tx, subject, people.MemberIDs)
		if err != nil {
			return err
		}
		teams, err := loadPanoramaWorkloadTimelineMemberScope(ctx, tx, subject, spaceID, projectIDs, people)
		if err != nil {
			return err
		}
		sources, err := loadSpaceWorkloadSources(ctx, tx, subject, teams)
		if err != nil {
			return err
		}
		if err := validatePanoramaWorkloadQuerySources(input.NodeFilters, sources, false); err != nil {
			return err
		}
		page, _, err = queryPanoramaWorkloadTimeline(ctx, tx, subject, "space:"+spaceID, sources, input, input, teams)
		return err
	})
	return page, err
}

func queryPanoramaWorkloadTimeline(ctx context.Context, tx *sql.Tx, subject authz.Subject, scopeID string, sources []panoramaQuerySource,
	requested, input panoramaquery.WorkloadTimelineInput, teams panoramaWorkloadTeamScope,
) (panoramaquery.WorkloadTimelinePage, panoramaquery.ReadRevision, error) {
	scope, revision, err := panoramaWorkloadTimelineFingerprints(subject, scopeID, sources, requested, input)
	if err != nil {
		return panoramaquery.WorkloadTimelinePage{}, "", err
	}
	if _, err := decodePanoramaWorkloadTimelineCursor(input.Cursor, scope); err != nil {
		return panoramaquery.WorkloadTimelinePage{}, "", err
	}
	calendar, err := loadTenantWorkCalendar(ctx, tx, subject.TenantID())
	if err != nil {
		return panoramaquery.WorkloadTimelinePage{}, "", err
	}
	rows, err := loadPanoramaWorkloadTimelineRows(ctx, tx, subject, sources, input, teams, calendar)
	if err != nil {
		return panoramaquery.WorkloadTimelinePage{}, "", err
	}
	labels, workTimes, err := loadPanoramaWorkloadTimelineMembers(ctx, tx, subject.TenantID(), rows)
	if err != nil {
		return panoramaquery.WorkloadTimelinePage{}, "", err
	}
	page, err := renderPanoramaWorkloadTimeline(ctx, input, revision, sources, rows, labels, workTimes, calendar, scope)
	if err != nil {
		return panoramaquery.WorkloadTimelinePage{}, "", err
	}
	return page, revision, describeWorkloadTimelineStatuses(ctx, tx, subject.TenantID(), page.Items)
}

// describeWorkloadTimelineStatuses adds the name and category of each status, as
// the workflow of the work item defines them. Nodes share one fixed set of states.
func describeWorkloadTimelineStatuses(ctx context.Context, tx *sql.Tx, tenantID string, items []panoramaquery.WorkloadTimelineItem) error {
	var projectIDs, recordIDs []string
	for i := range items {
		item := &items[i]
		if item.Kind != "node" {
			projectIDs, recordIDs = append(projectIDs, item.ProjectID), append(recordIDs, item.RecordID)
			continue
		}
		switch item.Status {
		case "completed", "skipped":
			item.StatusCategory = "done"
		case "active":
			item.StatusCategory = "in_progress"
		default:
			item.StatusCategory = "todo"
		}
	}
	if len(recordIDs) == 0 {
		return nil
	}
	type status struct{ projectID, recordID, name, category, color string }
	rows, err := tx.QueryContext(ctx, `SELECT r.project_id,r.id::text,status_definition->>'name',status_definition->>'category',`+statussql.Color+`
		FROM unnest($2::text[],$3::text[]::uuid[]) AS selected(project_id,id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,selected.project_id,selected.id)
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
		WHERE status_definition->>'id'=r.status`, tenantID, projectIDs, recordIDs)
	if err != nil {
		return err
	}
	statuses, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (status, error) {
		var item status
		err := row.Scan(&item.projectID, &item.recordID, &item.name, &item.category, &item.color)
		return item, err
	})
	if err != nil {
		return err
	}
	byRecord := make(map[[2]string]status, len(statuses))
	for _, item := range statuses {
		byRecord[[2]string{item.projectID, item.recordID}] = item
	}
	for i := range items {
		if item := &items[i]; item.Kind != "node" {
			found, ok := byRecord[[2]string{item.ProjectID, item.RecordID}]
			if !ok {
				return errors.New("workload timeline item has no status in its workflow")
			}
			item.StatusName, item.StatusCategory, item.StatusColor = found.name, found.category, found.color
		}
	}
	return nil
}

func normalizePanoramaWorkloadTimelineInput(input *panoramaquery.WorkloadTimelineInput) error {
	preferences := panoramaquery.WorkloadTimelineDefaults{
		Scope: input.Scope, TeamIDs: input.TeamIDs, MemberIDs: input.MemberIDs,
		IncludeDirectSubtasks: input.IncludeDirectSubtasks, IncludeUnscheduled: input.IncludeUnscheduled,
		IncludeNodeTasks: input.IncludeNodeTasks, OnlyScheduledMembers: input.OnlyScheduledMembers,
		NodeFilters: input.NodeFilters, MemberSort: input.MemberSort,
	}
	if input.UseViewDefaults && (preferences.Scope != "" || preferences.TeamIDs != nil || preferences.MemberIDs != nil ||
		preferences.IncludeDirectSubtasks || preferences.IncludeUnscheduled || preferences.IncludeNodeTasks || preferences.OnlyScheduledMembers ||
		preferences.NodeFilters != nil || preferences.MemberSort != "") {
		return errs.Invalid("invalid_panorama_workload_timeline", "使用视图的排期设置时，请省略本次查询的人员范围和显示设置")
	}
	if err := normalizePanoramaWorkloadTimelinePreferences(&preferences); err != nil {
		return err
	}
	input.ApplyPreferences(preferences)
	start, end, valid := panoramaMetricAllocationDates(input.DateRange.StartDate, input.DateRange.EndDate)
	if !valid || end-start+1 > 366 {
		return errs.Invalid("invalid_panorama_workload_timeline", "工作量时间表须提供有效的起止日期，最多包含 366 天")
	}
	search, ok := normalizeSearch(input.Search)
	if !ok {
		return errs.Invalid("invalid_panorama_workload_timeline", "搜索词无效或超过 200 字")
	}
	input.Search = search
	if input.Limit == 0 {
		input.Limit = 100
	}
	if input.Limit < 1 || input.Limit > 200 {
		return errs.Invalid("invalid_panorama_workload_timeline", "每页须请求 1 至 200 条工作量")
	}
	if len(input.Cursor) > maxPanoramaWorkloadTimelineCursorBytes {
		return invalidPanoramaWorkloadTimelineCursor()
	}
	return nil
}

func normalizePanoramaWorkloadTimelinePreferences(input *panoramaquery.WorkloadTimelineDefaults) error {
	if input.Scope == "" {
		input.Scope = "personal"
	}
	if input.Scope != "personal" && input.Scope != "team" {
		return errs.Invalid("invalid_panorama_workload_timeline", "请选择个人或团队工作量")
	}
	if input.TeamIDs != nil {
		if input.Scope != "team" || len(input.TeamIDs) == 0 || !validDefinitionIDs(input.TeamIDs, panoramaquery.MaxPanoramaMetricTeams) ||
			slices.ContainsFunc(input.TeamIDs, func(id string) bool { return !validPlanningTeamID(id) }) {
			return errs.Invalid("invalid_panorama_workload_timeline", "团队时间表须选择 1 至 20 个不同且有效的规划团队标识")
		}
		input.TeamIDs = slices.Sorted(slices.Values(input.TeamIDs))
	}
	if input.MemberIDs != nil {
		if input.Scope != "team" || len(input.MemberIDs) == 0 || !validDefinitionIDs(input.MemberIDs, 100) {
			return errs.Invalid("invalid_panorama_workload_timeline", "团队时间表须选择 1 至 100 个不同且有效的成员标识")
		}
		input.MemberIDs = slices.Sorted(slices.Values(input.MemberIDs))
	}
	switch input.MemberSort {
	case "", "allocated_minutes_asc", "allocated_minutes_desc", "scheduled_work_items_asc", "scheduled_work_items_desc":
	default:
		return errs.Invalid("invalid_panorama_workload_timeline", "请选择有效的排期人员排序方式")
	}
	filters, err := normalizePanoramaWorkloadTimelineNodeFilters(input.NodeFilters)
	if err != nil {
		return err
	}
	input.NodeFilters = filters
	return nil
}

func normalizePanoramaWorkloadTimelineNodeFilters(filters []panoramaquery.WorkloadTimelineNodeFilter) ([]panoramaquery.WorkloadTimelineNodeFilter, error) {
	if filters == nil {
		return nil, nil
	}
	invalidFilter := errs.Invalid("invalid_panorama_workload_node_filters", "请选择不同的视图来源，每个来源选择 1 至 100 个有效的节点标识")
	if len(filters) == 0 || len(filters) > panoramaquery.MaxSources {
		return nil, invalidFilter
	}
	seen := make(map[[2]string]bool, len(filters))
	result := slices.Clone(filters)
	for i := range result {
		entry := &result[i]
		key := [2]string{entry.ProjectID, entry.TypeID}
		if seen[key] || !configIdentifier.MatchString(entry.ProjectID) || !configIdentifier.MatchString(entry.TypeID) ||
			len(entry.NodeIDs) == 0 || !validDefinitionIDs(entry.NodeIDs, 100) {
			return nil, invalidFilter
		}
		seen[key] = true
		entry.NodeIDs = slices.Sorted(slices.Values(entry.NodeIDs))
	}
	slices.SortFunc(result, func(a, b panoramaquery.WorkloadTimelineNodeFilter) int {
		return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.TypeID, b.TypeID))
	})
	return result, nil
}

func validatePanoramaWorkloadTimelineNodeFilterSources(filters []panoramaquery.WorkloadTimelineNodeFilter, sources []viewSource) bool {
	for _, entry := range filters {
		if !slices.ContainsFunc(sources, func(source viewSource) bool {
			return source.ProjectID == entry.ProjectID && source.TypeID == entry.TypeID
		}) {
			return false
		}
	}
	return true
}

func panoramaWorkloadTimelineNodeIDs(filters []panoramaquery.WorkloadTimelineNodeFilter, source viewSource) []string {
	for _, filter := range filters {
		if source.ProjectID == filter.ProjectID && source.TypeID == filter.TypeID {
			return filter.NodeIDs
		}
	}
	return nil
}

func panoramaSelectedWorkloadNodes(nodes []workflowNode, nodeIDs []string) []workflowNode {
	if nodeIDs == nil {
		return nodes
	}
	return slices.DeleteFunc(slices.Clone(nodes), func(node workflowNode) bool {
		return !slices.Contains(nodeIDs, node.ID)
	})
}

func validatePanoramaWorkloadQuerySources(filters []panoramaquery.WorkloadTimelineNodeFilter, sources []panoramaQuerySource, saved bool) error {
	if len(filters) == 0 {
		return nil
	}
	readable := make([]viewSource, 0, len(sources))
	for _, source := range sources {
		readable = append(readable, source.source)
	}
	if validatePanoramaWorkloadTimelineNodeFilterSources(filters, readable) {
		return nil
	}
	if saved {
		return panoramaWorkloadDefaultsUnavailable()
	}
	return errs.Invalid("invalid_panorama_workload_node_filters", "节点筛选须使用本次查询中可访问的来源")
}

func panoramaWorkloadDefaultsUnavailable() error {
	return errs.Conflict("panorama_workload_defaults_unavailable", "当前无法使用已保存的排期设置，请手动选择人员范围或更新视图设置")
}

func panoramaWorkloadTimelineProjectIDs(sources []panoramaQuerySource) []string {
	projects := make(map[string]bool)
	for _, source := range sources {
		projects[source.access.projectID] = true
	}
	return slices.Sorted(maps.Keys(projects))
}

func loadPanoramaWorkloadTimelineMemberScope(ctx context.Context, tx *sql.Tx, subject authz.Subject, homeSpaceID string,
	projectIDs []string, input panoramaquery.WorkloadTimelineInput,
) (panoramaWorkloadTeamScope, error) {
	if len(input.TeamIDs) == 0 && len(input.MemberIDs) == 0 {
		return nil, nil
	}
	roster, _, err := resolvePanoramaPlanningTeamMembers(ctx, tx, subject, homeSpaceID, projectIDs, input.TeamIDs)
	if err != nil {
		return nil, err
	}
	if len(input.MemberIDs) == 0 {
		return panoramaWorkloadTeamScope(roster), nil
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
	return members, nil
}

func panoramaWorkloadTimelineFingerprints(subject authz.Subject, hostID string, sources []panoramaQuerySource,
	requested, effective panoramaquery.WorkloadTimelineInput,
) (string, panoramaquery.ReadRevision, error) {
	requested.Limit, requested.Cursor = 0, ""
	effective.Limit, effective.Cursor, effective.UseViewDefaults = 0, "", false
	scopeJSON, err := json.Marshal([]any{"panorama_workload_scope_v2", subject.TenantID(), subject.MemberID(), hostID, requested})
	if err != nil {
		return "", "", err
	}
	scope := recordQueryChecksum(scopeJSON)
	type sourceAccess struct {
		Source        viewSource
		TypeName      string
		SpaceName     string
		Fixed         bool
		Admin, Editor bool
	}
	authorized := make([]sourceAccess, 0, len(sources))
	for _, source := range sources {
		authorized = append(authorized, sourceAccess{
			Source: source.source, TypeName: source.typeName,
			SpaceName: source.spaceName, Fixed: source.fixedViewID != "",
			Admin: source.access.admin, Editor: source.access.projectEditor,
		})
	}
	slices.SortFunc(authorized, func(a, b sourceAccess) int {
		if project := cmp.Compare(a.Source.ProjectID, b.Source.ProjectID); project != 0 {
			return project
		}
		return cmp.Compare(a.Source.TypeID, b.Source.TypeID)
	})
	state, err := json.Marshal([]any{"panorama_workload_read_v2", subject.TenantID(), subject.MemberID(), hostID, effective, authorized})
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(state)
	return scope, panoramaquery.ReadRevision(hex.EncodeToString(sum[:])), nil
}

type panoramaWorkloadTimelineRow struct {
	panoramaMetricObjectRow
	kind string
}

type panoramaWorkloadTimelineItem struct {
	panoramaquery.WorkloadTimelineItem
	firstDisplayDate string
	schedules        []panoramaMetricScheduleDays
}

func loadPanoramaWorkloadTimelineRows(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []panoramaQuerySource,
	input panoramaquery.WorkloadTimelineInput, teams panoramaWorkloadTeamScope, calendar tenantWorkCalendar,
) ([]panoramaWorkloadTimelineRow, error) {
	nodeMode, itemMode := workloadObjectNodePersonal, workloadObjectWorkItemPersonal
	if input.Scope == "team" {
		nodeMode, itemMode = workloadObjectNodeTeam, workloadObjectWorkItemTeam
	}
	if len(input.NodeFilters) != 0 {
		sources = slices.Clone(sources)
		for i := range sources {
			sources[i].workloadNodeIDs = panoramaWorkloadTimelineNodeIDs(input.NodeFilters, sources[i].source)
		}
	}
	nodes, err := loadPanoramaMetricObjects(ctx, tx, subject, sources, nodeMode, input.Search, false, teams, input.IncludeUnscheduled)
	if err != nil {
		return nil, err
	}
	itemSources := sources
	var sourceIndexes []int
	if len(input.NodeFilters) != 0 {
		itemSources = make([]panoramaQuerySource, 0, len(sources))
		for index, source := range sources {
			if source.workloadNodeIDs != nil {
				continue
			}
			itemSources = append(itemSources, source)
			sourceIndexes = append(sourceIndexes, index)
		}
	}
	items, err := loadPanoramaMetricObjects(ctx, tx, subject, itemSources, itemMode, input.Search, input.IncludeDirectSubtasks, teams, input.IncludeUnscheduled)
	if err != nil {
		return nil, err
	}
	if sourceIndexes != nil {
		for i := range items {
			items[i].sourceIndex = sourceIndexes[items[i].sourceIndex]
		}
	}
	nodes, items, err = filterPanoramaWorkloadTimelineNestedTasks(ctx, tx, subject.TenantID(), sources, nodes, items)
	if err != nil {
		return nil, err
	}
	if len(nodes)+len(items) > panoramaquery.MaxPanoramaMetricObjects {
		return nil, errs.Invalid("panorama_metric_object_limit", "工作量时间表超过 5000 条，请缩小查询范围")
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

func renderPanoramaWorkloadTimeline(ctx context.Context, input panoramaquery.WorkloadTimelineInput, revision panoramaquery.ReadRevision,
	sources []panoramaQuerySource, rows []panoramaWorkloadTimelineRow, memberLabels map[string]string,
	memberWorkTimes map[string]planningbiz.MemberWorkTime, calendar tenantWorkCalendar, scope string,
) (panoramaquery.WorkloadTimelinePage, error) {
	position, err := decodePanoramaWorkloadTimelineCursor(input.Cursor, scope)
	if err != nil {
		return panoramaquery.WorkloadTimelinePage{}, err
	}
	windowStart, windowEnd, _ := panoramaMetricAllocationDates(input.DateRange.StartDate, input.DateRange.EndDate)
	items := make([]panoramaWorkloadTimelineItem, 0, len(rows))
	remaining := maxPanoramaWorkloadTimelineSegments
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return panoramaquery.WorkloadTimelinePage{}, err
		}
		var segments []panoramaquery.WorkloadTimelineSegment
		var scheduled bool
		if row.workloadUnscheduled {
			if !input.IncludeUnscheduled {
				continue
			}
			segments = []panoramaquery.WorkloadTimelineSegment{}
		} else {
			segments, scheduled, err = panoramaWorkloadTimelineSegments(ctx, input, row, remaining)
			if err != nil {
				return panoramaquery.WorkloadTimelinePage{}, err
			}
			if len(segments) == 0 {
				continue
			}
		}
		if row.sourceIndex < 0 || row.sourceIndex >= len(sources) {
			return panoramaquery.WorkloadTimelinePage{}, errors.New("unknown source for authorized workload timeline row")
		}
		remaining -= len(segments)
		item := panoramaquery.WorkloadTimelineItem{
			MemberID: row.memberID, ProjectID: row.projectID, ProjectName: sources[row.sourceIndex].project.Name,
			RecordID: row.recordID, ParentRecordID: row.parentRecordID, RecordTitle: row.recordTitle, RecordTypeID: row.recordTypeID,
			RecordTypeName: row.recordTypeName, Kind: row.kind, NodeID: row.nodeID, Name: row.name, Status: row.status,
			ScheduleStatus: timelineUnscheduled, Segments: segments,
		}
		var schedules []panoramaMetricScheduleDays
		if !row.workloadUnscheduled {
			item.ScheduleStatus = timelineIncomplete
			item.PlannedStartDate, item.PlannedDueDate, item.EstimatedMinutes = row.plannedStartDate, row.plannedDueDate, row.estimateMinutes
			if scheduled {
				item.ScheduleStatus = timelineScheduled
				item.AllocatedMinutes = row.allocatedMinutes
				schedules, _, err = appendPanoramaMetricScheduleDays(ctx, nil, 0, row.withinWindow(input.DateRange), windowStart, windowEnd)
				if err != nil {
					return panoramaquery.WorkloadTimelinePage{}, err
				}
			}
		}
		firstDate := ""
		for _, segment := range segments {
			if segment.DisplayStartDate != "" && (firstDate == "" || segment.DisplayStartDate < firstDate) {
				firstDate = segment.DisplayStartDate
			}
		}
		items = append(items, panoramaWorkloadTimelineItem{WorkloadTimelineItem: item, firstDisplayDate: firstDate, schedules: schedules})
	}
	if input.OnlyScheduledMembers {
		scheduledMembers := make(map[string]bool)
		for _, item := range items {
			if item.ScheduleStatus == timelineScheduled {
				scheduledMembers[item.MemberID] = true
			}
		}
		items = slices.DeleteFunc(items, func(item panoramaWorkloadTimelineItem) bool {
			return !scheduledMembers[item.MemberID]
		})
	}
	summaries, err := summarizePanoramaWorkloadTimelineMembers(items, memberLabels)
	if err != nil {
		return panoramaquery.WorkloadTimelinePage{}, err
	}
	slices.SortFunc(items, func(a, b panoramaWorkloadTimelineItem) int {
		if input.MemberSort != "" && a.MemberID != b.MemberID {
			if order := comparePanoramaWorkloadTimelineMembers(summaries[a.MemberID], summaries[b.MemberID], input.MemberSort); order != 0 {
				return order
			}
		}
		return comparePanoramaWorkloadTimelineItem(a, b)
	})
	if input.IncludeNodeTasks {
		if err := loadPanoramaWorkloadTimelineNodeTasks(ctx, sources, items, input, calendar); err != nil {
			return panoramaquery.WorkloadTimelinePage{}, err
		}
	}
	days := panoramaWorkloadTimelineDays(input.DateRange, calendar)
	visibleLabels := make(map[string]string)
	for _, item := range items {
		visibleLabels[item.MemberID] = memberLabels[item.MemberID]
	}
	memberAvailable := panoramaMemberAvailableMinutes(days, memberWorkTimes, slices.Collect(maps.Keys(visibleLabels)))

	stateJSON, err := json.Marshal(struct {
		ViewRevision     panoramaquery.ReadRevision
		CalendarRevision int64
		Items            []panoramaWorkloadTimelineItem
		MemberLabels     map[string]string
		MemberAvailable  map[string][]int
	}{revision, calendar.Revision, items, visibleLabels, memberAvailable})
	if err != nil {
		return panoramaquery.WorkloadTimelinePage{}, err
	}
	fingerprint := recordQueryChecksum(stateJSON)
	if input.Cursor != "" {
		if position.State != fingerprint {
			return panoramaquery.WorkloadTimelinePage{}, stalePanoramaWorkloadTimelineCursor()
		}
		if position.Offset >= len(items) {
			return panoramaquery.WorkloadTimelinePage{}, invalidPanoramaWorkloadTimelineCursor()
		}
	}
	end := min(position.Offset+input.Limit, len(items))
	page := panoramaquery.WorkloadTimelinePage{
		CalendarRevision: calendar.Revision,
		DateRange:        input.DateRange,
		Days:             days,
		Items:            make([]panoramaquery.WorkloadTimelineItem, 0, end-position.Offset),
		Members:          []panoramaquery.WorkloadTimelineMember{},
	}
	lastMemberID := ""
	schedules := make(map[string][]panoramaMetricScheduleDays)
	for _, item := range items[position.Offset:end] {
		page.Items = append(page.Items, item.WorkloadTimelineItem)
		if len(page.Members) == 0 || item.MemberID != lastMemberID {
			page.Members = append(page.Members, summaries[item.MemberID].member)
			lastMemberID = item.MemberID
			schedules[item.MemberID] = nil
		}
	}
	for _, item := range items {
		if _, shown := schedules[item.MemberID]; shown {
			schedules[item.MemberID] = append(schedules[item.MemberID], item.schedules...)
		}
	}
	daily, err := panoramaMemberDailyMinutes(ctx, calendar, schedules, windowStart, windowEnd)
	if err != nil {
		return panoramaquery.WorkloadTimelinePage{}, err
	}
	for i := range page.Members {
		member := &page.Members[i]
		if member.AllocatedMinutes != nil {
			member.DailyMinutes = daily[member.MemberID]
		}
		member.AvailableMinutes = memberAvailable[member.MemberID]
	}
	if end < len(items) {
		page.NextCursor, err = encodePanoramaWorkloadTimelineCursor(scope, fingerprint, end)
		if err != nil {
			return panoramaquery.WorkloadTimelinePage{}, err
		}
	}
	return page, nil
}

func comparePanoramaWorkloadTimelineItem(a, b panoramaWorkloadTimelineItem) int {
	if primary := cmp.Or(cmp.Compare(a.MemberID, b.MemberID),
		cmp.Compare(panoramaWorkloadTimelineStatusRank(a.ScheduleStatus), panoramaWorkloadTimelineStatusRank(b.ScheduleStatus))); primary != 0 {
		return primary
	}
	if a.firstDisplayDate == "" && b.firstDisplayDate != "" {
		return 1
	}
	if a.firstDisplayDate != "" && b.firstDisplayDate == "" {
		return -1
	}
	return cmp.Or(cmp.Compare(a.firstDisplayDate, b.firstDisplayDate), cmp.Compare(a.ProjectID, b.ProjectID),
		cmp.Compare(a.RecordID, b.RecordID), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.NodeID, b.NodeID))
}

func panoramaWorkloadTimelineStatusRank(status string) int {
	switch status {
	case timelineScheduled:
		return 0
	case timelineIncomplete:
		return 1
	default:
		return 2
	}
}

type panoramaWorkloadTimelineMemberSummary struct {
	member           panoramaquery.WorkloadTimelineMember
	total            *big.Rat
	scheduledRecords map[[2]string]struct{}
}

func comparePanoramaWorkloadTimelineMembers(a, b *panoramaWorkloadTimelineMemberSummary, order string) int {
	switch order {
	case "scheduled_work_items_asc":
		return cmp.Compare(a.member.ScheduledWorkItemCount, b.member.ScheduledWorkItemCount)
	case "scheduled_work_items_desc":
		return cmp.Compare(b.member.ScheduledWorkItemCount, a.member.ScheduledWorkItemCount)
	}
	if a.total == nil || b.total == nil {
		switch {
		case a.total == nil && b.total == nil:
			return 0
		case a.total == nil:
			return 1
		default:
			return -1
		}
	}
	if order == "allocated_minutes_desc" {
		return b.total.Cmp(a.total)
	}
	return a.total.Cmp(b.total)
}

func summarizePanoramaWorkloadTimelineMembers(items []panoramaWorkloadTimelineItem,
	labels map[string]string,
) (map[string]*panoramaWorkloadTimelineMemberSummary, error) {
	byID := make(map[string]*panoramaWorkloadTimelineMemberSummary)
	for _, item := range items {
		summary := byID[item.MemberID]
		if summary == nil {
			summary = &panoramaWorkloadTimelineMemberSummary{
				member:           panoramaquery.WorkloadTimelineMember{MemberID: item.MemberID, Name: labels[item.MemberID]},
				scheduledRecords: make(map[[2]string]struct{}),
			}
			byID[item.MemberID] = summary
		}
		switch item.ScheduleStatus {
		case timelineUnscheduled:
			summary.member.UnscheduledCount++
			continue
		case timelineIncomplete:
			summary.member.IncompleteCount++
			continue
		}
		summary.member.ScheduledCount++
		summary.scheduledRecords[[2]string{item.ProjectID, item.RecordID}] = struct{}{}
		if item.AllocatedMinutes != nil {
			minutes, valid := new(big.Rat).SetString(*item.AllocatedMinutes)
			if !valid {
				return nil, errors.New("invalid authorized workload allocation")
			}
			if summary.total == nil {
				summary.total = minutes
			} else {
				summary.total.Add(summary.total, minutes)
			}
		}
	}
	for _, summary := range byID {
		summary.member.ScheduledWorkItemCount = len(summary.scheduledRecords)
		if summary.total != nil {
			value, err := formatPanoramaMetricFormulaValue(summary.total)
			if err != nil {
				return nil, err
			}
			summary.member.AllocatedMinutes = &value
		}
	}
	return byID, nil
}

func panoramaWorkloadTimelineSegments(ctx context.Context, input panoramaquery.WorkloadTimelineInput, row panoramaWorkloadTimelineRow,
	remaining int,
) ([]panoramaquery.WorkloadTimelineSegment, bool, error) {
	if row.allocatedMinutes == nil && !input.IncludeUnscheduled {
		return nil, false, nil
	}
	components := row.personalWorkloadSchedules
	if components == nil {
		components = []itemSchedule{{StartDate: row.plannedStartDate, DueDate: row.plannedDueDate, EstimateMinutes: row.estimateMinutes}}
	}
	byDates := make(map[workloadScheduleDates]*int)
	ready := false
	for i, component := range components {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if i == len(components)-1 && row.personalWorkloadHasResidual {
			if row.personalWorkloadResidualSynthetic || (i > 0 && component.EstimateMinutes != nil && *component.EstimateMinutes == 0 &&
				row.estimateMinutes != nil && *row.estimateMinutes > 0) {
				continue
			}
		}
		start, due := component.StartDate, component.DueDate
		if panoramaWorkloadTimelineComponentOutsideWindow(component, input.DateRange) ||
			(start == "" && due == "" && component.EstimateMinutes == nil) {
			continue
		}
		datesComplete := start != "" && due != "" && start <= due
		componentReady := datesComplete && component.EstimateMinutes != nil
		if !componentReady && !input.IncludeUnscheduled {
			continue
		}
		ready = ready || componentReady
		key := workloadScheduleDates{start: start, due: due}
		total, exists := byDates[key]
		if !exists && len(byDates) >= remaining {
			return nil, false, panoramaWorkloadTimelineSegmentLimit()
		}
		if component.EstimateMinutes == nil {
			if !exists {
				byDates[key] = nil
			}
			continue
		}
		minutes := *component.EstimateMinutes
		if total != nil {
			if minutes > math.MaxInt-*total {
				return nil, false, panoramaWorkloadTimelineSegmentLimit()
			}
			minutes += *total
		}
		byDates[key] = &minutes
	}
	if len(byDates) == 0 || (!input.IncludeUnscheduled && !ready) {
		return nil, false, nil
	}
	segments := make([]panoramaquery.WorkloadTimelineSegment, 0, len(byDates))
	for dates, minutes := range byDates {
		segment := panoramaquery.WorkloadTimelineSegment{StartDate: dates.start, DueDate: dates.due, EstimatedMinutes: minutes}
		if dates.start != "" && dates.due != "" && dates.start <= dates.due {
			segment.DisplayStartDate, segment.DisplayDueDate = max(dates.start, input.DateRange.StartDate), min(dates.due, input.DateRange.EndDate)
		}
		segments = append(segments, segment)
	}
	slices.SortFunc(segments, func(a, b panoramaquery.WorkloadTimelineSegment) int {
		return cmp.Or(cmp.Compare(a.StartDate, b.StartDate), cmp.Compare(a.DueDate, b.DueDate))
	})
	return segments, ready && row.allocatedMinutes != nil, nil
}

func panoramaWorkloadTimelineComponentOutsideWindow(component itemSchedule, window panoramaquery.MetricDateRange) bool {
	return (component.StartDate != "" && component.StartDate > window.EndDate) ||
		(component.DueDate != "" && component.DueDate < window.StartDate)
}

func panoramaWorkloadTimelineSegmentLimit() error {
	return errs.Invalid("panorama_workload_timeline_limit", "时间线包含的排期片段超出上限，请缩小查询范围")
}

// Node tasks attached to timeline node items.
type panoramaTimelineNodeTaskRow struct {
	itemIndex int
	task      panoramaquery.WorkloadTimelineNodeTask
}

func loadPanoramaWorkloadTimelineNodeTasks(ctx context.Context, sources []panoramaQuerySource, items []panoramaWorkloadTimelineItem,
	input panoramaquery.WorkloadTimelineInput, calendar tenantWorkCalendar,
) error {
	byProject := make(map[string][]int)
	for i, item := range items {
		if item.Kind == "node" {
			byProject[item.ProjectID] = append(byProject[item.ProjectID], i)
		}
	}
	if len(byProject) == 0 {
		return nil
	}
	access := make(map[string]readAccess, len(byProject))
	for _, source := range sources {
		if len(byProject[source.access.projectID]) != 0 {
			access[source.access.projectID] = source.access
		}
	}
	var children []panoramaTimelineNodeTaskRow
	for _, projectID := range slices.Sorted(maps.Keys(byProject)) {
		projectAccess, ok := access[projectID]
		if !ok {
			return errors.New("unknown source for authorized timeline node tasks")
		}
		remaining := maxPanoramaWorkloadTimelineNodeTasks - len(children)
		rows, err := queryPanoramaTimelineNodeTasks(ctx, projectAccess, items, byProject[projectID], input, remaining+1)
		if err != nil {
			return err
		}
		if len(rows) > remaining {
			return errs.Invalid("panorama_workload_timeline_limit", "时间线的节点任务明细超过 5000 条，请缩小查询范围")
		}
		children = append(children, rows...)
	}
	if err := projectPanoramaTimelineNodeTaskRevisions(ctx, items, access, children); err != nil {
		return err
	}
	if err := allocatePanoramaTimelineNodeTasks(ctx, calendar, children, input.DateRange); err != nil {
		return err
	}
	for _, row := range children {
		item := &items[row.itemIndex]
		item.NodeTasks = append(item.NodeTasks, row.task)
	}
	for i := range items {
		slices.SortFunc(items[i].NodeTasks, func(a, b panoramaquery.WorkloadTimelineNodeTask) int {
			return cmp.Compare(a.RecordID, b.RecordID)
		})
	}
	return nil
}

func projectPanoramaTimelineNodeTaskRevisions(ctx context.Context, items []panoramaWorkloadTimelineItem,
	accessByProject map[string]readAccess, rows []panoramaTimelineNodeTaskRow,
) error {
	if len(rows) == 0 {
		return nil
	}
	scope := accessByProject[items[rows[0].itemIndex].ProjectID]
	seen := make(map[workItemRevisionKey]bool, len(rows))
	targets := make([]workItemRevisionTarget, 0, len(rows))
	for _, row := range rows {
		item := items[row.itemIndex]
		key := workItemRevisionKey{projectID: item.ProjectID, recordID: row.task.RecordID}
		if seen[key] {
			continue
		}
		seen[key] = true
		targets = append(targets, workItemRevisionTarget{workItemRevisionKey: key, admin: accessByProject[item.ProjectID].admin})
	}
	revisions, err := loadWorkItemRevisionScope(ctx, scope.tx, scope.subject, targets, authzsql.Active)
	if err != nil {
		return err
	}
	for i := range rows {
		row := &rows[i]
		key := workItemRevisionKey{projectID: items[row.itemIndex].ProjectID, recordID: row.task.RecordID}
		row.task.Revision = revisions[key]
		if row.task.Revision == "" {
			return invisibleRecord()
		}
	}
	return nil
}

func queryPanoramaTimelineNodeTasks(ctx context.Context, access readAccess, items []panoramaWorkloadTimelineItem,
	indexes []int, input panoramaquery.WorkloadTimelineInput, limit int,
) ([]panoramaTimelineNodeTaskRow, error) {
	parents, nodes, subjects := make([]string, 0, len(indexes)), make([]string, 0, len(indexes)), make([]string, 0, len(indexes))
	for _, index := range indexes {
		item := items[index]
		parents, nodes, subjects = append(parents, item.RecordID), append(nodes, item.NodeID), append(subjects, item.MemberID)
	}
	rowVisible := authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(6), authzsql.Param(7), authzsql.NotDeleted)
	query := `WITH picks AS (
		SELECT * FROM unnest($3::uuid[], $4::text[], $5::text[]) WITH ORDINALITY AS picked(parent_id,node_id,member_id,item_number)
	), selected_nodes AS (
		SELECT DISTINCT parent_id,node_id FROM picks
	)
	SELECT picked.item_number,task.id,task.type_id,task.title,task.status,
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),''),
		task.estimate_minutes,assignee.position,assignee.total
	FROM selected_nodes selected
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,selected.parent_id)
	JOIN record_node_task_bindings binding ON ` + currentRecordTaskNodeScope + ` AND binding.owner_node_id=selected.node_id
	JOIN records task ON (task.tenant_id,task.project_id,task.id)=
		(binding.tenant_id,binding.project_id,binding.task_id)
	JOIN LATERAL (
		SELECT a.member_id, row_number() OVER (ORDER BY a.member_id COLLATE "C") AS position, count(*) OVER () AS total
		FROM record_assignees a
		JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(a.tenant_id,a.project_id,a.member_id)
		JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(a.tenant_id,a.member_id)
		WHERE (a.tenant_id,a.project_id,a.record_id)=(task.tenant_id,task.project_id,task.id) AND tm.disabled_at IS NULL
	) assignee ON true
	JOIN picks picked ON (picked.parent_id,picked.node_id,picked.member_id)=(selected.parent_id,selected.node_id,assignee.member_id)
	WHERE r.archived_at IS NULL AND r.terminated_at IS NULL AND task.archived_at IS NULL AND task.terminated_at IS NULL AND ` + rowVisible + `
	AND (task.planned_start_date IS NOT NULL OR task.planned_due_date IS NOT NULL OR task.estimate_minutes IS NOT NULL)
	AND (task.planned_start_date IS NULL OR task.planned_start_date <= $9::date)
	AND (task.planned_due_date IS NULL OR task.planned_due_date >= $8::date)
	AND ($10 OR (task.planned_start_date <= task.planned_due_date AND task.estimate_minutes IS NOT NULL))
	LIMIT $11`
	rows, err := access.tx.QueryContext(ctx, query,
		access.tenantID(), access.projectID, parents, nodes, subjects, access.memberID(), access.admin,
		input.DateRange.StartDate, input.DateRange.EndDate, input.IncludeUnscheduled, limit)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (panoramaTimelineNodeTaskRow, error) {
		var result panoramaTimelineNodeTaskRow
		var ordinal, assigneePosition, assigneeCount int
		task := &result.task
		if err := row.Scan(&ordinal, &task.RecordID, &task.RecordTypeID, &task.Title, &task.Status,
			&task.PlannedStartDate, &task.PlannedDueDate, &task.TaskEstimatedMinutes, &assigneePosition, &assigneeCount); err != nil {
			return result, err
		}
		result.itemIndex = indexes[ordinal-1]
		if task.TaskEstimatedMinutes != nil {
			share := int(recordNodeTaskShare(int64(*task.TaskEstimatedMinutes), assigneePosition-1, assigneeCount))
			task.MemberEstimatedMinutes = &share
		}
		return result, nil
	})
}

func allocatePanoramaTimelineNodeTasks(ctx context.Context, calendar tenantWorkCalendar, rows []panoramaTimelineNodeTaskRow,
	window panoramaquery.MetricDateRange,
) error {
	schedules := make([]panoramaMetricObjectRow, 0, len(rows))
	scheduled := make([]int, 0, len(rows))
	for i := range rows {
		task := &rows[i].task
		task.ScheduleStatus = timelineIncomplete
		if _, _, valid := panoramaMetricAllocationDates(task.PlannedStartDate, task.PlannedDueDate); !valid {
			continue
		}
		task.DisplayStartDate = max(task.PlannedStartDate, window.StartDate)
		task.DisplayDueDate = min(task.PlannedDueDate, window.EndDate)
		if task.MemberEstimatedMinutes == nil {
			continue
		}
		task.ScheduleStatus = timelineScheduled
		scheduled = append(scheduled, i)
		schedules = append(schedules, panoramaMetricObjectRow{personalWorkloadSchedules: []itemSchedule{{
			StartDate: task.PlannedStartDate, DueDate: task.PlannedDueDate, EstimateMinutes: task.MemberEstimatedMinutes,
		}}})
	}
	if err := allocatePanoramaMetricObjects(ctx, calendar, schedules, &window); err != nil {
		return err
	}
	for i, index := range scheduled {
		rows[index].task.AllocatedMinutes = schedules[i].allocatedMinutes
	}
	return nil
}

// Timeline continuation cursor.
type panoramaWorkloadTimelineCursor struct {
	Version int    `json:"v"`
	Scope   string `json:"scope"`
	State   string `json:"state"`
	Offset  int    `json:"offset"`
}

func encodePanoramaWorkloadTimelineCursor(scope, state string, offset int) (string, error) {
	raw, err := json.Marshal(panoramaWorkloadTimelineCursor{Version: 2, Scope: scope, State: state, Offset: offset})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodePanoramaWorkloadTimelineCursor(cursor, scope string) (panoramaWorkloadTimelineCursor, error) {
	if cursor == "" {
		return panoramaWorkloadTimelineCursor{}, nil
	}
	if len(cursor) > maxPanoramaWorkloadTimelineCursorBytes {
		return panoramaWorkloadTimelineCursor{}, invalidPanoramaWorkloadTimelineCursor()
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	var position panoramaWorkloadTimelineCursor
	if err != nil || json.Unmarshal(raw, &position) != nil || position.Version != 2 || position.Scope != scope ||
		position.Offset < 1 || position.Offset >= panoramaquery.MaxPanoramaMetricObjects {
		return panoramaWorkloadTimelineCursor{}, invalidPanoramaWorkloadTimelineCursor()
	}
	digest, err := base64.RawURLEncoding.Strict().DecodeString(position.State)
	if err != nil || len(digest) != 32 {
		return panoramaWorkloadTimelineCursor{}, invalidPanoramaWorkloadTimelineCursor()
	}
	return position, nil
}

func invalidPanoramaWorkloadTimelineCursor() error {
	return errs.Invalid("invalid_cursor", "工作量时间表分页标识无效或不属于此查询")
}

func stalePanoramaWorkloadTimelineCursor() error {
	return errs.Conflict("stale_query_cursor", "工作量时间表或可访问的数据已更新，请从首屏重新加载")
}
