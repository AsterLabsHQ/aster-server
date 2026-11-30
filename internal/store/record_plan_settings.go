package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type RecordPlanSettings struct {
	Revision      int64                    `json:"revision"`
	NodeSchedules []RecordPlanNodeSchedule `json:"nodeSchedules"`
	Milestones    []RecordPlanMilestone    `json:"milestones"`
	dateRules     *[]RecordPlanDateRule
}

type RecordPlanNodeSchedule struct {
	NodeID   string   `json:"nodeId"`
	Schedule Schedule `json:"schedule"`
}

type RecordPlanMilestone struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Date  string `json:"date"`
}

type UpdateRecordPlanInput struct {
	RecordRevision int64 `json:"recordRevision"`
	RecordPlanSettings
}

func (s *Store) UpdateRecordPlan(ctx context.Context, actor Principal, projectID, recordID string, input UpdateRecordPlanInput) (RecordPlanSettings, error) {
	if input.RecordRevision < 1 || input.Revision < 0 {
		return RecordPlanSettings{}, invalid("invalid_revision", "须提供有效的工作项和计划表修订号")
	}
	settings, err := normalizeRecordPlanSettings(input.RecordPlanSettings)
	if err != nil {
		return RecordPlanSettings{}, err
	}
	err = s.writeProjectWithTenantGuard(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, true, func(tx *sql.Tx, _ int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		record, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
		if err != nil {
			return err
		}
		if record.Revision != input.RecordRevision {
			return conflict("stale_revision", "工作项已更新，请刷新后重试")
		}
		action, err := access.loadRecordActionAccess(ctx, recordID)
		if err != nil {
			return err
		}
		if err := action.require(ctx, access, record, action.policy.Update, true); err != nil {
			return err
		}
		if err := requirePinnedRecordPlanLivePublication(ctx, access, record); err != nil {
			return err
		}
		current, err := loadRecordPlanSettings(ctx, tx, actor.TenantID, projectID, recordID)
		if err != nil {
			return err
		}
		if current.Revision != settings.Revision {
			return conflict("stale_record_plan_revision", "计划表已更新，请刷新后重试")
		}
		settings.dateRules = current.dateRules
		if err := requireRecordPlanNodeEdits(ctx, access, record, current.NodeSchedules, settings.NodeSchedules); err != nil {
			return err
		}
		if slices.EqualFunc(current.NodeSchedules, settings.NodeSchedules, func(a, b RecordPlanNodeSchedule) bool {
			return a.NodeID == b.NodeID && a.Schedule.equal(&b.Schedule)
		}) && slices.Equal(current.Milestones, settings.Milestones) {
			return nil
		}
		settings.Revision++
		if err := insertRecordPlanRevision(ctx, tx, actor.TenantID, projectID, record, settings); err != nil {
			return err
		}
		return appendEvent(ctx, tx, actor, projectID, "work_item.plan_updated",
			eventResource{Type: "work_item_plan", ID: recordID, Revision: settings.Revision},
			map[string]any{"planRevision": settings.Revision, "recordRevision": record.Revision})
	})
	if err != nil {
		return RecordPlanSettings{}, err
	}
	return settings, nil
}

func normalizeRecordPlanSettings(input RecordPlanSettings) (RecordPlanSettings, error) {
	if len(input.NodeSchedules) > 50 || len(input.Milestones) > 100 {
		return RecordPlanSettings{}, invalid("invalid_record_plan", "计划表最多支持 50 项节点排期和 100 个里程碑")
	}
	input.NodeSchedules = append([]RecordPlanNodeSchedule{}, input.NodeSchedules...)
	input.Milestones = append([]RecordPlanMilestone{}, input.Milestones...)
	slices.SortFunc(input.NodeSchedules, func(a, b RecordPlanNodeSchedule) int { return cmp.Compare(a.NodeID, b.NodeID) })
	for i, node := range input.NodeSchedules {
		if !configIdentifier.MatchString(node.NodeID) || (i > 0 && input.NodeSchedules[i-1].NodeID == node.NodeID) {
			return RecordPlanSettings{}, invalid("invalid_record_plan_node", "每个有效流程节点只能设置一项排期")
		}
		schedule, err := normalizeSchedule(&node.Schedule)
		if err != nil {
			return RecordPlanSettings{}, err
		}
		if schedule == nil {
			return RecordPlanSettings{}, invalid("invalid_record_plan_node", "节点排期须填写日期或预计工时")
		}
	}
	milestoneIDs := make(map[string]struct{}, len(input.Milestones))
	for i := range input.Milestones {
		milestone := &input.Milestones[i]
		_, duplicate := milestoneIDs[milestone.ID]
		if !configIdentifier.MatchString(milestone.ID) || duplicate || milestone.Date == "" || !validScheduleDate(milestone.Date) {
			return RecordPlanSettings{}, invalid("invalid_record_plan_milestone", "里程碑须有唯一有效的标识和计划日期")
		}
		title, err := normalizeTitle(milestone.Title)
		if err != nil {
			return RecordPlanSettings{}, err
		}
		milestone.Title = title
		milestoneIDs[milestone.ID] = struct{}{}
	}
	return input, nil
}

func requireRecordPlanNodeEdits(ctx context.Context, access recordAccess, record Record, previous, next []RecordPlanNodeSchedule) error {
	if len(previous) == 0 && len(next) == 0 {
		return nil
	}
	flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
	if err != nil {
		return err
	}
	if flow == nil || flow.NodeFlow == nil {
		if len(next) == 0 {
			return nil
		}
		return invalid("invalid_record_plan_node", "请选择当前工作项流程中的节点")
	}
	definitions := indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	for _, entry := range next {
		if _, found := definitions[entry.NodeID]; !found {
			return invalid("invalid_record_plan_node", "请选择当前工作项流程中的节点")
		}
	}
	previousByNode := indexBy(previous, func(entry RecordPlanNodeSchedule) string { return entry.NodeID })
	nextByNode := indexBy(next, func(entry RecordPlanNodeSchedule) string { return entry.NodeID })
	for _, node := range flow.NodeFlow.Nodes {
		if !node.Milestone {
			continue
		}
		before, after := previousByNode[node.ID].Schedule, nextByNode[node.ID].Schedule
		if !before.equal(&after) {
			if err := validateRecordTaskOwnerNode(ctx, access, record, node.ID, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// This projection follows the current pin. A plan revision from another flow
// keeps its milestones. Node schedules and rules from the earlier pin remain in history.
func loadRecordPlanSettings(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (RecordPlanSettings, error) {
	var settings RecordPlanSettings
	var nodes, milestones, rules []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(plan.revision, 0),
		CASE WHEN plan.flow_config_revision = r.flow_config_revision AND plan.flow_key = r.flow_key
			THEN plan.node_schedules ELSE '[]'::jsonb END,
		COALESCE(plan.milestones, '[]'::jsonb),
		CASE WHEN plan.flow_config_revision IS NOT DISTINCT FROM r.flow_config_revision
			AND plan.flow_key IS NOT DISTINCT FROM r.flow_key
			THEN plan.date_rules END
	FROM records r LEFT JOIN LATERAL (
		SELECT revision, flow_config_revision, flow_key, node_schedules, milestones, date_rules
		FROM record_plan_revisions
		WHERE tenant_id = r.tenant_id AND project_id = r.project_id AND record_id = r.id
		ORDER BY revision DESC LIMIT 1
	) plan ON true
	WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3`, tenantID, projectID, recordID).
		Scan(&settings.Revision, &nodes, &milestones, &rules)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordPlanSettings{}, missing("record_not_found", "工作项不存在或无法访问")
	}
	if err != nil {
		return RecordPlanSettings{}, err
	}
	if err := json.Unmarshal(nodes, &settings.NodeSchedules); err != nil {
		return RecordPlanSettings{}, err
	}
	if err := json.Unmarshal(milestones, &settings.Milestones); err != nil {
		return RecordPlanSettings{}, err
	}
	if len(rules) > 0 {
		if err := json.Unmarshal(rules, &settings.dateRules); err != nil {
			return RecordPlanSettings{}, err
		}
	}
	return settings, nil
}

func insertRecordPlanRevision(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record, settings RecordPlanSettings) error {
	if err := validateRecordPlanMilestoneSchedules(ctx, tx, tenantID, projectID, record.ID, settings.NodeSchedules); err != nil {
		return err
	}
	nodes, err := json.Marshal(settings.NodeSchedules)
	if err != nil {
		return err
	}
	milestones, err := json.Marshal(settings.Milestones)
	if err != nil {
		return err
	}
	var rules any
	if settings.dateRules != nil {
		raw, err := json.Marshal(*settings.dateRules)
		if err != nil {
			return err
		}
		rules = string(raw)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO record_plan_revisions
		(tenant_id, project_id, record_id, revision, record_revision, flow_config_revision, flow_key, node_schedules, milestones, date_rules)
	SELECT tenant_id, project_id, id, $4, revision, flow_config_revision, flow_key, $5, $6, $7
	FROM records WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
		tenantID, projectID, record.ID, settings.Revision, string(nodes), string(milestones), rules)
	return err
}
