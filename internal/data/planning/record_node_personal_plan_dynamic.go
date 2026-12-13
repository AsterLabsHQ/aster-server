package planning

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

// NodePersonalPlanCollaborators loads work-item authority before reading plan-owned schedules.
func NodePersonalPlanCollaborators(authorize planningtx.PersonalPlanAuthorizer) planningtx.PersonalPlanCollaborators {
	return planningtx.PersonalPlanCollaborators{
		LoadContext: func(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, recordID, nodeID string, write bool) (planningmodel.PersonalPlanContext, error) {
			scope, err := authorize(ctx, tx, actor, projectID, recordID, nodeID, write)
			if err != nil {
				return planningmodel.PersonalPlanContext{}, err
			}
			return planningmodel.PersonalPlanContext{
				ConfiguredMode:   scope.ConfiguredMode,
				RecordRevision:   scope.RecordRevision,
				WorkItemRevision: scope.WorkItemRevision,
				Owners:           scope.Owners,
				IsOwner:          scope.IsOwner,
				CanChangeMode:    scope.CanChangeMode,
				LoadNodeBaseline: func(ctx context.Context) (*planningbiz.Schedule, error) {
					settings, err := loadRecordPlanSettings(ctx, tx, actor.TenantID(), projectID, recordID)
					if err != nil {
						return nil, err
					}
					for i := range settings.NodeSchedules {
						if settings.NodeSchedules[i].NodeID == nodeID {
							return &settings.NodeSchedules[i].Schedule, nil
						}
					}
					return nil, nil
				},
				ProjectDynamic: func(ctx context.Context, baseline *planningbiz.Schedule, owners []string) (*planningbiz.Schedule, *planningbiz.Schedule, planningmodel.RecordNodeDynamicPlan, error) {
					inputs, err := loadRecordNodeDynamicInputs(ctx, tx, actor, projectID, recordID, nodeID, scope.ProjectAdmin)
					if err != nil {
						return nil, nil, planningmodel.RecordNodeDynamicPlan{}, err
					}
					return inputs.allocate(baseline, owners, actorMemberID(actor))
				},
			}, nil
		},
	}
}

func loadRecordNodeDynamicInputs(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, recordID, nodeID string, projectAdmin bool) (recordNodeDynamicInputs, error) {
	query := `SELECT
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),
		COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),''),task.estimate_minutes,
		COALESCE((SELECT jsonb_agg(a.member_id ORDER BY a.member_id COLLATE "C")
			FROM record_assignees a
			JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(a.tenant_id,a.project_id,a.member_id)
			JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(a.tenant_id,a.member_id)
			WHERE (a.tenant_id,a.project_id,a.record_id)=(task.tenant_id,task.project_id,task.id)
			AND tm.disabled_at IS NULL), '[]'::jsonb)
		FROM records r
		JOIN record_node_task_bindings binding ON ` + planningtx.CurrentRecordTaskNodeScopeSQL + `
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=(binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id,binding.owner_node_id)=($1,$2,$3,$4)
			AND ` + authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)
	rows, err := tx.QueryContext(ctx, query, actor.TenantID(), projectID, recordID, nodeID, actorMemberID(actor), projectAdmin)
	if err != nil {
		return recordNodeDynamicInputs{}, err
	}
	defer rows.Close()
	var inputs recordNodeDynamicInputs
	for rows.Next() {
		var schedule planningbiz.Schedule
		var assignees []byte
		if err := rows.Scan(&schedule.StartDate, &schedule.DueDate, &schedule.EstimateMinutes, &assignees); err != nil {
			return recordNodeDynamicInputs{}, err
		}
		var memberIDs []string
		if err := json.Unmarshal(assignees, &memberIDs); err != nil {
			return recordNodeDynamicInputs{}, err
		}
		if err := inputs.addTask(schedule, memberIDs); err != nil {
			return recordNodeDynamicInputs{}, err
		}
	}
	return inputs, rows.Err()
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

func (inputs *recordNodeDynamicInputs) addTask(schedule planningbiz.Schedule, memberIDs []string) error {
	return inputs.addTaskForAssignees(schedule, sortedRecordNodeTaskAssignees(memberIDs))
}

func (inputs *recordNodeDynamicInputs) addTaskForAssignees(schedule planningbiz.Schedule, memberIDs []string) error {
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

func (inputs recordNodeDynamicInputs) allocate(baseline *planningbiz.Schedule, owners []string, callerID string) (*planningbiz.Schedule, *planningbiz.Schedule, planningmodel.RecordNodeDynamicPlan, error) {
	result := planningmodel.RecordNodeDynamicPlan{VisibleTaskCount: inputs.visibleTaskCount, TaskEstimateMinutes: inputs.taskMinutes}
	var summary planningbiz.Schedule
	if baseline != nil {
		summary.StartDate, summary.DueDate = baseline.StartDate, baseline.DueDate
		if baseline.EstimateMinutes != nil {
			minutes := int64(*baseline.EstimateMinutes)
			if minutes < 0 {
				return nil, nil, planningmodel.RecordNodeDynamicPlan{}, errors.New("dynamic node baseline estimate must be nonnegative")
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
		return nil, nil, planningmodel.RecordNodeDynamicPlan{}, errors.New("dynamic node estimate cannot be represented in a schedule")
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

	var own planningbiz.Schedule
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

func nonemptyDynamicSchedule(schedule planningbiz.Schedule) *planningbiz.Schedule {
	if schedule.StartDate == "" && schedule.DueDate == "" && schedule.EstimateMinutes == nil {
		return nil
	}
	return &schedule
}
