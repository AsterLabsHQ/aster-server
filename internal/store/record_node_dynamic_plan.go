package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
)

type RecordNodeDynamicPlan struct {
	BaselineEstimateMinutes      *int64 `json:"baselineEstimateMinutes,omitempty"`
	VisibleTaskCount             int    `json:"visibleTaskCount"`
	ParticipantCount             int    `json:"participantCount"`
	TaskEstimateMinutes          int64  `json:"taskEstimateMinutes"`
	AllocatedEstimateMinutes     int64  `json:"allocatedEstimateMinutes"`
	UnallocatedEstimateMinutes   int64  `json:"unallocatedEstimateMinutes"`
	OverAllocatedEstimateMinutes int64  `json:"overAllocatedEstimateMinutes"`
}

type recordNodeDynamicContribution struct {
	startDate   string
	dueDate     string
	minutes     int64
	hasEstimate bool
}

type recordNodeDynamicInputs struct {
	visibleTaskCount  int
	taskMinutes       int64
	unassignedMinutes int64
	hasTaskEstimate   bool
	byMember          map[string]recordNodeDynamicContribution
}

func projectRecordNodeDynamicPlan(ctx context.Context, access recordAccess, recordID, nodeID string, baseline *Schedule,
	owners []string) (*Schedule, *Schedule, RecordNodeDynamicPlan, error) {
	var inputs recordNodeDynamicInputs
	if err := visitRecordNodePlanningTasks(ctx, access, recordID, nodeID, false, inputs.addTask); err != nil {
		return nil, nil, RecordNodeDynamicPlan{}, err
	}
	return inputs.allocate(baseline, owners, access.memberID())
}

func visitRecordNodePlanningTasks(ctx context.Context, access recordAccess, recordID, nodeID string, onlyCallerTasks bool,
	visit func(Schedule, []string) error,
) error {
	query := `SELECT
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),
		COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),''),task.estimate_minutes,
		COALESCE((SELECT jsonb_agg(a.member_id ORDER BY a.member_id COLLATE "C")
			FROM record_assignees a
			JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(a.tenant_id,a.project_id,a.member_id)
			JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(a.tenant_id,a.member_id)
			WHERE (a.tenant_id,a.project_id,a.record_id)=(task.tenant_id,task.project_id,task.id)
			AND tm.disabled_at IS NULL), '[]'::jsonb) ` + visibleRecordNodeTasksSQL()
	if onlyCallerTasks {
		query += ` AND EXISTS (SELECT 1 FROM record_assignees caller
			WHERE (caller.tenant_id,caller.project_id,caller.record_id,caller.member_id)=(task.tenant_id,task.project_id,task.id,$5))`
	}
	rows, err := access.tx.QueryContext(ctx, query,
		access.actor.TenantID, access.projectID, recordID, nodeID, access.memberID(), access.admin)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var schedule Schedule
		var assignees []byte
		if err := rows.Scan(&schedule.StartDate, &schedule.DueDate, &schedule.EstimateMinutes, &assignees); err != nil {
			return err
		}
		var memberIDs []string
		if err := json.Unmarshal(assignees, &memberIDs); err != nil {
			return err
		}
		if err := visit(schedule, memberIDs); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (inputs *recordNodeDynamicInputs) addTask(schedule Schedule, memberIDs []string) error {
	return inputs.addTaskForAssignees(schedule, sortedRecordNodeTaskAssignees(memberIDs))
}

func (inputs *recordNodeDynamicInputs) addTaskForAssignees(schedule Schedule, memberIDs []string) error {
	inputs.visibleTaskCount++
	var minutes int64
	if schedule.EstimateMinutes != nil {
		minutes = int64(*schedule.EstimateMinutes)
		if minutes < 0 || minutes > math.MaxInt64-inputs.taskMinutes {
			return errors.New("dynamic node task estimates exceed the supported range")
		}
		inputs.hasTaskEstimate = true
		inputs.taskMinutes += minutes
	}
	if len(memberIDs) == 0 {
		inputs.unassignedMinutes += minutes
		return nil
	}
	// The task's effort is counted once even when it has multiple assignees.
	if inputs.byMember == nil {
		inputs.byMember = make(map[string]recordNodeDynamicContribution)
	}
	for i, id := range memberIDs {
		entry := inputs.byMember[id]
		if schedule.StartDate != "" && (entry.startDate == "" || schedule.StartDate < entry.startDate) {
			entry.startDate = schedule.StartDate
		}
		entry.dueDate = max(entry.dueDate, schedule.DueDate)
		entry.minutes += recordNodeTaskShare(minutes, i, len(memberIDs))
		entry.hasEstimate = entry.hasEstimate || schedule.EstimateMinutes != nil
		inputs.byMember[id] = entry
	}
	return nil
}

func sortedRecordNodeTaskAssignees(memberIDs []string) []string {
	sorted := slices.Clone(memberIDs)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

func recordNodeTaskShare(minutes int64, index, count int) int64 {
	share := minutes / int64(count)
	if int64(index) < minutes%int64(count) {
		share++
	}
	return share
}

func (inputs recordNodeDynamicInputs) allocate(baseline *Schedule, owners []string, callerID string) (*Schedule, *Schedule, RecordNodeDynamicPlan, error) {
	result := RecordNodeDynamicPlan{VisibleTaskCount: inputs.visibleTaskCount, TaskEstimateMinutes: inputs.taskMinutes}
	var summary Schedule
	if baseline != nil {
		summary.StartDate, summary.DueDate = baseline.StartDate, baseline.DueDate
		if baseline.EstimateMinutes != nil {
			minutes := int64(*baseline.EstimateMinutes)
			if minutes < 0 {
				return nil, nil, RecordNodeDynamicPlan{}, errors.New("dynamic node baseline estimate must be nonnegative")
			}
			result.BaselineEstimateMinutes = &minutes
		}
	}
	total := inputs.taskMinutes
	if result.BaselineEstimateMinutes != nil {
		total = max(total, *result.BaselineEstimateMinutes)
		result.OverAllocatedEstimateMinutes = total - *result.BaselineEstimateMinutes
	}
	if total > int64(math.MaxInt) {
		return nil, nil, RecordNodeDynamicPlan{}, errors.New("dynamic node estimate cannot be represented in a schedule")
	}
	if result.BaselineEstimateMinutes != nil || inputs.hasTaskEstimate {
		minutes := int(total)
		summary.EstimateMinutes = &minutes
	}

	ownerIDs := slices.Clone(owners)
	slices.Sort(ownerIDs)
	ownerIDs = slices.Compact(ownerIDs)
	remaining := total - inputs.unassignedMinutes
	for id, contribution := range inputs.byMember {
		if _, owner := slices.BinarySearch(ownerIDs, id); !owner {
			result.ParticipantCount++
			remaining -= contribution.minutes
		}
	}
	result.UnallocatedEstimateMinutes = inputs.unassignedMinutes
	if len(ownerIDs) == 0 {
		result.UnallocatedEstimateMinutes += remaining
	}
	result.AllocatedEstimateMinutes = total - result.UnallocatedEstimateMinutes

	var own Schedule
	if entry, participant := inputs.byMember[callerID]; callerID != "" && participant {
		own.StartDate, own.DueDate = entry.startDate, entry.dueDate
		// Independent partial task dates can yield an inverted range.
		if own.DueDate != "" && own.StartDate > own.DueDate {
			own.StartDate, own.DueDate = own.DueDate, own.StartDate
		}
		if entry.hasEstimate {
			minutes := int(entry.minutes)
			own.EstimateMinutes = &minutes
		}
	}
	if _, owner := slices.BinarySearch(ownerIDs, callerID); callerID != "" && owner {
		own.StartDate, own.DueDate = summary.StartDate, summary.DueDate
		if result.BaselineEstimateMinutes != nil || inputs.byMember[callerID].hasEstimate {
			minutes := int(allocateRecordNodeDynamicOwner(remaining, ownerIDs, inputs.byMember, callerID))
			own.EstimateMinutes = &minutes
		}
	}
	return nonemptyDynamicSchedule(summary), nonemptyDynamicSchedule(own), result, nil
}

func allocateRecordNodeDynamicOwner(minutes int64, ownerIDs []string, contributions map[string]recordNodeDynamicContribution, callerID string) int64 {
	fixed, shared, remaining := splitRecordNodeDynamicOwnerPool(minutes, ownerIDs, contributions)
	if slices.Contains(fixed, callerID) {
		return contributions[callerID].minutes
	}
	index, _ := slices.BinarySearch(shared, callerID)
	return recordNodeTaskShare(remaining, index, len(shared))
}

func splitRecordNodeDynamicOwnerPool(minutes int64, ownerIDs []string, contributions map[string]recordNodeDynamicContribution) ([]string, []string, int64) {
	// Remove each owner whose task effort exceeds the current mean. The rest
	// share the remaining minutes, with integer remainders ordered by member ID.
	byFloor := slices.Clone(ownerIDs)
	slices.SortStableFunc(byFloor, func(a, b string) int {
		return cmp.Compare(contributions[b].minutes, contributions[a].minutes)
	})
	fixed := 0
	for fixed < len(byFloor) {
		floor := contributions[byFloor[fixed]].minutes
		if floor <= minutes/int64(len(byFloor)-fixed) {
			break
		}
		minutes -= floor
		fixed++
	}
	shared := byFloor[fixed:]
	slices.Sort(shared)
	return byFloor[:fixed], shared, minutes
}

func nonemptyDynamicSchedule(schedule Schedule) *Schedule {
	if schedule.StartDate == "" && schedule.DueDate == "" && schedule.EstimateMinutes == nil {
		return nil
	}
	return &schedule
}
