package store

import (
	"context"
	"database/sql"
)

func validateRecordPlanMilestoneSchedules(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, entries []RecordPlanNodeSchedule) error {
	if len(entries) == 0 {
		return nil
	}
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return err
	}
	schedules := indexBy(entries, func(entry RecordPlanNodeSchedule) string { return entry.NodeID })
	for _, node := range flow.NodeFlow.Nodes {
		entry, found := schedules[node.ID]
		if !node.Milestone || !found {
			continue
		}
		if err := validateRecordMilestoneSchedule(&entry.Schedule); err != nil {
			return err
		}
		if err := validateRecordMilestoneDue(ctx, tx, tenantID, projectID, recordID, node.ID, entry.Schedule.DueDate); err != nil {
			return err
		}
	}
	return nil
}

func validateRecordMilestoneSchedule(schedule *Schedule) error {
	if schedule == nil {
		return nil
	}
	if schedule.StartDate != "" || schedule.DueDate == "" || !validScheduleDate(schedule.DueDate) || schedule.EstimateMinutes != nil {
		return invalid("invalid_record_milestone_schedule", "里程碑节点只可填写有效的截止日期")
	}
	return nil
}

func recordMilestoneDateConflict() error {
	return conflict("record_milestone_date_conflict", "里程碑截止日期与所属任务排期冲突")
}

func validateRecordMilestoneDue(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID, dueDate string) error {
	if dueDate == "" {
		return nil
	}
	var overdue bool
	// Validate even when the caller cannot read every bound task. The query
	// returns only whether any active task would fall outside the milestone.
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM records r
		JOIN record_node_task_bindings binding ON `+currentRecordTaskNodeScope+`
		JOIN records task ON (task.tenant_id,task.project_id,task.id)
			= (binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id,binding.owner_node_id)=($1,$2,$3,$4)
			AND task.archived_at IS NULL AND task.deleted_at IS NULL AND task.planned_due_date > $5::date
	)`, tenantID, projectID, recordID, nodeID, dueDate).Scan(&overdue)
	if err != nil {
		return err
	}
	if overdue {
		return recordMilestoneDateConflict()
	}
	return nil
}

func validateRecordMilestoneTaskDue(ctx context.Context, access recordAccess, task Record, dueDate string) error {
	if task.OwnerID == "" || dueDate == "" {
		return nil
	}
	return validateRecordMilestoneTaskDates(ctx, access, map[string]string{task.ID: dueDate})
}

func validateRecordMilestoneTaskDates(ctx context.Context, access recordAccess, dueByTaskID map[string]string) error {
	ids := make([]string, 0, len(dueByTaskID))
	dates := make([]string, 0, len(dueByTaskID))
	for id, due := range dueByTaskID {
		if due != "" {
			ids = append(ids, id)
			dates = append(dates, due)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var overdue bool
	// The newest plan takes precedence even if it belongs to an older flow
	// pin. A deadline from an earlier plan revision must not resurface.
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM unnest($3::uuid[], $4::text[]) proposed(task_id,due_date)
		JOIN record_node_task_bindings binding
			ON (binding.tenant_id,binding.project_id,binding.task_id)=($1,$2,proposed.task_id)
		JOIN records r ON `+currentRecordTaskNodeScope+`
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			= (r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		JOIN LATERAL (
			SELECT p.flow_config_revision,p.flow_key,p.node_schedules
			FROM record_plan_revisions p
			WHERE (p.tenant_id,p.project_id,p.record_id)=(r.tenant_id,r.project_id,r.id)
			ORDER BY p.revision DESC LIMIT 1
		) plan ON (plan.flow_config_revision,plan.flow_key)=(r.flow_config_revision,r.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(plan.node_schedules) AS item(schedule)
		WHERE item.schedule->>'nodeId'=binding.owner_node_id
			AND (flow.snapshot #> '{nodeFlow,nodes}') @> jsonb_build_array(
				jsonb_build_object('id',binding.owner_node_id,'milestone',true))
			AND NULLIF(item.schedule #>> '{schedule,dueDate}', '')::date < proposed.due_date::date
	)`, access.actor.TenantID, access.projectID, ids, dates).Scan(&overdue)
	if err != nil {
		return err
	}
	if overdue {
		return recordMilestoneDateConflict()
	}
	return nil
}
