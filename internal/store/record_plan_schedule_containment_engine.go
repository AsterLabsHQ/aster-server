package store

import (
	"context"
	"errors"
	"slices"
	"time"
)

type recordPlanEndpointConstraint struct {
	target int
	offset int
	child  bool
}

func planRecordScheduleWithContainment(ctx context.Context, calendar TenantWorkCalendar, rows []RecordPlanRow,
	edges []recordPlanScheduleEdge, input RecordPlanScheduleInput, pairs []recordPlanAutoContainmentPair) ([]RecordPlanScheduleItem, error) {
	ordinary, err := planNormalizedRecordSchedule(ctx, calendar, rows, edges, input)
	if len(pairs) == 0 || (err != nil && !canRetryRecordPlanContainment(err)) {
		return ordinary, err
	}
	if err != nil {
		return retryRecordPlanScheduleEnvelopes(ctx, calendar, rows, edges, input, pairs)
	}
	byID := indexBy(ordinary, func(item RecordPlanScheduleItem) string { return item.RowID })
	flexible := make(map[string]bool)
	for _, pair := range pairs {
		node, task := byID[pair.NodeRowID], byID[pair.TaskRowID]
		if node.Kind != "node" || task.Kind != "task" {
			return nil, incompleteRecordPlanScheduleScope()
		}
		if node.Schedule.StartDate > task.Schedule.StartDate || node.Schedule.DueDate < task.Schedule.DueDate {
			flexible[node.RowID] = true
		}
	}
	if len(flexible) == 0 {
		return ordinary, nil
	}
	items, err := planRecordScheduleEnvelopes(ctx, calendar, rows, edges, input, pairs, flexible)
	if canRetryRecordPlanContainment(err) {
		for _, pair := range pairs {
			if !flexible[pair.NodeRowID] && !byID[pair.NodeRowID].Fixed {
				return retryRecordPlanScheduleEnvelopes(ctx, calendar, rows, edges, input, pairs)
			}
		}
	}
	return items, err
}

func retryRecordPlanScheduleEnvelopes(ctx context.Context, calendar TenantWorkCalendar, rows []RecordPlanRow,
	edges []recordPlanScheduleEdge, input RecordPlanScheduleInput, pairs []recordPlanAutoContainmentPair) ([]RecordPlanScheduleItem, error) {
	// One group may need to relax another node to satisfy a dependent fixed
	// date. Each independent connected group keeps its ordinary-date preference.
	groups := partitionRecordPlanEnvelopes(rows, edges, input, pairs)
	if len(groups) < 2 {
		return planRecordScheduleEnvelopes(ctx, calendar, rows, edges, input, pairs, nil)
	}
	planned := make(map[string]RecordPlanScheduleItem, len(rows))
	for _, group := range groups {
		items, err := planRecordScheduleWithContainment(ctx, calendar, group.rows, group.edges, group.input, group.pairs)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			planned[item.RowID] = item
		}
	}
	items := make([]RecordPlanScheduleItem, len(rows))
	for index, row := range rows {
		items[index] = planned[row.ID]
	}
	return items, nil
}

func canRetryRecordPlanContainment(err error) bool {
	var domain *Error
	if !errors.As(err, &domain) {
		return false
	}
	return domain.Code == "record_plan_schedule_fixed_conflict" || domain.Code == "record_plan_schedule_cycle" || isRecordPlanScheduleOutOfRange(err)
}

type recordPlanEnvelopeGroup struct {
	rows  []RecordPlanRow
	edges []recordPlanScheduleEdge
	pairs []recordPlanAutoContainmentPair
	input RecordPlanScheduleInput
}

func partitionRecordPlanEnvelopes(rows []RecordPlanRow, edges []recordPlanScheduleEdge,
	input RecordPlanScheduleInput, pairs []recordPlanAutoContainmentPair) []*recordPlanEnvelopeGroup {
	positions := make(map[string]int, len(rows))
	parents := make([]int, len(rows))
	for index, row := range rows {
		positions[row.ID] = index
		parents[index] = index
	}
	root := func(index int) int {
		for parents[index] != index {
			parents[index] = parents[parents[index]]
			index = parents[index]
		}
		return index
	}
	join := func(from, to string) bool {
		x, fromFound := positions[from]
		y, toFound := positions[to]
		if !fromFound || !toFound {
			return false
		}
		parents[root(y)] = root(x)
		return true
	}
	for _, edge := range edges {
		if !join(edge.From, edge.To) {
			return nil
		}
	}
	for _, pair := range pairs {
		if !join(pair.NodeRowID, pair.TaskRowID) {
			return nil
		}
	}

	var groups []*recordPlanEnvelopeGroup
	byRoot := make([]*recordPlanEnvelopeGroup, len(rows))
	byID := make(map[string]*recordPlanEnvelopeGroup, len(rows))
	for index, row := range rows {
		leader := root(index)
		group := byRoot[leader]
		if group == nil {
			group = &recordPlanEnvelopeGroup{input: RecordPlanScheduleInput{Direction: input.Direction, AnchorDate: input.AnchorDate}}
			byRoot[leader] = group
			groups = append(groups, group)
		}
		byID[row.ID] = group
		group.rows = append(group.rows, row)
	}
	if len(groups) <= 1 {
		return nil
	}
	for _, edge := range edges {
		group := byID[edge.From]
		group.edges = append(group.edges, edge)
	}
	for _, pair := range pairs {
		group := byID[pair.NodeRowID]
		group.pairs = append(group.pairs, pair)
	}
	for _, duration := range input.Durations {
		group := byID[duration.RowID]
		if group == nil {
			return nil
		}
		group.input.Durations = append(group.input.Durations, duration)
	}
	for _, rowID := range input.FixedRowIDs {
		group := byID[rowID]
		if group == nil {
			return nil
		}
		group.input.FixedRowIDs = append(group.input.FixedRowIDs, rowID)
	}
	return groups
}

func planRecordScheduleEnvelopes(ctx context.Context, calendar TenantWorkCalendar, rows []RecordPlanRow,
	edges []recordPlanScheduleEdge, input RecordPlanScheduleInput, pairs []recordPlanAutoContainmentPair,
	flexible map[string]bool) ([]RecordPlanScheduleItem, error) {
	if len(rows) == 0 || len(rows) > maxRecordPlanScheduleRows {
		return nil, invalid("invalid_record_plan_schedule", "计划表须包含活动，且活动数量不能超出排期上限")
	}
	working := newWorkCalendarEvaluator(calendar)
	step := 1
	if input.Direction == "backward" {
		step = -1
	}
	anchor, _ := time.Parse(time.DateOnly, input.AnchorDate)
	anchor, err := seekRecordPlanWorkday(ctx, working, anchor, step, 1)
	if err != nil {
		return nil, err
	}
	graph, err := buildRecordPlanScheduleGraph(rows, edges, step)
	if err != nil {
		return nil, err
	}
	order := recordPlanScheduleOrder(graph)
	if len(order) != len(rows) {
		return nil, conflict("record_plan_schedule_cycle", "计划表依赖存在循环，无法重排")
	}
	items, fixedDates, err := prepareRecordPlanCalendarItems(ctx, working, rows, graph.positions, input)
	if err != nil {
		return nil, err
	}

	// Each row has separate start and finish endpoints. In forward planning each
	// edge is a lower bound; reversing an edge yields the backward upper bound.
	constraints := make([][]recordPlanEndpointConstraint, 2*len(rows))
	add := func(from, to, offset int, child bool) {
		constraints[from] = append(constraints[from], recordPlanEndpointConstraint{target: to, offset: offset, child: child})
	}
	addForward := func(from, to, offset int, child bool) {
		if step < 0 {
			from, to, offset = to, from, -offset
		}
		add(from, to, offset, child)
	}
	for from, neighbors := range graph.neighbors {
		for _, neighbor := range neighbors {
			add(recordPlanEndpointIndex(from, neighbor.sourceDate), recordPlanEndpointIndex(neighbor.index, neighbor.targetDate), neighbor.offset, false)
		}
	}
	children := make(map[int][]int)
	widening := make([]bool, len(rows))
	for _, pair := range pairs {
		node, nodeFound := graph.positions[pair.NodeRowID]
		task, taskFound := graph.positions[pair.TaskRowID]
		if !nodeFound || !taskFound || items[node].Kind != "node" || items[task].Kind != "task" {
			return nil, incompleteRecordPlanScheduleScope()
		}
		children[node] = append(children[node], task)
		widening[node] = !items[node].Fixed && (flexible == nil || flexible[items[node].RowID])
		addForward(node*2, task*2, 0, true)
		addForward(task*2+1, node*2+1, 0, true)
	}

	dates := make([]time.Time, len(constraints))
	queue := make([]int, 0, len(dates))
	for _, index := range order {
		start, finish := index*2, index*2+1
		item := items[index]
		if item.Fixed {
			fixed := fixedDates[index]
			if (step > 0 && fixed.start.Before(anchor)) || (step < 0 && fixed.finish.After(anchor)) {
				return nil, recordPlanScheduleFixedConflict()
			}
			dates[start], dates[finish] = fixed.start, fixed.finish
		} else {
			dates[start], dates[finish] = anchor, anchor
			// Tasks and independent nodes keep exact durations. An envelope node
			// can widen up to the regular range limit without shifting its start
			// solely to fit a late child finish (or vice versa when planning backward).
			maximum := item.Workdays
			if widening[index] {
				maximum = maxRecordPlanWorkdays
			}
			addForward(start, finish, item.Workdays-1, false)
			addForward(finish, start, 1-maximum, false)
		}
		if step < 0 {
			start, finish = finish, start
		}
		queue = append(queue, start, finish)
	}
	if err := solveRecordPlanEndpointConstraints(ctx, working, constraints, items, dates, queue, step); err != nil {
		return nil, err
	}
	limitSide := 1
	if step < 0 {
		limitSide = 0
	}
	withoutChildren, err := tightenRecordPlanEnvelopeDates(ctx, working, constraints, dates, widening, order, limitSide, step, anchor)
	if err != nil {
		return nil, err
	}
	for index := range items {
		item := &items[index]
		span := recordPlanDates{start: dates[index*2], finish: dates[index*2+1]}
		setRecordPlanScheduleDates(item, span)
		if !widening[index] {
			continue
		}
		workdays, err := countRecordPlanWorkdays(ctx, working, span.start, span.finish)
		if err != nil {
			return nil, err
		}
		if item.Changed && workdays > item.Workdays {
			limit, slack := index*2+limitSide, index*2+1-limitSide
			childSetsLimit := recordPlanDateRestricts(withoutChildren[limit], dates[limit], step)
			childSetsSlack := recordPlanDateRestricts(dates[slack], withoutChildren[slack], step)
			for _, child := range children[index] {
				if (childSetsLimit && dates[limit].Equal(dates[child*2+limitSide])) ||
					(childSetsSlack && dates[slack].Equal(dates[child*2+1-limitSide])) {
					item.RelatedRowIDs = append(item.RelatedRowIDs, items[child].RowID)
				}
			}
			if len(item.RelatedRowIDs) > 0 {
				slices.Sort(item.RelatedRowIDs)
				item.RelatedRowIDs = slices.Compact(item.RelatedRowIDs)
				item.Reason = "node_task_containment"
			}
		}
		item.Workdays = workdays
	}
	return items, nil
}

func recordPlanEndpointIndex(row int, date string) int {
	if date == "finish" {
		return row*2 + 1
	}
	return row * 2
}

func tightenRecordPlanEnvelopeDates(ctx context.Context, calendar workCalendarEvaluator, constraints [][]recordPlanEndpointConstraint,
	dates []time.Time, widening []bool, order []int, limitSide, step int, anchor time.Time) ([]time.Time, error) {
	withoutChildren := make([]time.Time, len(dates))
	// Keep the endpoint that advances with the selected direction fixed. Move
	// the other toward it as far as the duration and outgoing rules permit.
	// Tightening a target can loosen the bounds on its predecessors, so visit
	// the ordinary dependency order in reverse. Children themselves stay put.
	for _, row := range slices.Backward(order) {
		if !widening[row] {
			continue
		}
		limit, slack := row*2+limitSide, row*2+1-limitSide
		plain := dates[limit]
		withChildren := plain
		for _, edge := range constraints[slack] {
			bound := &plain
			if edge.child {
				bound = &withChildren
			}
			if err := boundRecordPlanEndpoint(ctx, calendar, bound, dates[edge.target], -edge.offset, -step); err != nil {
				return nil, err
			}
		}
		withoutChildren[slack] = plain
		if recordPlanDateRestricts(plain, withChildren, -step) {
			plain = withChildren
		}
		dates[slack] = plain
		withoutChildren[limit] = anchor
	}
	// Compute the other endpoint's bound from ordinary rules using the final
	// dates. A task that only ties an independent bound did not widen the node.
	for source, edges := range constraints {
		for _, edge := range edges {
			if edge.child || edge.target%2 != limitSide || !widening[edge.target/2] {
				continue
			}
			if err := boundRecordPlanEndpoint(ctx, calendar, &withoutChildren[edge.target], dates[source], edge.offset, step); err != nil {
				return nil, err
			}
		}
	}
	return withoutChildren, nil
}

func boundRecordPlanEndpoint(ctx context.Context, calendar workCalendarEvaluator, target *time.Time, source time.Time, offset, step int) error {
	// The dependency evaluator needs just one endpoint on either side here.
	bound := recordPlanDates{start: *target}
	err := boundRecordPlanNeighbor(ctx, calendar, &bound, recordPlanDates{start: source},
		recordPlanScheduleConstraint{sourceDate: "start", targetDate: "start", offset: offset}, step)
	*target = bound.start
	return err
}

func solveRecordPlanEndpointConstraints(ctx context.Context, calendar workCalendarEvaluator, constraints [][]recordPlanEndpointConstraint,
	items []RecordPlanScheduleItem, dates []time.Time, queue []int, step int) error {
	inQueue := make([]bool, len(queue))
	for index := range inQueue {
		inQueue[index] = true
	}
	depth := make([]int, len(dates))
	for head, pending := 0, len(queue); pending > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		from := queue[head]
		head = (head + 1) % len(queue)
		pending--
		inQueue[from] = false
		for _, edge := range constraints[from] {
			bound := dates[edge.target]
			err := boundRecordPlanEndpoint(ctx, calendar, &bound, dates[from], edge.offset, step)
			fixed := items[edge.target/2].Fixed
			if err != nil {
				if fixed && isRecordPlanScheduleOutOfRange(err) {
					return recordPlanScheduleFixedConflict()
				}
				return err
			}
			if dates[edge.target].Equal(bound) {
				continue
			}
			if fixed {
				return recordPlanScheduleFixedConflict()
			}
			// Only strict improvements are accepted. A walk whose length now
			// equals the endpoint count revisits a vertex with a stricter bound.
			// A zero-offset cycle, such as an exact one-day activity, is harmless.
			depth[edge.target] = depth[from] + 1
			if depth[edge.target] >= len(dates) {
				return conflict("record_plan_schedule_cycle", "节点和子任务的日期约束相互冲突，无法重排")
			}
			dates[edge.target] = bound
			if !inQueue[edge.target] {
				queue[(head+pending)%len(queue)] = edge.target
				pending++
				inQueue[edge.target] = true
			}
		}
	}
	return nil
}
