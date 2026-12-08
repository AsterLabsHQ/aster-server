package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

type RecordPlanSettings struct {
	Revision         int64                    `json:"-"`
	RevisionToken    PlanSettingsRevision     `json:"revision,omitempty"`
	NodeSchedules    []RecordPlanNodeSchedule `json:"nodeSchedules"`
	Milestones       []RecordPlanMilestone    `json:"milestones"`
	dateRules        *[]RecordPlanDateRule
	pendingDateRules *recordPlanPendingDateRuleProof
}

// RecordPlanSettingsView carries the visible schedule projection. Only a caller
// admitted to replace it receives the full administrative CAS.
type RecordPlanSettingsView struct {
	RecordPlanSettings
	FullRevision *PlanSettingsRevision `json:"revision,omitempty"`
}

func completePlanSettingsAuthorityRequired() error {
	return &Error{Status: 403, Code: "record_plan_settings_admin_required",
		Message: "需要租户管理员及当前项目的直接管理员权限才能替换完整计划设置"}
}

func (access recordAccess) canReplaceRecordPlanSettings(ctx context.Context) (bool, error) {
	if !access.admin || access.actor.IsApplication() {
		return false, nil
	}
	denied := completePlanSettingsAuthorityRequired()
	err := requireCompleteProjectTenantAdmin(ctx, access.tx, access.actor, false, denied)
	var failure *Error
	if errors.As(err, &failure) && failure.Code == "record_plan_settings_admin_required" {
		return false, nil
	}
	return err == nil, err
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

// PlanSettingsRevision is the complete administrator's settings version.
// It also fences changes to the same workflow key after a record re-pins.
type PlanSettingsRevision string

func (revision PlanSettingsRevision) Valid() bool {
	return WorkItemRevision(revision).Valid()
}

type recordPlanSettingsPin struct {
	configRevision           int64
	workflowKey, migrationID string
}

func (access recordAccess) loadRecordPlanSettingsPin(ctx context.Context, recordID string) (recordPlanSettingsPin, error) {
	var pin recordPlanSettingsPin
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(r.flow_config_revision,0), COALESCE(r.flow_key,''),
		COALESCE((SELECT migration.id FROM record_workflow_migrations migration
			WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(r.tenant_id,r.project_id,r.id)
			ORDER BY migration.record_revision DESC LIMIT 1),'')
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`,
		access.actor.TenantID, access.projectID, recordID).Scan(&pin.configRevision, &pin.workflowKey, &pin.migrationID)
	return pin, err
}

func (pin recordPlanSettingsPin) revision(access recordAccess, recordID string, revision int64) PlanSettingsRevision {
	material := fmt.Sprintf("record-plan-settings:v1:%q:%q:%q:%q:%d:%q:%q:%d",
		access.actor.TenantID, access.projectID, recordID, access.memberID(),
		pin.configRevision, pin.workflowKey, pin.migrationID, revision)
	digest := sha256.Sum256([]byte(material))
	return PlanSettingsRevision(hex.EncodeToString(digest[:]))
}

func staleRecordPlanSettings() error {
	return conflict("stale_record_plan_revision", "计划表已更新，请刷新后重试")
}

type UpdateRecordPlanInput struct {
	RecordRevision   WorkItemRevision     `json:"recordRevision"`
	SettingsRevision PlanSettingsRevision `json:"revision"`
	RecordPlanSettings
}

func (s *Store) UpdateRecordPlan(ctx context.Context, actor Principal, projectID, recordID string, input UpdateRecordPlanInput) (RecordPlanSettings, error) {
	ctx = s.withWorkItemWriter(s.withCrossSpaceHooks(ctx))
	if !input.RecordRevision.Valid() || !input.SettingsRevision.Valid() {
		return RecordPlanSettings{}, invalid("invalid_revision", "须提供有效的工作项和计划表修订号")
	}
	settings, err := normalizeRecordPlanSettings(input.RecordPlanSettings)
	if err != nil {
		return RecordPlanSettings{}, err
	}
	err = s.writeCompleteProject(ctx, actor, projectID, completePlanSettingsAuthorityRequired(), func(access recordAccess, _ int64) error {
		tx := access.tx
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		record, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
		if err != nil {
			return err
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
		settings.dateRules = current.dateRules
		if err := requireRecordPlanNodeEdits(ctx, access, record, current.NodeSchedules, settings.NodeSchedules); err != nil {
			return err
		}
		if err := access.requireWorkItemRevision(ctx, record.ID, input.RecordRevision); err != nil {
			return err
		}
		pin, err := access.loadRecordPlanSettingsPin(ctx, record.ID)
		if err != nil {
			return err
		}
		settings.Revision = current.Revision
		settings.RevisionToken = pin.revision(access, record.ID, settings.Revision)
		if input.SettingsRevision != settings.RevisionToken {
			return staleRecordPlanSettings()
		}
		if slices.EqualFunc(current.NodeSchedules, settings.NodeSchedules, func(a, b RecordPlanNodeSchedule) bool {
			return a.NodeID == b.NodeID && a.Schedule.equal(&b.Schedule)
		}) && slices.Equal(current.Milestones, settings.Milestones) {
			return nil
		}
		settings.Revision++
		settings.RevisionToken = pin.revision(access, record.ID, settings.Revision)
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
	return loadRecordPlanSettingsProjection(ctx, tx, tenantID, projectID, recordID, false)
}

func loadRecordPlanSettingsProjection(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	includePendingDateRules bool,
) (RecordPlanSettings, error) {
	var settings RecordPlanSettings
	var nodes, milestones, rules []byte
	var pendingSince sql.NullTime
	var pending recordPlanPendingDateRuleProof
	destinations := []any{&settings.Revision, &nodes, &milestones, &rules}
	pendingColumns, pendingJoins := "", ""
	if includePendingDateRules {
		pendingColumns = `, waiting.created_at, COALESCE(waiting.flow_config_revision,0), COALESCE(waiting.flow_key,''),
			COALESCE(waiting.binding_revision,0), r.flow_config_revision, r.flow_key, COALESCE(defaults.revision,0)`
		pendingJoins = `
	LEFT JOIN record_plan_pending_date_rules waiting
		ON (waiting.tenant_id,waiting.project_id,waiting.record_id)=(r.tenant_id,r.project_id,r.id)
	LEFT JOIN project_cross_project_date_rule_bindings defaults
		ON (defaults.tenant_id,defaults.project_id)=(waiting.tenant_id,waiting.project_id)`
		destinations = append(destinations, &pendingSince, &pending.InitialFlowRevision, &pending.InitialFlowKey,
			&pending.InitialBindingRevision, &pending.CurrentFlowRevision, &pending.CurrentFlowKey, &pending.CurrentBindingRevision)
	}
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(plan.revision, 0),
		CASE WHEN plan.flow_config_revision = r.flow_config_revision AND plan.flow_key = r.flow_key
			THEN plan.node_schedules ELSE '[]'::jsonb END,
		COALESCE(plan.milestones, '[]'::jsonb),
		CASE WHEN plan.flow_config_revision IS NOT DISTINCT FROM r.flow_config_revision
			AND plan.flow_key IS NOT DISTINCT FROM r.flow_key
			THEN plan.date_rules END`+pendingColumns+`
	FROM records r LEFT JOIN LATERAL (
		SELECT revision, flow_config_revision, flow_key, node_schedules, milestones, date_rules
		FROM record_plan_revisions
		WHERE tenant_id = r.tenant_id AND project_id = r.project_id AND record_id = r.id
		ORDER BY revision DESC LIMIT 1
	) plan ON true`+pendingJoins+`
	WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3`, tenantID, projectID, recordID).
		Scan(destinations...)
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
	if pendingSince.Valid {
		pending.Since = pendingSince.Time.UTC()
		settings.pendingDateRules = &pending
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
