package store

import (
	"context"
	"slices"
	"time"
)

type recordPlanMilestoneScheduleScope struct {
	phaseByRowID   map[string]string
	relevantRowIDs []string
	edges          []recordPlanScheduleEdge
	pairs          []recordPlanAutoContainmentPair
}

// Scope selection is independent of date values and can be used before authorizing
// the selected nodes and their fixed boundary neighbors.
func selectRecordPlanMilestoneScheduleScope(rows []RecordPlanRow, edges []recordPlanScheduleEdge, anchorRowID string,
	ownedTaskRowIDs []string, pairs []recordPlanAutoContainmentPair, otherMilestoneEdges []recordPlanScheduleEdge) (recordPlanMilestoneScheduleScope, error) {
	if len(rows) == 0 || len(rows) > maxRecordPlanScheduleRows {
		return recordPlanMilestoneScheduleScope{}, invalid("invalid_record_plan_schedule", "计划表须包含活动，且活动数量不能超出排期上限")
	}
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	if anchor := byID[anchorRowID]; anchor.Kind != "node" || !anchor.IsMilestone {
		return recordPlanMilestoneScheduleScope{}, invalid("invalid_record_milestone_schedule", "请选择当前计划表中的里程碑节点")
	}
	allEdges := slices.Clone(edges)
	for _, taskID := range ownedTaskRowIDs {
		if byID[taskID].Kind != "task" {
			return recordPlanMilestoneScheduleScope{}, incompleteRecordPlanScheduleScope()
		}
		allEdges = append(allEdges, recordPlanScheduleEdge{From: taskID, To: anchorRowID, Kind: taskDependencyFinishToFinish})
	}
	forward, backward := make(map[string][]string), make(map[string][]string)
	for _, edge := range allEdges {
		forward[edge.From] = append(forward[edge.From], edge.To)
		backward[edge.To] = append(backward[edge.To], edge.From)
	}
	discover := func(neighbors map[string][]string) []string {
		seen := map[string]bool{anchorRowID: true}
		queue := []string{anchorRowID}
		for head := 0; head < len(queue); head++ {
			for _, next := range neighbors[queue[head]] {
				if !seen[next] {
					seen[next] = true
					queue = append(queue, next)
				}
			}
		}
		return queue[1:]
	}
	scope := recordPlanMilestoneScheduleScope{phaseByRowID: map[string]string{anchorRowID: "anchor"}}
	for _, id := range discover(forward) {
		scope.phaseByRowID[id] = "after"
	}
	// Prefer the predecessor classification for a row reachable in both
	// directions. Endpoint solving still checks whether the cycle is feasible.
	for _, id := range discover(backward) {
		scope.phaseByRowID[id] = "before"
	}
	relevant := map[string]bool{anchorRowID: true}
	for _, edge := range allEdges {
		if scope.phaseByRowID[edge.From] != "" || scope.phaseByRowID[edge.To] != "" {
			scope.edges = append(scope.edges, edge)
			relevant[edge.From], relevant[edge.To] = true, true
		}
	}
	// Other owners' due dates constrain tasks already in scope. The ownership
	// relation alone does not bring that milestone's own plan into this preview.
	for _, edge := range otherMilestoneEdges {
		if scope.phaseByRowID[edge.From] == "" {
			continue
		}
		if byID[edge.From].Kind != "task" || !byID[edge.To].IsMilestone || edge.Kind != taskDependencyFinishToFinish || edge.Rule != nil {
			return recordPlanMilestoneScheduleScope{}, incompleteRecordPlanScheduleScope()
		}
		scope.edges = append(scope.edges, edge)
		relevant[edge.To] = true
	}
	for _, pair := range pairs {
		if scope.phaseByRowID[pair.NodeRowID] != "" || scope.phaseByRowID[pair.TaskRowID] != "" {
			if byID[pair.NodeRowID].Kind != "node" || byID[pair.TaskRowID].Kind != "task" {
				return recordPlanMilestoneScheduleScope{}, incompleteRecordPlanScheduleScope()
			}
			scope.pairs = append(scope.pairs, pair)
			relevant[pair.NodeRowID], relevant[pair.TaskRowID] = true, true
		}
	}
	for _, row := range rows {
		if relevant[row.ID] {
			scope.relevantRowIDs = append(scope.relevantRowIDs, row.ID)
		}
	}
	if len(scope.relevantRowIDs) != len(relevant) {
		return recordPlanMilestoneScheduleScope{}, incompleteRecordPlanScheduleScope()
	}
	return scope, nil
}

func planRecordScheduleAroundMilestone(ctx context.Context, calendar TenantWorkCalendar, rows []RecordPlanRow,
	edges []recordPlanScheduleEdge, input RecordPlanScheduleInput, anchorRowID string, ownedTaskRowIDs []string,
	otherMilestoneEdges []recordPlanScheduleEdge, pairs ...recordPlanAutoContainmentPair) ([]RecordPlanScheduleItem, error) {
	scope, err := selectRecordPlanMilestoneScheduleScope(rows, edges, anchorRowID, ownedTaskRowIDs, pairs, otherMilestoneEdges)
	if err != nil {
		return nil, err
	}
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	relevant := make([]RecordPlanRow, 0, len(scope.relevantRowIDs))
	for _, id := range scope.relevantRowIDs {
		relevant = append(relevant, byID[id])
	}
	for _, id := range input.FixedRowIDs {
		if _, ok := byID[id]; !ok {
			return nil, invalid("invalid_record_plan_schedule", "固定日期须引用当前计划表中的活动")
		}
	}
	for _, duration := range input.Durations {
		if scope.phaseByRowID[duration.RowID] == "" {
			return nil, invalid("invalid_record_plan_schedule", "工期设置须引用本次里程碑排期范围内的活动")
		}
	}
	graph, err := buildRecordPlanScheduleGraph(relevant, scope.edges, 1)
	if err != nil {
		return nil, err
	}
	working := newWorkCalendarEvaluator(calendar)
	anchor, err := fixedRecordPlanMilestoneDates(working, byID[anchorRowID].Schedule)
	if err != nil {
		return nil, err
	}
	items, fixed, err := prepareRecordPlanMilestoneActivities(ctx, working, relevant, scope, graph, input, anchor.finish)
	if err != nil {
		return nil, err
	}
	constraints := make([][]recordPlanEndpointConstraint, 2*len(items))
	for from, neighbors := range graph.neighbors {
		for _, neighbor := range neighbors {
			source := recordPlanEndpointIndex(from, neighbor.sourceDate)
			target := recordPlanEndpointIndex(neighbor.index, neighbor.targetDate)
			constraints[source] = append(constraints[source], recordPlanEndpointConstraint{target: target, offset: neighbor.offset})
		}
	}
	for _, pair := range scope.pairs {
		node, task := graph.positions[pair.NodeRowID]*2, graph.positions[pair.TaskRowID]*2
		constraints[node] = append(constraints[node], recordPlanEndpointConstraint{target: task})
		constraints[task+1] = append(constraints[task+1], recordPlanEndpointConstraint{target: node + 1})
	}
	checked := make([]bool, len(fixed))
	for source, outgoing := range constraints {
		for _, edge := range outgoing {
			for _, endpoint := range []int{source, edge.target} {
				if items[endpoint/2].MilestonePhase != "" || checked[endpoint] {
					continue
				}
				field := "start"
				if endpoint%2 == 1 {
					field = "finish"
				}
				boundary, ok := parseRecordPlanWorkingDate(working, recordPlanScheduleRowBoundaryDate(relevant[endpoint/2], field))
				if !ok {
					return nil, conflict("record_plan_schedule_change_boundary_required", "范围外的依赖活动须填写规则引用的工作日日期")
				}
				fixed[endpoint] = boundary
				checked[endpoint] = true
			}
		}
	}
	for endpoint := range fixed {
		if items[endpoint/2].MilestonePhase == "" && !checked[endpoint] {
			// There is no edge on this endpoint of an external activity.
			fixed[endpoint] = anchor.finish
		}
	}
	return solveRecordPlanMilestoneActivities(ctx, working, constraints, items, fixed, scope, graph.positions)
}

func prepareRecordPlanMilestoneActivities(ctx context.Context, calendar workCalendarEvaluator, rows []RecordPlanRow,
	scope recordPlanMilestoneScheduleScope, graph recordPlanScheduleGraph, input RecordPlanScheduleInput,
	anchor time.Time) ([]RecordPlanScheduleItem, []time.Time, error) {
	items := make([]RecordPlanScheduleItem, len(rows))
	fixed := make([]time.Time, 2*len(rows))
	for index, row := range rows {
		items[index] = newRecordPlanScheduleItem(row)
		items[index].MilestonePhase = scope.phaseByRowID[row.ID]
		items[index].Fixed = items[index].MilestonePhase == ""
	}
	for _, id := range input.FixedRowIDs {
		if index, ok := graph.positions[id]; ok {
			items[index].Fixed = true
		}
	}
	for _, duration := range input.Durations {
		item := &items[graph.positions[duration.RowID]]
		if item.IsMilestone {
			return nil, nil, invalid("invalid_record_milestone_schedule", "里程碑只填写截止日")
		}
		item.Workdays = duration.Workdays
	}
	for index := range items {
		item := &items[index]
		if item.MilestonePhase == "" {
			continue
		}
		if item.MilestonePhase == "anchor" {
			item.Fixed = true
			fixed[index*2], fixed[index*2+1] = anchor, anchor
			continue
		}
		dates, err := prepareRecordPlanCalendarItem(ctx, calendar, item)
		if err != nil {
			return nil, nil, err
		}
		fixed[index*2], fixed[index*2+1] = dates.start, dates.finish
	}
	return items, fixed, nil
}

func solveRecordPlanMilestoneActivities(ctx context.Context, calendar workCalendarEvaluator,
	constraints [][]recordPlanEndpointConstraint, items []RecordPlanScheduleItem, fixed []time.Time,
	scope recordPlanMilestoneScheduleScope, positions map[string]int) ([]RecordPlanScheduleItem, error) {
	widening := make(map[int]bool)
	for _, pair := range scope.pairs {
		index := positions[pair.NodeRowID]
		if !items[index].Fixed {
			widening[index] = true
		}
	}
	withDurations := func(expand bool) [][]recordPlanEndpointConstraint {
		result := make([][]recordPlanEndpointConstraint, len(constraints))
		for index, outgoing := range constraints {
			result[index] = slices.Clone(outgoing)
		}
		for index, item := range items {
			if item.Fixed {
				continue
			}
			start, finish := index*2, index*2+1
			longest := item.Workdays
			if expand && widening[index] {
				longest = maxRecordPlanWorkdays
			}
			result[start] = append(result[start], recordPlanEndpointConstraint{target: finish, offset: item.Workdays - 1})
			result[finish] = append(result[finish], recordPlanEndpointConstraint{target: start, offset: 1 - longest})
		}
		return result
	}
	dates, err := solveRecordPlanMilestoneDates(ctx, calendar, withDurations(false), items, fixed)
	if len(widening) > 0 && canRetryRecordPlanContainment(err) {
		dates, err = solveRecordPlanMilestoneWithWidening(ctx, calendar, withDurations(true), items, fixed, widening)
	}
	if err != nil {
		return nil, err
	}
	for index := range items {
		item := &items[index]
		span := recordPlanDates{start: dates[index*2], finish: dates[index*2+1]}
		if item.MilestonePhase == "" {
			continue
		}
		setRecordPlanScheduleDates(item, span)
		if widening[index] {
			workdays, err := countRecordPlanWorkdays(ctx, calendar, span.start, span.finish)
			if err != nil {
				return nil, err
			}
			item.Workdays = workdays
		}
	}
	return slices.DeleteFunc(items, func(item RecordPlanScheduleItem) bool { return item.MilestonePhase == "" }), nil
}

func solveRecordPlanMilestoneWithWidening(ctx context.Context, calendar workCalendarEvaluator,
	forward [][]recordPlanEndpointConstraint, items []RecordPlanScheduleItem, fixed []time.Time, widening map[int]bool) ([]time.Time, error) {
	dates, err := solveRecordPlanMilestoneDates(ctx, calendar, forward, items, fixed)
	if err != nil {
		return nil, err
	}
	// Establish feasibility with relaxed containment ranges, then restore exact
	// durations wherever the result still satisfies the complete plan. Keep the
	// plan's row order when several individual relaxations could resolve a conflict.
	for index, item := range items {
		if !widening[index] {
			continue
		}
		start, finish := index*2, index*2+1
		span, err := countRecordPlanWorkdays(ctx, calendar, dates[start], dates[finish])
		if err != nil {
			return nil, err
		}
		previous := forward[finish]
		forward[finish] = append(previous, recordPlanEndpointConstraint{target: start, offset: 1 - item.Workdays})
		if span != item.Workdays {
			exact, err := solveRecordPlanMilestoneDates(ctx, calendar, forward, items, fixed)
			if canRetryRecordPlanContainment(err) {
				forward[finish] = previous
				continue
			}
			if err != nil {
				return nil, err
			}
			dates = exact
		}
		delete(widening, index)
	}
	if err := tightenRecordPlanMilestoneSpans(ctx, calendar, forward, items, widening, dates); err != nil {
		return nil, err
	}
	return dates, nil
}

func tightenRecordPlanMilestoneSpans(ctx context.Context, calendar workCalendarEvaluator,
	forward [][]recordPlanEndpointConstraint, items []RecordPlanScheduleItem, widening map[int]bool, dates []time.Time) error {
	backward := reverseRecordPlanMilestoneConstraints(forward)
	for index, item := range items {
		if !widening[index] {
			continue
		}
		endpoint, other := index*2, index*2+1
		constraints, step := forward, -1
		if item.MilestonePhase == "before" {
			endpoint, other = other, endpoint
			constraints, step = backward, 1
		}
		// Move only the spare endpoint toward the other. Inverting its outgoing
		// bounds (incoming for a predecessor) keeps every other date feasible.
		bound := dates[other]
		for _, edge := range constraints[endpoint] {
			if err := boundRecordPlanEndpoint(ctx, calendar, &bound, dates[edge.target], -edge.offset, step); err != nil {
				return err
			}
		}
		dates[endpoint] = bound
	}
	return nil
}

func reverseRecordPlanMilestoneConstraints(forward [][]recordPlanEndpointConstraint) [][]recordPlanEndpointConstraint {
	backward := make([][]recordPlanEndpointConstraint, len(forward))
	for source, outgoing := range forward {
		for _, edge := range outgoing {
			backward[edge.target] = append(backward[edge.target], recordPlanEndpointConstraint{target: source, offset: -edge.offset})
		}
	}
	return backward
}

func solveRecordPlanMilestoneDates(ctx context.Context, calendar workCalendarEvaluator,
	forward [][]recordPlanEndpointConstraint, items []RecordPlanScheduleItem, fixed []time.Time) ([]time.Time, error) {
	backward := reverseRecordPlanMilestoneConstraints(forward)
	last, err := seekRecordPlanWorkday(ctx, calendar, time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), -1, 1)
	if err != nil {
		return nil, err
	}
	first, err := seekRecordPlanWorkday(ctx, calendar, time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), 1, 1)
	if err != nil {
		return nil, err
	}
	queue := make([]int, len(fixed))
	latest := make([]time.Time, len(fixed))
	for index, fixedDate := range fixed {
		queue[index] = index
		latest[index] = last
		if items[index/2].Fixed {
			latest[index] = fixedDate
		}
	}
	// Propagating upper bounds from every fixed row constrains earlier activities
	// even through a bypass edge into the forward segment.
	if err := solveRecordPlanEndpointConstraints(ctx, calendar, backward, items, latest, queue, -1); err != nil {
		return nil, err
	}
	locked := slices.Clone(items)
	earliest := make([]time.Time, len(latest))
	for index, upper := range latest {
		queue[index] = index
		item := &locked[index/2]
		if item.MilestonePhase == "before" {
			item.Fixed = true
		}
		earliest[index] = first
		if item.Fixed {
			earliest[index] = upper
		}
	}
	if err := solveRecordPlanEndpointConstraints(ctx, calendar, forward, locked, earliest, queue, 1); err != nil {
		return nil, err
	}
	return earliest, nil
}
