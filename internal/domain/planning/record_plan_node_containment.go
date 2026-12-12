package planning

import (
	"context"
	"time"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/authzsql"
)

func loadRecordPlanNodeContainment(ctx context.Context, access planAccess, rootID, nodeID string) (*recordPlanNodeContainment, error) {
	result := recordPlanNodeContainment{NodeID: nodeID}
	tenantID := access.tenantID()
	if err := access.tx.QueryRowContext(ctx, `SELECT r.flow_key,r.flow_config_revision,`+workitemcontract.RecordWorkflowEpochForRecordSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenantID, access.projectID, rootID).
		Scan(&result.WorkflowID, &result.WorkflowRevision, &result.WorkflowEpoch); err != nil {
		return nil, err
	}
	qRows, qErr := access.tx.QueryContext(ctx, `SELECT task.id,task.revision,
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),
		COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),'')
		FROM records r JOIN record_node_task_bindings binding ON `+planningcontract.CurrentRecordTaskNodeScopeSQL+`
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=(binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id,binding.owner_node_id)=($1,$2,$3,$4)
		AND task.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)+`
		ORDER BY task.id`, tenantID, access.projectID, rootID, nodeID, access.memberID(), access.admin)
	tasks, err := scanRows(qRows, qErr, func(row scanner) (recordPlanNodeContainmentTask, error) {
		var task recordPlanNodeContainmentTask
		err := row.Scan(&task.ID, &task.Revision, &task.StartDate, &task.DueDate)
		return task, err
	})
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
		return nil, planningcontract.RecordNodeTaskNotFound()
	}
	if row.IsMilestone {
		return nil, invalid("invalid_record_milestone_schedule", "请在计划表编辑里程碑截止日")
	}
	item := newRecordPlanScheduleItem(row)
	item.Reason = "node_task_containment"
	start, due, _ := row.Schedule.Columns()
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
		if edge.To != item.RowID && target == "" {
			continue
		}
		if source == "" || target == "" {
			return conflict("record_plan_schedule_change_boundary_required", "固定的依赖活动须填写联动规则引用的日期")
		}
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
