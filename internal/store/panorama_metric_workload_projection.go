package store

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
)

type workloadScheduleDates struct {
	start, due string
}

type panoramaWorkloadTaskShares map[workloadScheduleDates]*int

func projectPanoramaNodeWorkload(ctx context.Context, access recordAccess, recordID string,
	candidate panoramaNodePersonalPlanCandidate, owners []string,
) (*Schedule, []Schedule, bool, error) {
	manual := candidate.mode.mode == NodeScheduleModePerPerson
	var own *Schedule
	if manual && candidate.owner {
		var err error
		own, err = loadPanoramaOwnNodeSchedule(ctx, access, recordID, candidate.node.ID)
		if err != nil {
			return nil, nil, false, err
		}
	}
	var inputs recordNodeDynamicInputs
	taskShares := make(panoramaWorkloadTaskShares)
	if !manual || candidate.taskPlan {
		caller := access.memberID()
		err := visitRecordNodePlanningTasks(ctx, access, recordID, candidate.node.ID, manual, func(schedule Schedule, assignees []string) error {
			assignees = sortedRecordNodeTaskAssignees(assignees)
			if !manual {
				if err := inputs.addTaskForAssignees(schedule, assignees); err != nil {
					return err
				}
			}
			if index, assigned := slices.BinarySearch(assignees, caller); assigned && nonemptyDynamicSchedule(schedule) != nil {
				return taskShares.add(panoramaNodeTaskShareSchedule(schedule, index, len(assignees)))
			}
			return nil
		})
		if err != nil {
			return nil, nil, false, err
		}
	}
	if !manual {
		var err error
		_, own, _, err = inputs.allocate(candidate.baseline, owners, access.memberID())
		if err != nil {
			return nil, nil, false, err
		}
	}
	schedule, components, err := composePanoramaNodeWorkload(own, taskShares)
	return schedule, components, own != nil, err
}

func panoramaNodeTaskShareSchedule(schedule Schedule, index, assigneeCount int) Schedule {
	if schedule.EstimateMinutes != nil {
		minutes := int(recordNodeTaskShare(int64(*schedule.EstimateMinutes), index, assigneeCount))
		schedule.EstimateMinutes = &minutes
	}
	return schedule
}

func (shares panoramaWorkloadTaskShares) add(schedule Schedule) error {
	dates := workloadScheduleDates{start: schedule.StartDate, due: schedule.DueDate}
	if schedule.EstimateMinutes == nil {
		if _, exists := shares[dates]; !exists {
			shares[dates] = nil
		}
		return nil
	}
	minutes := *schedule.EstimateMinutes
	if minutes < 0 {
		return errors.New("node workload estimates exceed the supported range")
	}
	if total := shares[dates]; total != nil {
		if minutes > math.MaxInt-*total {
			return errors.New("node workload estimates exceed the supported range")
		}
		*total += minutes
	} else {
		shares[dates] = &minutes
	}
	return nil
}

func composePanoramaNodeWorkload(own *Schedule, taskShares panoramaWorkloadTaskShares) (*Schedule, []Schedule, error) {
	if own == nil && len(taskShares) == 0 {
		return nil, nil, nil
	}
	var full Schedule
	var bounds workloadScheduleBounds
	var taskMinutes int
	// Keep split allocation enabled even when every visible plan has dates only.
	components := []Schedule{}
	for dates, minutes := range taskShares {
		bounds.add(dates.start, dates.due)
		components = append(components, Schedule{StartDate: dates.start, DueDate: dates.due, EstimateMinutes: minutes})
		if minutes == nil {
			continue
		}
		if *minutes > math.MaxInt-taskMinutes {
			return nil, nil, errors.New("node workload estimates exceed the supported range")
		}
		taskMinutes += *minutes
		full.EstimateMinutes = &taskMinutes
	}
	if own != nil {
		bounds.add(own.StartDate, own.DueDate)
		residual := *own
		if own.EstimateMinutes != nil {
			minutes := max(*own.EstimateMinutes-taskMinutes, 0)
			residual.EstimateMinutes = &minutes
			total := max(*own.EstimateMinutes, taskMinutes)
			full.EstimateMinutes = &total
		}
		components = append(components, residual)
	}
	if bounds.hasStart {
		full.StartDate = bounds.first
	}
	if bounds.hasDue {
		full.DueDate = bounds.last
	}
	return &full, components, nil
}

type workloadScheduleBounds struct {
	first, last      string
	hasStart, hasDue bool
}

func (bounds *workloadScheduleBounds) add(start, due string) {
	bounds.hasStart = bounds.hasStart || start != ""
	bounds.hasDue = bounds.hasDue || due != ""
	for _, date := range [...]string{start, due} {
		if date == "" {
			continue
		}
		if bounds.first == "" || date < bounds.first {
			bounds.first = date
		}
		bounds.last = max(bounds.last, date)
	}
}

func compareWorkloadSchedule(a, b Schedule) int {
	if dates := cmp.Or(cmp.Compare(a.StartDate, b.StartDate), cmp.Compare(a.DueDate, b.DueDate)); dates != 0 {
		return dates
	}
	if a.EstimateMinutes == nil {
		if b.EstimateMinutes == nil {
			return 0
		}
		return -1
	}
	if b.EstimateMinutes == nil {
		return 1
	}
	return cmp.Compare(*a.EstimateMinutes, *b.EstimateMinutes)
}
