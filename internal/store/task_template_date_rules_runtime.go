package store

import (
	"context"
	"encoding/json"
	"slices"
)

func taskTemplateScheduleRuleNodeIDs(rules []TaskTemplateScheduleRule) []string {
	var result []string
	for _, rule := range rules {
		for _, endpoint := range []TaskTemplateScheduleEndpoint{rule.Source, rule.Target} {
			if endpoint.NodeID != "" {
				result = append(result, endpoint.NodeID)
			}
		}
	}
	slices.Sort(result)
	return slices.Compact(result)
}

func insertTaskTemplateScheduleRules(ctx context.Context, access recordAccess, parent Record, template TaskTemplate, children []Record) error {
	if len(template.ScheduleRules) == 0 {
		return nil
	}
	tenantID, projectID, tx := access.actor.TenantID, access.projectID, access.tx
	items := make(map[string]string, len(children))
	for index, item := range template.Items {
		items[item.ID] = children[index].ID
	}
	resolve := func(endpoint TaskTemplateScheduleEndpoint) string {
		if endpoint.NodeID != "" {
			return parent.ID
		}
		return items[endpoint.TaskItemID]
	}
	type storedRule struct {
		SourceID   string `json:"source_id"`
		SourceNode string `json:"source_node"`
		SourceDate string `json:"source_date"`
		TargetID   string `json:"target_id"`
		TargetNode string `json:"target_node"`
		TargetDate string `json:"target_date"`
		Offset     int    `json:"offset_workdays"`
	}
	materialized := make([]storedRule, 0, len(template.ScheduleRules))
	for _, rule := range template.ScheduleRules {
		sourceID, targetID := resolve(rule.Source), resolve(rule.Target)
		if sourceID == "" || targetID == "" {
			return invalid("invalid_task_template_schedule_rule", "日期规则所引用的模板子任务不存在")
		}
		materialized = append(materialized, storedRule{
			SourceID: sourceID, SourceNode: rule.Source.NodeID, SourceDate: rule.SourceDate,
			TargetID: targetID, TargetNode: rule.Target.NodeID, TargetDate: rule.TargetDate, Offset: rule.OffsetWorkdays,
		})
	}
	raw, err := json.Marshal(materialized)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO record_plan_template_date_rules
		(tenant_id, project_id, parent_id, template_id, source_id, source_node_id, source_date,
		 target_id, target_node_id, target_date, offset_workdays, flow_key, flow_config_revision, workflow_epoch)
		SELECT r.tenant_id, r.project_id, r.id, $4, source.id, rule.source_node, rule.source_date,
		 target.id, rule.target_node, rule.target_date, rule.offset_workdays,
		 CASE WHEN rule.source_node <> '' OR rule.target_node <> '' THEN r.flow_key END,
		 CASE WHEN rule.source_node <> '' OR rule.target_node <> '' THEN r.flow_config_revision END,
		 CASE WHEN rule.source_node <> '' OR rule.target_node <> '' THEN `+recordWorkflowEpochForRecordSQL+` END
		FROM records r CROSS JOIN jsonb_to_recordset($5::jsonb) AS rule(source_id uuid, source_node text, source_date text,
		 target_id uuid, target_node text, target_date text, offset_workdays integer)
		JOIN records source ON (source.tenant_id, source.project_id, source.id) = (r.tenant_id, r.project_id, rule.source_id)
		JOIN records target ON (target.tenant_id, target.project_id, target.id) = (r.tenant_id, r.project_id, rule.target_id)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`, tenantID, projectID, parent.ID, template.ID, string(raw))
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != int64(len(materialized)) {
		return incompleteRecordPlanScheduleScope()
	}
	settings, err := loadRecordPlanSettings(ctx, tx, tenantID, projectID, parent.ID)
	if err != nil {
		return err
	}
	rows, flow, err := loadCompleteRecordPlanScheduleRows(ctx, access, parent, settings)
	if err != nil {
		return err
	}
	defaults, err := loadEffectiveRecordPlanDateRules(ctx, access, parent.ID, flow, nil)
	if err != nil {
		return err
	}
	if err := validateRecordPlanDateRuleGraph(ctx, access, parent.ID, rows, defaults); err != nil {
		return err
	}
	if settings.dateRules != nil && len(*settings.dateRules) > 0 {
		present := projectRecordPlanDateRules(rows, *settings.dateRules)
		if err := validateRecordPlanDateRuleGraph(ctx, access, parent.ID, rows, present); err != nil {
			return err
		}
	}
	settings.Revision++
	if err := insertRecordPlanRevision(ctx, tx, tenantID, projectID, parent, settings); err != nil {
		return err
	}
	return appendEvent(ctx, tx, access.actor, projectID, "work_item.plan_updated",
		eventResource{Type: "work_item_plan", ID: parent.ID, Revision: settings.Revision},
		map[string]any{"planRevision": settings.Revision, "recordRevision": parent.Revision})
}
