package store

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"

	"ones.local/backend/internal/authzsql"
)

const maxPanoramaWorkloadTimelineNodeTasks = 5000

type panoramaTimelineNodeTaskRow struct {
	itemIndex int
	task      PanoramaWorkloadTimelineNodeTask
}

func loadPanoramaWorkloadTimelineNodeTasks(ctx context.Context, sources []panoramaQuerySource, items []panoramaWorkloadTimelineItem,
	input PanoramaWorkloadTimelineInput, calendar TenantWorkCalendar,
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
	access := make(map[string]recordAccess, len(byProject))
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
			return invalid("panorama_workload_timeline_limit", "时间线的节点任务明细超过 5000 条，请缩小查询范围")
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
		slices.SortFunc(items[i].NodeTasks, func(a, b PanoramaWorkloadTimelineNodeTask) int {
			return cmp.Compare(a.RecordID, b.RecordID)
		})
	}
	return nil
}

func projectPanoramaTimelineNodeTaskRevisions(ctx context.Context, items []panoramaWorkloadTimelineItem,
	accessByProject map[string]recordAccess, rows []panoramaTimelineNodeTaskRow,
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
	revisions, err := loadWorkItemRevisionScope(ctx, scope.tx, scope.actor, targets, authzsql.Active)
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

func queryPanoramaTimelineNodeTasks(ctx context.Context, access recordAccess, items []panoramaWorkloadTimelineItem,
	indexes []int, input PanoramaWorkloadTimelineInput, limit int,
) ([]panoramaTimelineNodeTaskRow, error) {
	parents, nodes, subjects := make([]string, 0, len(indexes)), make([]string, 0, len(indexes)), make([]string, 0, len(indexes))
	for _, index := range indexes {
		item := items[index]
		parents, nodes, subjects = append(parents, item.RecordID), append(nodes, item.NodeID), append(subjects, item.MemberID)
	}
	return queryRows(ctx, access.tx, func(row scanner) (panoramaTimelineNodeTaskRow, error) {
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
	}, `WITH picks AS (
		SELECT * FROM unnest($3::uuid[], $4::text[], $5::text[]) WITH ORDINALITY AS picked(parent_id,node_id,member_id,item_number)
	), selected_nodes AS (
		SELECT DISTINCT parent_id,node_id FROM picks
	)
	SELECT picked.item_number,task.id,task.type_id,task.title,task.status,
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),''),
		task.estimate_minutes,assignee.position,assignee.total
	FROM selected_nodes selected
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,selected.parent_id)
	JOIN record_node_task_bindings binding ON `+currentRecordTaskNodeScope+` AND binding.owner_node_id=selected.node_id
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
	WHERE r.archived_at IS NULL AND task.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(6), authzsql.Param(7), authzsql.NotDeleted)+`
	AND (task.planned_start_date IS NOT NULL OR task.planned_due_date IS NOT NULL OR task.estimate_minutes IS NOT NULL)
	AND (task.planned_start_date IS NULL OR task.planned_start_date <= $9::date)
	AND (task.planned_due_date IS NULL OR task.planned_due_date >= $8::date)
	AND ($10 OR (task.planned_start_date <= task.planned_due_date AND task.estimate_minutes IS NOT NULL))
	LIMIT $11`, access.actor.TenantID, access.projectID, parents, nodes, subjects, access.memberID(), access.admin,
		input.DateRange.StartDate, input.DateRange.EndDate, input.IncludeUnscheduled, limit)
}

func allocatePanoramaTimelineNodeTasks(ctx context.Context, calendar TenantWorkCalendar, rows []panoramaTimelineNodeTaskRow,
	window PanoramaMetricDateRange,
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
		// Treat each task as a workload component so a zero share has the same
		// allocation bounds and result it has in the parent node's workload.
		schedules = append(schedules, panoramaMetricObjectRow{personalWorkloadSchedules: []Schedule{{
			StartDate: task.PlannedStartDate, DueDate: task.PlannedDueDate, EstimateMinutes: task.MemberEstimatedMinutes,
		}}})
	}
	if err := allocatePanoramaMetricObjects(ctx, calendar, schedules, &window); err != nil {
		return err
	}
	for i, index := range scheduled {
		rows[index].task.AllocatedMinutes = schedules[i].AllocatedMinutes
	}
	return nil
}
