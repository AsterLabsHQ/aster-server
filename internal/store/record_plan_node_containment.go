package store

import (
	"context"
	"time"
)

type recordPlanNodeContainment struct {
	NodeID           string                          `json:"nodeId"`
	WorkflowID       string                          `json:"workflowId"`
	WorkflowRevision int64                           `json:"workflowRevision"`
	WorkflowEpoch    int64                           `json:"workflowEpoch"`
	Tasks            []recordPlanNodeContainmentTask `json:"tasks"`
}

type recordPlanNodeContainmentTask struct {
	ID        string `json:"id"`
	Revision  int64  `json:"revision"`
	StartDate string `json:"startDate,omitempty"`
	DueDate   string `json:"dueDate,omitempty"`
}

func loadRecordPlanNodeContainment(ctx context.Context, access recordAccess, rootID, nodeID string) (*recordPlanNodeContainment, error) {
	result := recordPlanNodeContainment{NodeID: nodeID}
	tenantID := access.actor.TenantID
	if err := access.tx.QueryRowContext(ctx, `SELECT r.flow_key,r.flow_config_revision,`+recordWorkflowEpochForRecordSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenantID, access.projectID, rootID).
		Scan(&result.WorkflowID, &result.WorkflowRevision, &result.WorkflowEpoch); err != nil {
		return nil, err
	}
	// The complete tree has already been checked and locked for writes. Use the
	// active task binding for this workflow visit, independently of dependency edges.
	tasks, err := queryRows(ctx, access.tx, func(row scanner) (recordPlanNodeContainmentTask, error) {
		var task recordPlanNodeContainmentTask
		err := row.Scan(&task.ID, &task.Revision, &task.StartDate, &task.DueDate)
		return task, err
	}, `SELECT task.id,task.revision,
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),
		COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),'') `+visibleRecordNodeTasksSQL()+`
		ORDER BY task.id`, tenantID, access.projectID, rootID, nodeID, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	result.Tasks = tasks
	return &result, nil
}

func planRecordNodeContainment(ctx context.Context, calendar TenantWorkCalendar, rows map[string]RecordPlanRow, edges []recordPlanScheduleEdge,
	rowID string, tasks []recordPlanNodeContainmentTask) ([]RecordPlanScheduleItem, error) {
	row, found := rows[rowID]
	if !found || row.Kind != "node" {
		return nil, recordNodeTaskNotFound()
	}
	if row.IsMilestone {
		return nil, invalid("invalid_record_milestone_schedule", "请在计划表编辑里程碑截止日")
	}
	item := newRecordPlanScheduleItem(row)
	item.Reason = "node_task_containment"
	start, due, _ := row.Schedule.columns()
	item.Schedule.StartDate, item.Schedule.DueDate = start, due
	for _, task := range tasks {
		if task.StartDate != "" && (item.Schedule.StartDate == "" || task.StartDate < item.Schedule.StartDate) {
			item.Schedule.StartDate = task.StartDate
		}
		item.Schedule.DueDate = max(item.Schedule.DueDate, task.DueDate)
	}
	if item.Schedule.DueDate != "" && item.Schedule.StartDate > item.Schedule.DueDate {
		return nil, recordPlanScheduleFixedConflict()
	}
	working := newWorkCalendarEvaluator(calendar)
	item.Changed = item.Schedule.StartDate != start || item.Schedule.DueDate != due
	if item.Changed {
		if err := validateRecordPlanNodeContainmentEdges(ctx, working, rows, edges, item); err != nil {
			return nil, err
		}
	}
	if item.Schedule.StartDate != "" && item.Schedule.DueDate != "" {
		first, _ := time.Parse(time.DateOnly, item.Schedule.StartDate)
		last, _ := time.Parse(time.DateOnly, item.Schedule.DueDate)
		count, err := countRecordPlanWorkdays(ctx, working, first, last)
		if err != nil {
			return nil, err
		}
		if count <= maxRecordPlanWorkdays {
			item.Workdays = count
		}
	}
	return []RecordPlanScheduleItem{item}, nil
}

func validateRecordPlanNodeContainmentEdges(ctx context.Context, calendar workCalendarEvaluator, rows map[string]RecordPlanRow,
	edges []recordPlanScheduleEdge, item RecordPlanScheduleItem) error {
	for _, edge := range edges {
		if edge.From != item.RowID && edge.To != item.RowID {
			continue
		}
		constraint, valid := edge.constraint()
		if !valid {
			return recordPlanScheduleFixedConflict()
		}
		source := recordPlanScheduleRowBoundaryDate(rows[edge.From], constraint.sourceDate)
		target := recordPlanScheduleRowBoundaryDate(rows[edge.To], constraint.targetDate)
		currentSource, currentTarget := source, target
		if edge.From == item.RowID {
			source = recordPlanScheduleBoundaryDate(&item.Schedule, constraint.sourceDate)
		}
		if edge.To == item.RowID {
			target = recordPlanScheduleBoundaryDate(&item.Schedule, constraint.targetDate)
		}
		if source == currentSource && target == currentTarget {
			continue
		}
		// An unscheduled successor has no fixed date that this edit could violate.
		if edge.To != item.RowID && target == "" {
			continue
		}
		if source == "" || target == "" {
			return conflict("record_plan_schedule_change_boundary_required", "固定的依赖活动须填写联动规则引用的日期")
		}
		// Exact dates remain as stored. Workday offsets still use the same rules
		// as forward planning, with the counterpart treated as a fixed date.
		from, _ := time.Parse(time.DateOnly, source)
		to, _ := time.Parse(time.DateOnly, target)
		sentinel := time.Date(0, time.December, 31, 0, 0, 0, 0, time.UTC)
		bounds := recordPlanDates{start: sentinel, finish: sentinel}
		if err := boundRecordPlanNeighbor(ctx, calendar, &bounds, recordPlanDates{start: from, finish: from}, constraint, 1); err != nil {
			if isRecordPlanScheduleOutOfRange(err) {
				return recordPlanScheduleFixedConflict()
			}
			return err
		}
		if !(recordPlanDates{start: to, finish: to}).satisfies(bounds, 1) {
			return recordPlanScheduleFixedConflict()
		}
	}
	return nil
}
