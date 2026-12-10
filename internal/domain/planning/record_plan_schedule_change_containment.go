package planning

import (
	"context"
	"time"
)

type recordPlanChangeContainment struct {
	bounds     recordPlanChangeEndpointBounds
	items      []RecordPlanScheduleItem
	children   [][]int
	member     []bool
	references [][]string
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
	bounds := recordPlanChangeEndpointBounds{
		forward:  make([][]recordPlanEndpointConstraint, size*2),
		backward: make([][]recordPlanEndpointConstraint, size*2),
		earliest: make([]time.Time, size*2),
		latest:   make([]time.Time, size*2),
	}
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
		start, finish, _ := item.Current.Columns()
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
