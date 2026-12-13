package planning

import (
	"context"
	"slices"
	"time"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

type recordPlanDraftScheduleScope struct {
	graph          recordPlanScheduleGraph
	order          []int
	affected       []bool
	anchors        map[int]bool
	edits          map[int]planningbiz.RecordPlanDraftEdit
	pairs          []recordPlanAutoContainmentPair
	relevantRowIDs []string
}

type recordPlanDraftAnchor struct {
	start  *time.Time
	finish *time.Time
}

func selectRecordPlanDraftScheduleScope(rows []planningbiz.RecordPlanRow, edges []recordPlanScheduleEdge, pairs []recordPlanAutoContainmentPair,
	edits []planningbiz.RecordPlanDraftEdit, direction string) (recordPlanDraftScheduleScope, error) {
	if direction != "" && direction != "forward" && direction != "backward" {
		return recordPlanDraftScheduleScope{}, planningbiz.Invalid("invalid_record_plan_schedule", "请选择正排或倒排")
	}
	positions := make(map[string]int, len(rows))
	for index, row := range rows {
		positions[row.ID] = index
	}
	scope := recordPlanDraftScheduleScope{anchors: make(map[int]bool), edits: make(map[int]planningbiz.RecordPlanDraftEdit), affected: make([]bool, len(rows))}
	step := recordPlanScheduleChangeStep(direction)
	var queue []int
	for _, edit := range edits {
		index, found := positions[edit.RowID]
		if !found {
			return recordPlanDraftScheduleScope{}, incompleteRecordPlanScheduleScope()
		}
		row := rows[index]
		if row.Kind != "task" && row.Kind != "node" {
			return recordPlanDraftScheduleScope{}, planningbiz.Invalid("invalid_record_plan_schedule", "草稿排期只支持任务和流程节点")
		}
		if row.IsMilestone {
			return recordPlanDraftScheduleScope{}, planningbiz.Invalid("invalid_record_milestone_schedule", "请在计划表编辑里程碑截止日")
		}
		if _, duplicate := scope.edits[index]; duplicate {
			return recordPlanDraftScheduleScope{}, planningbiz.Invalid("invalid_record_plan_schedule", "每项活动只能出现一次")
		}
		scope.edits[index] = edit
		if direction != "" && recordPlanDraftEditAnchors(row, edit, step) {
			scope.anchors[index] = true
			scope.affected[index] = true
			queue = append(queue, index)
		}
	}
	if len(queue) == 0 {
		for index, row := range rows {
			if scope.edits[index].RowID != "" {
				scope.relevantRowIDs = append(scope.relevantRowIDs, row.ID)
			}
		}
		return scope, nil
	}
	graph, err := buildRecordPlanScheduleGraph(rows, edges, step)
	if err != nil {
		return recordPlanDraftScheduleScope{}, err
	}
	scope.graph, scope.order = graph, recordPlanScheduleOrder(graph)
	if len(scope.order) != len(rows) {
		return recordPlanDraftScheduleScope{}, conflict("record_plan_schedule_cycle", "计划表依赖存在循环，无法重排")
	}
	memberships := make([][]int, len(rows))
	for _, pair := range pairs {
		node, nodeFound := positions[pair.NodeRowID]
		task, taskFound := positions[pair.TaskRowID]
		if !nodeFound || !taskFound || rows[node].Kind != "node" || rows[node].IsMilestone || rows[task].Kind != "task" {
			return recordPlanDraftScheduleScope{}, incompleteRecordPlanScheduleScope()
		}
		memberships[node] = append(memberships[node], task)
		memberships[task] = append(memberships[task], node)
	}
	visit := func(index int) {
		if !scope.affected[index] {
			scope.affected[index] = true
			queue = append(queue, index)
		}
	}
	for head := 0; head < len(queue); head++ {
		index := queue[head]
		for _, next := range graph.neighbors[index] {
			visit(next.index)
		}
		for _, member := range memberships[index] {
			visit(member)
		}
	}
	for index, row := range rows {
		if scope.affected[index] || scope.edits[index].RowID != "" || slices.ContainsFunc(graph.neighbors[index], func(next recordPlanScheduleNeighbor) bool {
			return scope.affected[next.index]
		}) {
			scope.relevantRowIDs = append(scope.relevantRowIDs, row.ID)
		}
	}
	for _, pair := range pairs {
		if scope.affected[positions[pair.NodeRowID]] {
			scope.pairs = append(scope.pairs, pair)
		}
	}
	return scope, nil
}

func recordPlanDraftEditAnchors(row planningbiz.RecordPlanRow, edit planningbiz.RecordPlanDraftEdit, step int) bool {
	if edit.Dates != nil {
		start, due, _ := row.Schedule.Columns()
		return start != edit.Dates.StartDate || due != edit.Dates.DueDate
	}
	return edit.PlannedDuration != nil && directionalRecordPlanDate(row.Schedule, step) != "" &&
		!equalRecordPlanDuration(row.PlannedDurationWorkdays, edit.PlannedDuration.Workdays)
}

func planRecordPlanDraft(ctx context.Context, calendar planningbiz.TenantWorkCalendar, rows []planningbiz.RecordPlanRow, edges []recordPlanScheduleEdge,
	pairs []recordPlanAutoContainmentPair, edits []planningbiz.RecordPlanDraftEdit, direction string) ([]RecordPlanScheduleItem, error) {
	scope, err := selectRecordPlanDraftScheduleScope(rows, edges, pairs, edits, direction)
	if err != nil {
		return nil, err
	}
	items := make([]RecordPlanScheduleItem, len(rows))
	for index, row := range rows {
		if edit, exists := scope.edits[index]; exists {
			items[index], err = recordPlanDraftEditedItem(row, edit)
			if err != nil {
				return nil, err
			}
		}
	}
	if len(scope.anchors) != 0 {
		working := newWorkCalendarEvaluator(calendar)
		if err := planLinkedRecordPlanDraft(ctx, working, rows, scope, items, recordPlanScheduleChangeStep(direction)); err != nil {
			return nil, err
		}
	}
	return slices.DeleteFunc(items, func(item RecordPlanScheduleItem) bool { return !item.Changed }), nil
}

func recordPlanDraftEditedItem(row planningbiz.RecordPlanRow, edit planningbiz.RecordPlanDraftEdit) (RecordPlanScheduleItem, error) {
	item := newRecordPlanScheduleItem(row)
	item.Reason = "requested"
	item.Schedule.StartDate, item.Schedule.DueDate, item.Schedule.EstimateMinutes = row.Schedule.Columns()
	if edit.Dates != nil {
		item.Schedule.StartDate, item.Schedule.DueDate = edit.Dates.StartDate, edit.Dates.DueDate
	}
	if edit.Estimate != nil {
		item.Schedule.EstimateMinutes = edit.Estimate.Minutes
	}
	if duration := edit.PlannedDuration; duration != nil {
		if duration.Workdays != nil && (*duration.Workdays < 1 || *duration.Workdays > maxRecordPlanWorkdays) {
			return RecordPlanScheduleItem{}, planningbiz.Invalid("invalid_record_plan_schedule", "工期须为 1 至 366 个工作日")
		}
		item.PlannedDurationChanged = !equalRecordPlanDuration(row.PlannedDurationWorkdays, duration.Workdays)
		item.PlannedDurationWorkdays = duration.Workdays
	}
	next, err := normalizeSchedule(&item.Schedule)
	if err != nil {
		return RecordPlanScheduleItem{}, err
	}
	item.Changed = !row.Schedule.Equal(next) || item.PlannedDurationChanged
	return item, nil
}

func planLinkedRecordPlanDraft(ctx context.Context, calendar workCalendarEvaluator, rows []planningbiz.RecordPlanRow, scope recordPlanDraftScheduleScope,
	items []RecordPlanScheduleItem, step int) error {
	bounds, err := newRecordPlanChangeEndpointBounds(ctx, calendar, len(rows))
	if err != nil {
		return err
	}
	plan := recordPlanChangeContainment{bounds: bounds, items: items, children: make([][]int, len(rows)),
		member: make([]bool, len(rows)), references: make([][]string, len(rows))}
	known := make([]bool, len(rows)*2)
	fix := func(endpoint int, day *time.Time) {
		if day != nil {
			bounds.fix(endpoint, *day)
			known[endpoint] = true
		}
	}
	for _, pair := range scope.pairs {
		node, task := scope.graph.positions[pair.NodeRowID], scope.graph.positions[pair.TaskRowID]
		plan.children[node] = append(plan.children[node], task)
		plan.member[task] = true
	}
	var anchor *time.Time
	for index, row := range rows {
		if !scope.affected[index] {
			continue
		}
		item := &items[index]
		if item.RowID == "" {
			*item = newRecordPlanScheduleItem(row)
			item.Reason = "dependency"
		}
		if scope.anchors[index] || row.IsMilestone {
			dates, err := recordPlanDraftAnchorDates(ctx, calendar, row, scope.edits[index], item, step)
			if err != nil {
				return err
			}
			item.Fixed = true
			fix(index*2, dates.start)
			fix(index*2+1, dates.finish)
			if scope.anchors[index] {
				preferred := dates.start
				if step < 0 || preferred == nil {
					preferred = dates.finish
				}
				if preferred == nil {
					preferred = dates.start
				}
				if preferred != nil && (anchor == nil || recordPlanDateRestricts(*preferred, *anchor, step)) {
					anchor = preferred
				}
			}
			continue
		}
		if _, err := prepareRecordPlanCalendarItem(ctx, calendar, item); err != nil {
			return err
		}
		longest := item.Workdays
		if len(plan.children[index]) > 0 {
			longest = maxRecordPlanWorkdays
		}
		bounds.add(index*2, index*2+1, item.Workdays-1)
		bounds.add(index*2+1, index*2, 1-longest)
	}
	addConstraint := func(source, target, offset int) error {
		if (items[source/2].Fixed && !known[source]) || (items[target/2].Fixed && !known[target]) {
			return conflict("record_plan_schedule_change_boundary_required", "参与联动的固定活动须填写依赖引用的日期")
		}
		bounds.add(source, target, offset)
		return nil
	}
	for _, pair := range scope.pairs {
		node, task := scope.graph.positions[pair.NodeRowID], scope.graph.positions[pair.TaskRowID]
		if err := addConstraint(node*2, task*2, 0); err != nil {
			return err
		}
		if err := addConstraint(task*2+1, node*2+1, 0); err != nil {
			return err
		}
	}
	for index, row := range rows {
		for _, next := range scope.graph.neighbors[index] {
			if !scope.affected[next.index] {
				continue
			}
			source := recordPlanEndpointIndex(index, next.sourceDate)
			target := recordPlanEndpointIndex(next.index, next.targetDate)
			if scope.affected[index] {
				plan.references[next.index] = append(plan.references[next.index], row.ID)
			} else {
				boundary, valid := parseRecordPlanWorkingDate(calendar, recordPlanScheduleRowBoundaryDate(row, next.sourceDate))
				if !valid {
					return conflict("record_plan_schedule_change_boundary_required", "范围外的依赖活动须填写规则引用的工作日日期")
				}
				items[index].Fixed = true
				fix(source, &boundary)
			}
			if step < 0 {
				source, target = target, source
			}
			if err := addConstraint(source, target, next.offset*step); err != nil {
				return err
			}
		}
	}
	if err := bounds.solve(ctx, calendar, items); err != nil {
		return err
	}
	var fallback time.Time
	if anchor != nil {
		fallback = *anchor
	}
	return chooseRecordPlanDraftDates(ctx, calendar, rows, scope, plan, fallback, step)
}

func recordPlanDraftAnchorDates(ctx context.Context, calendar workCalendarEvaluator, row planningbiz.RecordPlanRow, edit planningbiz.RecordPlanDraftEdit,
	item *RecordPlanScheduleItem, step int) (recordPlanDraftAnchor, error) {
	if row.IsMilestone {
		dates, err := fixedRecordPlanMilestoneDates(calendar, row.Schedule)
		return recordPlanDraftAnchor{start: &dates.start, finish: &dates.finish}, err
	}
	if edit.Dates == nil {
		proposed, dates, err := prepareRecordPlanChange(ctx, calendar, row, RecordPlanScheduleChange{RowID: row.ID, PlannedDuration: edit.PlannedDuration}, step)
		if err != nil {
			return recordPlanDraftAnchor{}, err
		}
		proposed.Schedule.EstimateMinutes = item.Schedule.EstimateMinutes
		proposed.Changed = proposed.Changed || !row.Schedule.Equal(&proposed.Schedule)
		*item = proposed
		return recordPlanDraftAnchor{start: &dates.start, finish: &dates.finish}, nil
	}
	var dates recordPlanDraftAnchor
	for _, endpoint := range []struct {
		raw string
		day **time.Time
	}{{edit.Dates.StartDate, &dates.start}, {edit.Dates.DueDate, &dates.finish}} {
		if endpoint.raw == "" {
			continue
		}
		day, valid := parseRecordPlanWorkingDate(calendar, endpoint.raw)
		if !valid {
			return recordPlanDraftAnchor{}, planningbiz.Invalid("record_plan_schedule_change_nonworking_date", "参与联动的起止日期须为企业日历中的工作日")
		}
		*endpoint.day = &day
	}
	if dates.start != nil && dates.finish != nil {
		days, err := countRecordPlanWorkdays(ctx, calendar, *dates.start, *dates.finish)
		if err != nil {
			return recordPlanDraftAnchor{}, err
		}
		if days > maxRecordPlanWorkdays {
			return recordPlanDraftAnchor{}, planningbiz.Invalid("invalid_record_plan_schedule", "草稿排期不能超过 366 个工作日")
		}
		item.Workdays = days
	}
	return dates, nil
}

func chooseRecordPlanDraftDates(ctx context.Context, calendar workCalendarEvaluator, rows []planningbiz.RecordPlanRow, scope recordPlanDraftScheduleScope,
	plan recordPlanChangeContainment, anchor time.Time, step int) error {
	for _, index := range scope.order {
		item := &plan.items[index]
		if !plan.member[index] || item.Fixed || len(plan.references[index]) != 0 {
			continue
		}
		start, due, _ := item.Current.Columns()
		if _, valid := parseRecordPlanWorkingDate(calendar, start); !valid {
			continue
		}
		if _, valid := parseRecordPlanWorkingDate(calendar, due); !valid {
			continue
		}
		if err := plan.choose(ctx, calendar, index, anchor, step, true); err != nil {
			return err
		}
	}
	ordinary := make([]bool, len(rows))
	recalculate := make([]bool, len(rows))
	for _, index := range scope.order {
		if !scope.affected[index] {
			continue
		}
		item := &plan.items[index]
		ordinary[index] = ordinary[index] || scope.anchors[index]
		if !item.Fixed {
			preserveDate := plan.member[index] || (!ordinary[index] && !recalculate[index])
			if err := plan.choose(ctx, calendar, index, anchor, step, preserveDate); err != nil {
				return err
			}
			dates := recordPlanDates{start: plan.bounds.earliest[index*2], finish: plan.bounds.earliest[index*2+1]}
			setRecordPlanScheduleDates(item, dates)
			item.Changed = item.Changed || item.PlannedDurationChanged
			item.RelatedRowIDs = plan.references[index]
			if len(plan.children[index]) != 0 {
				if err := plan.describeParent(ctx, calendar, index, dates, item); err != nil {
					return err
				}
			}
			slices.Sort(item.RelatedRowIDs)
			item.RelatedRowIDs = slices.Compact(item.RelatedRowIDs)
		}
		for _, next := range scope.graph.neighbors[index] {
			ordinary[next.index] = ordinary[next.index] || ordinary[index]
			endpoint := recordPlanEndpointIndex(index, next.sourceDate)
			saved := recordPlanScheduleRowBoundaryDate(rows[index], next.sourceDate)
			recalculate[next.index] = recalculate[next.index] || plan.bounds.earliest[endpoint].Format(time.DateOnly) != saved
		}
		if scope.anchors[index] {
			item.Fixed = false
		}
	}
	return nil
}
