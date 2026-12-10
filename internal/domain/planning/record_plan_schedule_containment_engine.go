package planning

import (
	"context"
	"time"
)

type recordPlanEndpointConstraint struct {
	target int
	offset int
}

func recordPlanEndpointIndex(row int, date string) int {
	if date == "finish" {
		return row*2 + 1
	}
	return row * 2
}

func boundRecordPlanEndpoint(ctx context.Context, calendar workCalendarEvaluator, target *time.Time, source time.Time, offset, step int) error {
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
