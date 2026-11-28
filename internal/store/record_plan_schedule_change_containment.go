package store

import (
	"context"
	"errors"
	"slices"
	"time"
)

type recordPlanChangeContainmentScope struct {
	graph          recordPlanScheduleGraph
	order          []int
	affected       []bool
	affectedRowIDs map[string]bool
	relevantRowIDs []string
	pairs          []recordPlanAutoContainmentPair
}

// Membership extends directional reachability in both directions. Ordinary
// dependencies that enter this closure still use their outside endpoint as a
// fixed boundary, regardless of which of the two dates the rule references.
func selectRecordPlanChangeContainmentScope(rows []RecordPlanRow, edges []recordPlanScheduleEdge, originID string, step int,
	pairs []recordPlanAutoContainmentPair) (recordPlanChangeContainmentScope, error) {
	graph, err := buildRecordPlanScheduleGraph(rows, edges, step)
	if err != nil {
		return recordPlanChangeContainmentScope{}, err
	}
	origin, found := graph.positions[originID]
	if !found {
		return recordPlanChangeContainmentScope{}, invalid("invalid_record_plan_schedule", "请选择本次计划表中的任务或流程节点")
	}
	order := recordPlanScheduleOrder(graph)
	if len(order) != len(rows) {
		return recordPlanChangeContainmentScope{}, conflict("record_plan_schedule_cycle", "计划表依赖存在循环，无法重排")
	}
	memberships := make([][]int, len(rows))
	for _, pair := range pairs {
		node, nodeFound := graph.positions[pair.NodeRowID]
		task, taskFound := graph.positions[pair.TaskRowID]
		if !nodeFound || !taskFound || rows[node].Kind != "node" || rows[node].IsMilestone || rows[task].Kind != "task" {
			return recordPlanChangeContainmentScope{}, incompleteRecordPlanScheduleScope()
		}
		memberships[node] = append(memberships[node], task)
		memberships[task] = append(memberships[task], node)
	}
	affected := make([]bool, len(rows))
	affected[origin] = true
	queue := []int{origin}
	for head := 0; head < len(queue); head++ {
		index := queue[head]
		for _, next := range graph.neighbors[index] {
			if !affected[next.index] {
				affected[next.index] = true
				queue = append(queue, next.index)
			}
		}
		for _, member := range memberships[index] {
			if !affected[member] {
				affected[member] = true
				queue = append(queue, member)
			}
		}
	}
	scope := recordPlanChangeContainmentScope{graph: graph, order: order, affected: affected, affectedRowIDs: make(map[string]bool, len(queue))}
	for index, row := range rows {
		relevant := affected[index]
		if relevant {
			scope.affectedRowIDs[row.ID] = true
		} else {
			relevant = slices.ContainsFunc(graph.neighbors[index], func(next recordPlanScheduleNeighbor) bool { return affected[next.index] })
		}
		if relevant {
			scope.relevantRowIDs = append(scope.relevantRowIDs, row.ID)
		}
	}
	for _, pair := range pairs {
		if scope.affectedRowIDs[pair.NodeRowID] {
			scope.pairs = append(scope.pairs, pair)
		}
	}
	return scope, nil
}

func planRecordScheduleChangeWithContainment(ctx context.Context, calendar workCalendarEvaluator, rows []RecordPlanRow,
	edges []recordPlanScheduleEdge, change RecordPlanScheduleChange, step int,
	pairs []recordPlanAutoContainmentPair) ([]RecordPlanScheduleItem, error) {
	if len(pairs) == 0 {
		return planRecordScheduleChange(ctx, calendar, rows, edges, change, step)
	}
	if change.Schedule != nil {
		for _, row := range rows {
			if row.ID == change.RowID {
				start, finish, _ := row.Schedule.columns()
				if start == change.Schedule.StartDate && finish == change.Schedule.DueDate {
					return planRecordScheduleChange(ctx, calendar, rows, edges, change, step)
				}
				break
			}
		}
	}
	scope, err := selectRecordPlanChangeContainmentScope(rows, edges, change.RowID, step, pairs)
	if err != nil {
		return nil, err
	}
	if len(scope.pairs) == 0 {
		return planRecordScheduleChange(ctx, calendar, rows, edges, change, step)
	}
	originIndex := scope.graph.positions[change.RowID]
	origin, exact, err := prepareRecordPlanChange(ctx, calendar, rows[originIndex], change, step)
	if err != nil {
		return nil, err
	}
	if !recordPlanChangeMovesDates(origin) {
		return planRecordScheduleChange(ctx, calendar, rows, edges, change, step)
	}
	kept, err := keptRecordPlanChangeDates(calendar, rows, scope.graph, scope.affected, change.KeepRowIDs)
	if err != nil {
		return nil, err
	}
	plan, err := prepareRecordPlanChangeContainment(ctx, calendar, rows, scope, origin, exact, kept, step)
	if err != nil {
		return nil, err
	}
	if err := plan.bounds.solve(ctx, calendar, plan.items); err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Code == "record_plan_schedule_fixed_conflict" {
			if len(kept) > 0 {
				return nil, recordPlanChangeKeepConflict()
			}
			return nil, recordPlanChangeConflict()
		}
		return nil, err
	}
	return plan.schedule(ctx, calendar, rows, scope, exact, originIndex, step)
}

type recordPlanChangeContainment struct {
	bounds     recordPlanChangeEndpointBounds
	items      []RecordPlanScheduleItem
	children   [][]int
	member     []bool
	references [][]string
}

func prepareRecordPlanChangeContainment(ctx context.Context, calendar workCalendarEvaluator, rows []RecordPlanRow,
	scope recordPlanChangeContainmentScope, origin RecordPlanScheduleItem, exact recordPlanDates, kept map[int]recordPlanDates,
	step int) (recordPlanChangeContainment, error) {
	bounds, err := newRecordPlanChangeEndpointBounds(ctx, calendar, len(rows))
	if err != nil {
		return recordPlanChangeContainment{}, err
	}
	plan := recordPlanChangeContainment{bounds: bounds, items: make([]RecordPlanScheduleItem, len(rows)),
		children: make([][]int, len(rows)), member: make([]bool, len(rows)), references: make([][]string, len(rows))}
	for _, pair := range scope.pairs {
		node, task := scope.graph.positions[pair.NodeRowID], scope.graph.positions[pair.TaskRowID]
		plan.children[node] = append(plan.children[node], task)
		plan.member[task] = true
		plan.bounds.add(node*2, task*2, 0)
		plan.bounds.add(task*2+1, node*2+1, 0)
	}
	for index, row := range rows {
		if scope.affected[index] {
			item := newRecordPlanScheduleItem(row)
			item.Reason = "dependency"
			fixedDates, fixed := kept[index]
			if row.ID == origin.RowID {
				item, fixedDates, fixed = origin, exact, true
			}
			// The solver fixes the origin too, but the returned item stays editable.
			item.Fixed = fixed
			plan.items[index] = item
			start, finish := index*2, index*2+1
			if fixed {
				plan.bounds.fix(start, fixedDates.start)
				plan.bounds.fix(finish, fixedDates.finish)
			} else {
				if _, err := prepareRecordPlanCalendarItem(ctx, calendar, &plan.items[index]); err != nil {
					return recordPlanChangeContainment{}, err
				}
				workdays := plan.items[index].Workdays
				longest := workdays
				if len(plan.children[index]) > 0 {
					longest = maxRecordPlanWorkdays
				}
				plan.bounds.add(start, finish, workdays-1)
				plan.bounds.add(finish, start, 1-longest)
			}
		}
		for _, next := range scope.graph.neighbors[index] {
			if !scope.affected[next.index] {
				continue
			}
			source := recordPlanEndpointIndex(index, next.sourceDate)
			target := recordPlanEndpointIndex(next.index, next.targetDate)
			if scope.affected[index] {
				plan.references[next.index] = append(plan.references[next.index], row.ID)
			} else {
				boundary, ok := parseRecordPlanWorkingDate(calendar, recordPlanScheduleRowBoundaryDate(row, next.sourceDate))
				if !ok {
					return recordPlanChangeContainment{}, conflict("record_plan_schedule_change_boundary_required", "范围外的依赖活动须填写规则引用的工作日日期，才能调整本项排期")
				}
				if rows[next.index].ID == origin.RowID {
					requested := exact.start
					if next.targetDate == "finish" {
						requested = exact.finish
					}
					bound := requested
					err := boundRecordPlanEndpoint(ctx, calendar, &bound, boundary, next.offset, step)
					if isRecordPlanScheduleOutOfRange(err) || !requested.Equal(bound) {
						return recordPlanChangeContainment{}, recordPlanChangeConflict()
					}
					if err != nil {
						return recordPlanChangeContainment{}, err
					}
				}
				plan.bounds.fix(source, boundary)
				plan.items[index].Fixed = true
			}
			if step < 0 {
				plan.bounds.add(target, source, -next.offset)
			} else {
				plan.bounds.add(source, target, next.offset)
			}
		}
	}
	return plan, nil
}

type recordPlanChangeEndpointBounds struct {
	forward  [][]recordPlanEndpointConstraint
	backward [][]recordPlanEndpointConstraint
	earliest []time.Time
	latest   []time.Time
}

func newRecordPlanChangeEndpointBounds(ctx context.Context, calendar workCalendarEvaluator, size int) (recordPlanChangeEndpointBounds, error) {
	first, err := seekRecordPlanWorkday(ctx, calendar, time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), 1, 1)
	if err != nil {
		return recordPlanChangeEndpointBounds{}, err
	}
	last, err := seekRecordPlanWorkday(ctx, calendar, time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), -1, 1)
	if err != nil {
		return recordPlanChangeEndpointBounds{}, err
	}
	bounds := recordPlanChangeEndpointBounds{forward: make([][]recordPlanEndpointConstraint, size*2), backward: make([][]recordPlanEndpointConstraint, size*2),
		earliest: make([]time.Time, size*2), latest: make([]time.Time, size*2)}
	for endpoint := range bounds.earliest {
		bounds.earliest[endpoint], bounds.latest[endpoint] = first, last
	}
	return bounds, nil
}

func (bounds recordPlanChangeEndpointBounds) add(source, target, offset int) {
	bounds.forward[source] = append(bounds.forward[source], recordPlanEndpointConstraint{target: target, offset: offset})
	bounds.backward[target] = append(bounds.backward[target], recordPlanEndpointConstraint{target: source, offset: -offset})
}

func (bounds recordPlanChangeEndpointBounds) fix(endpoint int, date time.Time) {
	bounds.earliest[endpoint], bounds.latest[endpoint] = date, date
}

func (bounds recordPlanChangeEndpointBounds) solve(ctx context.Context, calendar workCalendarEvaluator, items []RecordPlanScheduleItem) error {
	queue := make([]int, len(bounds.earliest))
	for endpoint := range queue {
		queue[endpoint] = endpoint
	}
	if err := solveRecordPlanEndpointConstraints(ctx, calendar, bounds.forward, items, bounds.earliest, queue, 1); err != nil {
		return err
	}
	for endpoint := range queue {
		queue[endpoint] = endpoint
	}
	return solveRecordPlanEndpointConstraints(ctx, calendar, bounds.backward, items, bounds.latest, queue, -1)
}

// The two solved bounds delimit feasible choices for any one endpoint.
// A chosen value narrows both bounds and is propagated before choosing another.
func (bounds recordPlanChangeEndpointBounds) prefer(ctx context.Context, calendar workCalendarEvaluator, endpoint int, day time.Time) error {
	day = clampRecordPlanChangeDate(day, bounds.earliest[endpoint], bounds.latest[endpoint])
	if err := propagateRecordPlanChangePreference(ctx, calendar, bounds.forward, bounds.earliest, endpoint, day, 1); err != nil {
		return err
	}
	return propagateRecordPlanChangePreference(ctx, calendar, bounds.backward, bounds.latest, endpoint, day, -1)
}

func clampRecordPlanChangeDate(day, first, last time.Time) time.Time {
	if day.Before(first) {
		return first
	}
	if day.After(last) {
		return last
	}
	return day
}

func propagateRecordPlanChangePreference(ctx context.Context, calendar workCalendarEvaluator, constraints [][]recordPlanEndpointConstraint,
	dates []time.Time, endpoint int, day time.Time, step int) error {
	if dates[endpoint].Equal(day) {
		return nil
	}
	dates[endpoint] = day
	queue := []int{endpoint}
	for head := 0; head < len(queue); head++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, edge := range constraints[queue[head]] {
			current := dates[edge.target]
			if err := boundRecordPlanEndpoint(ctx, calendar, &dates[edge.target], dates[queue[head]], edge.offset, step); err != nil {
				return err
			}
			if !current.Equal(dates[edge.target]) {
				queue = append(queue, edge.target)
			}
		}
	}
	return nil
}

func (plan recordPlanChangeContainment) schedule(ctx context.Context, calendar workCalendarEvaluator, rows []RecordPlanRow,
	scope recordPlanChangeContainmentScope, origin recordPlanDates, originIndex, step int) ([]RecordPlanScheduleItem, error) {
	anchor := origin.start
	if step < 0 {
		anchor = origin.finish
	}
	// Preserve a member's saved dates before choosing its parent's preferred
	// extent if no ordinary affected dependency changes that member.
	for _, index := range scope.order {
		item := &plan.items[index]
		if !plan.member[index] || item.Fixed || len(plan.references[index]) > 0 {
			continue
		}
		start, finish, _ := item.Current.columns()
		if _, ok := parseRecordPlanWorkingDate(calendar, start); !ok {
			continue
		}
		if _, ok := parseRecordPlanWorkingDate(calendar, finish); !ok {
			continue
		}
		if err := plan.choose(ctx, calendar, index, anchor, step, true); err != nil {
			return nil, err
		}
	}
	ordinary := make([]bool, len(rows))
	ordinary[originIndex] = true
	recalculate := make([]bool, len(rows))
	for _, index := range scope.order {
		if !scope.affected[index] {
			continue
		}
		if !plan.items[index].Fixed {
			preserveDate := plan.member[index] || (!ordinary[index] && !recalculate[index])
			if err := plan.choose(ctx, calendar, index, anchor, step, preserveDate); err != nil {
				return nil, err
			}
		}
		// An ordinary chain from the origin retains single-change behavior.
		// An extra branch reached through membership starts moving when the
		// source date used by one of its ordinary dependencies actually moves.
		for _, next := range scope.graph.neighbors[index] {
			ordinary[next.index] = ordinary[next.index] || ordinary[index]
			endpoint := recordPlanEndpointIndex(index, next.sourceDate)
			saved := recordPlanScheduleRowBoundaryDate(rows[index], next.sourceDate)
			recalculate[next.index] = recalculate[next.index] || plan.bounds.earliest[endpoint].Format(time.DateOnly) != saved
		}
	}
	result := make([]RecordPlanScheduleItem, 0, len(scope.affectedRowIDs))
	requested := plan.items[originIndex]
	requested.Fixed = false
	result = append(result, requested)
	for _, index := range scope.order {
		if !scope.affected[index] || index == originIndex {
			continue
		}
		item := plan.items[index]
		dates := recordPlanDates{start: plan.bounds.earliest[index*2], finish: plan.bounds.earliest[index*2+1]}
		setRecordPlanScheduleDates(&item, dates)
		item.RelatedRowIDs = plan.references[index]
		if len(plan.children[index]) > 0 && !item.Fixed {
			if err := plan.describeParent(ctx, calendar, index, dates, &item); err != nil {
				return nil, err
			}
		}
		slices.Sort(item.RelatedRowIDs)
		item.RelatedRowIDs = slices.Compact(item.RelatedRowIDs)
		result = append(result, item)
	}
	return result, nil
}

func (plan recordPlanChangeContainment) choose(ctx context.Context, calendar workCalendarEvaluator, index int, anchor time.Time,
	step int, preserveDate bool) error {
	primary, secondary := index*2, index*2+1
	directional := plan.bounds.earliest
	if step < 0 {
		primary, secondary = secondary, primary
		directional = plan.bounds.latest
	}
	current := plan.items[index].Current
	saved := directionalRecordPlanDate(current, step)
	otherSaved := directionalRecordPlanDate(current, -step)
	if len(plan.children[index]) > 0 {
		preferred, ok := parseRecordPlanWorkingDate(calendar, saved)
		other, otherOK := parseRecordPlanWorkingDate(calendar, otherSaved)
		if !ok {
			// Use the constraining child-side bound before choosing the
			// earliest/latest possible spare date of an unscheduled parent.
			if !otherOK {
				other = directional[secondary]
				if recordPlanDateRestricts(other, anchor, step) {
					other = anchor
				}
			}
			if err := plan.bounds.prefer(ctx, calendar, secondary, other); err != nil {
				return err
			}
			dates := plan.bounds.latest
			if step < 0 {
				dates = plan.bounds.earliest
			}
			return plan.bounds.prefer(ctx, calendar, primary, dates[primary])
		}
		if err := plan.bounds.prefer(ctx, calendar, primary, preferred); err != nil {
			return err
		}
		if !otherOK {
			other = directional[secondary]
		}
		return plan.bounds.prefer(ctx, calendar, secondary, other)
	}
	preferred := directional[primary]
	if preserveDate {
		if existing, ok := parseRecordPlanWorkingDate(calendar, saved); ok {
			preferred = existing
		} else if existing, ok := parseRecordPlanWorkingDate(calendar, otherSaved); ok {
			return plan.bounds.prefer(ctx, calendar, secondary, existing)
		} else if len(plan.references[index]) == 0 {
			preferred = anchor
		}
	}
	return plan.bounds.prefer(ctx, calendar, primary, preferred)
}

func (plan recordPlanChangeContainment) describeParent(ctx context.Context, calendar workCalendarEvaluator, index int, dates recordPlanDates,
	item *RecordPlanScheduleItem) error {
	workdays, err := countRecordPlanWorkdays(ctx, calendar, dates.start, dates.finish)
	if err != nil {
		return err
	}
	if item.Changed && workdays > item.Workdays {
		start, finish, _ := item.Current.columns()
		for _, child := range plan.children[index] {
			earlier := (start == "" || item.Schedule.StartDate < start) && dates.start.Equal(plan.bounds.earliest[child*2])
			later := (finish == "" || item.Schedule.DueDate > finish) && dates.finish.Equal(plan.bounds.earliest[child*2+1])
			if earlier || later {
				item.Reason = "node_task_containment"
				item.RelatedRowIDs = append(item.RelatedRowIDs, plan.items[child].RowID)
			}
		}
	}
	item.Workdays = workdays
	return nil
}
