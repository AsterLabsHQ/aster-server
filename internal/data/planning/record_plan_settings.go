package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

func completePlanSettingsAuthorityRequired() error {
	return forbidden("record_plan_settings_admin_required", "需要租户管理员及当前项目的直接管理员权限才能替换完整计划设置")
}

func (access planAccess) canReplaceRecordPlanSettings(ctx context.Context) (bool, error) {
	if !access.admin || access.actor.IsApplication() {
		return false, nil
	}
	denied := completePlanSettingsAuthorityRequired()
	err := requireCompleteProjectTenantAdmin(ctx, access.tx, access.actor, false, denied)
	var failure *errs.Error
	if errors.As(err, &failure) && failure.Code == "record_plan_settings_admin_required" {
		return false, nil
	}
	return err == nil, err
}

type recordPlanSettingsPin struct {
	configRevision           int64
	workflowKey, migrationID string
}

func (access planAccess) loadRecordPlanSettingsPin(ctx context.Context, recordID string) (recordPlanSettingsPin, error) {
	var pin recordPlanSettingsPin
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(r.flow_config_revision,0), COALESCE(r.flow_key,''),
		COALESCE((SELECT migration.id FROM record_workflow_migrations migration
			WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(r.tenant_id,r.project_id,r.id)
			ORDER BY migration.record_revision DESC LIMIT 1),'')
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`,
		access.actor.TenantID(), access.projectID, recordID).Scan(&pin.configRevision, &pin.workflowKey, &pin.migrationID)
	return pin, err
}

func (pin recordPlanSettingsPin) revision(access planAccess, recordID string, revision int64) PlanSettingsRevision {
	material := fmt.Sprintf("record-plan-settings:v1:%q:%q:%q:%q:%d:%q:%q:%d",
		access.actor.TenantID(), access.projectID, recordID, access.memberID(),
		pin.configRevision, pin.workflowKey, pin.migrationID, revision)
	digest := sha256.Sum256([]byte(material))
	return PlanSettingsRevision(hex.EncodeToString(digest[:]))
}

func staleRecordPlanSettings() error {
	return conflict("stale_record_plan_revision", "计划表已更新，请刷新后重试")
}

func equalSchedule(a, b *planningbiz.Schedule) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.StartDate != b.StartDate || a.DueDate != b.DueDate {
		return false
	}
	return planningmodel.EqualRecordPlanDuration(a.EstimateMinutes, b.EstimateMinutes)
}

// UpdateRecordPlan replaces a work item's complete plan settings (node schedules and milestones).
func (s *Service) UpdateRecordPlan(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, input planningbiz.UpdateRecordPlanInput) (planningbiz.RecordPlanSettings, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	if !input.RecordRevision.Valid() || !input.SettingsRevision.Valid() {
		return planningbiz.RecordPlanSettings{}, planningbiz.Invalid("invalid_revision", "须提供有效的工作项和计划表修订号")
	}
	settings, err := planningmodel.NormalizeRecordPlanSettings(input.RecordPlanSettings)
	if err != nil {
		return planningbiz.RecordPlanSettings{}, err
	}
	err = s.writeCompleteProject(ctx, actor, projectID, completePlanSettingsAuthorityRequired(), func(access planAccess, _ int64) error {
		tx := access.tx
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		record, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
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
		current, err := loadRecordPlanSettings(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		settings.DateRules = current.DateRules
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
			return a.NodeID == b.NodeID && equalSchedule(&a.Schedule, &b.Schedule)
		}) && slices.Equal(current.Milestones, settings.Milestones) {
			return nil
		}
		settings.Revision++
		settings.RevisionToken = pin.revision(access, record.ID, settings.Revision)
		if err := insertRecordPlanRevision(ctx, access, record.ID, settings); err != nil {
			return err
		}
		return access.appendEvent(ctx, "work_item.plan_updated", "work_item_plan", recordID, settings.Revision,
			map[string]any{"planRevision": settings.Revision, "recordRevision": record.Revision})
	})
	if err != nil {
		return planningbiz.RecordPlanSettings{}, err
	}
	return settings, nil
}

func requireRecordPlanNodeEdits(ctx context.Context, access planAccess, record workitemmodel.Record, previous, next []RecordPlanNodeSchedule) error {
	if len(previous) == 0 && len(next) == 0 {
		return nil
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return err
	}
	flow, err := reader.RecordNodeFlowTx(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID)
	if err != nil {
		return err
	}
	if flow == nil || flow.NodeFlow == nil {
		if len(next) == 0 {
			return nil
		}
		return planningbiz.Invalid("invalid_record_plan_node", "请选择当前工作项流程中的节点")
	}
	definitions := indexBy(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	for _, entry := range next {
		if _, found := definitions[entry.NodeID]; !found {
			return planningbiz.Invalid("invalid_record_plan_node", "请选择当前工作项流程中的节点")
		}
	}
	previousByNode := indexBy(previous, func(entry RecordPlanNodeSchedule) string { return entry.NodeID })
	nextByNode := indexBy(next, func(entry RecordPlanNodeSchedule) string { return entry.NodeID })
	for _, node := range flow.NodeFlow.Nodes {
		if !node.Milestone {
			continue
		}
		before, after := previousByNode[node.ID].Schedule, nextByNode[node.ID].Schedule
		if !equalSchedule(&before, &after) {
			if err := validateRecordTaskOwnerNode(ctx, access, record, node.ID, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func loadRecordPlanSettings(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (planningbiz.RecordPlanSettings, error) {
	return loadRecordPlanSettingsProjection(ctx, tx, tenantID, projectID, recordID, false)
}

func loadRecordPlanSettingsProjection(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	includePendingDateRules bool,
) (planningbiz.RecordPlanSettings, error) {
	var settings planningbiz.RecordPlanSettings
	var nodes, milestones, rules []byte
	var pendingSince sql.NullTime
	var pending RecordPlanPendingDateRuleProof
	var err error
	if includePendingDateRules {
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(plan.revision, 0),
		CASE WHEN plan.flow_config_revision = r.flow_config_revision AND plan.flow_key = r.flow_key
			THEN plan.node_schedules ELSE '[]'::jsonb END,
		COALESCE(plan.milestones, '[]'::jsonb),
		CASE WHEN plan.flow_config_revision IS NOT DISTINCT FROM r.flow_config_revision
			AND plan.flow_key IS NOT DISTINCT FROM r.flow_key
			THEN plan.date_rules END, waiting.created_at, COALESCE(waiting.flow_config_revision,0), COALESCE(waiting.flow_key,''),
			COALESCE(waiting.binding_revision,0), r.flow_config_revision, r.flow_key, COALESCE(defaults.revision,0)
	FROM records r LEFT JOIN LATERAL (
		SELECT revision, flow_config_revision, flow_key, node_schedules, milestones, date_rules
		FROM record_plan_revisions
		WHERE tenant_id = r.tenant_id AND project_id = r.project_id AND record_id = r.id
		ORDER BY revision DESC LIMIT 1
	) plan ON true
	LEFT JOIN record_plan_pending_date_rules waiting
		ON (waiting.tenant_id,waiting.project_id,waiting.record_id)=(r.tenant_id,r.project_id,r.id)
	LEFT JOIN project_cross_project_date_rule_bindings defaults
		ON (defaults.tenant_id,defaults.project_id)=(waiting.tenant_id,waiting.project_id)
	WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3`, tenantID, projectID, recordID).
			Scan(&settings.Revision, &nodes, &milestones, &rules, &pendingSince, &pending.InitialFlowRevision, &pending.InitialFlowKey,
				&pending.InitialBindingRevision, &pending.CurrentFlowRevision, &pending.CurrentFlowKey, &pending.CurrentBindingRevision)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(plan.revision, 0),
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
	}
	if errors.Is(err, sql.ErrNoRows) {
		return planningbiz.RecordPlanSettings{}, invisibleRecord()
	}
	if err != nil {
		return planningbiz.RecordPlanSettings{}, err
	}
	if err := json.Unmarshal(nodes, &settings.NodeSchedules); err != nil {
		return planningbiz.RecordPlanSettings{}, err
	}
	if err := json.Unmarshal(milestones, &settings.Milestones); err != nil {
		return planningbiz.RecordPlanSettings{}, err
	}
	if len(rules) > 0 {
		if err := json.Unmarshal(rules, &settings.DateRules); err != nil {
			return planningbiz.RecordPlanSettings{}, err
		}
	}
	if pendingSince.Valid {
		pending.Since = pendingSince.Time.UTC()
		settings.PendingDateRules = &pending
	}
	return settings, nil
}

func insertRecordPlanRevision(ctx context.Context, access planAccess, recordID string, settings planningbiz.RecordPlanSettings) error {
	if err := validateRecordPlanMilestoneSchedules(ctx, access, recordID, settings.NodeSchedules); err != nil {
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
	if settings.DateRules != nil {
		raw, err := json.Marshal(*settings.DateRules)
		if err != nil {
			return err
		}
		rules = string(raw)
	}
	inserted, err := access.tx.ExecContext(ctx, `INSERT INTO record_plan_revisions
		(tenant_id, project_id, record_id, revision, record_revision, flow_config_revision, flow_key, node_schedules, milestones, date_rules)
	SELECT tenant_id, project_id, id, $4, revision, flow_config_revision, flow_key, $5, $6, $7
	FROM records WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
		access.tenantID(), access.projectID, recordID, settings.Revision, string(nodes), string(milestones), rules)
	if err != nil {
		return err
	}
	count, err := inserted.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	if access.automationDates == nil {
		return errors.New("automation plan node date writer not configured")
	}
	return access.automationDates.RefreshPlanNodeDatesTx(ctx, access.tx, access.tenantID(), access.projectID, recordID, settings.Revision)
}

func projectRecordPlanPlannedDurations(ctx context.Context, tx *sql.Tx, tenantID, projectID string, rows []planningbiz.RecordPlanRow) error {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.Kind == "task" || row.Kind == "node" {
			ids = append(ids, row.RecordID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_qRows, _qErr := tx.QueryContext(ctx, `SELECT d.record_id, d.node_id, d.workdays
		FROM record_plan_activity_durations d JOIN records r
		ON (r.tenant_id, r.project_id, r.id) = (d.tenant_id, d.project_id, d.record_id)
		WHERE (d.tenant_id, d.project_id) = ($1, $2) AND d.record_id = ANY($3::uuid[])
		AND (d.node_id = '' OR (d.flow_config_revision, d.flow_key, d.workflow_epoch) =
			(r.flow_config_revision, r.flow_key, `+planningtx.RecordWorkflowEpochForRecordSQL+`))`, tenantID, projectID, ids)
	values, err := scanRows(_qRows, _qErr, func(row scanner) (planningbiz.RecordPlanRow, error) {
		var id, node string
		var days int
		err := row.Scan(&id, &node, &days)
		return planningbiz.RecordPlanRow{ID: (planningmodel.PlanActivityEndpoint{RecordID: id, NodeID: node}).ID(), PlannedDurationWorkdays: &days}, err
	})
	if err != nil {
		return err
	}
	byID := indexBy(values, func(row planningbiz.RecordPlanRow) string { return row.ID })
	for i := range rows {
		rows[i].PlannedDurationWorkdays = byID[rows[i].ID].PlannedDurationWorkdays
	}
	return nil
}

func saveRecordPlanPlannedDuration(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, days *int) error {
	if days == nil {
		_, err := tx.ExecContext(ctx, `DELETE FROM record_plan_activity_durations d USING records r
			WHERE (r.tenant_id, r.project_id, r.id) = (d.tenant_id, d.project_id, d.record_id)
			AND (d.tenant_id, d.project_id, d.record_id, d.node_id) = ($1, $2, $3, $4)
			AND (d.node_id = '' OR (d.flow_config_revision, d.flow_key, d.workflow_epoch) =
				(r.flow_config_revision, r.flow_key, `+planningtx.RecordWorkflowEpochForRecordSQL+`))`,
			tenantID, projectID, recordID, nodeID)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO record_plan_activity_durations
		(tenant_id, project_id, record_id, node_id, flow_config_revision, flow_key, workflow_epoch, workdays)
		SELECT r.tenant_id, r.project_id, r.id, $4,
			CASE WHEN $4 = '' THEN 0 ELSE r.flow_config_revision END,
			CASE WHEN $4 = '' THEN '' ELSE r.flow_key END,
			CASE WHEN $4 = '' THEN 0 ELSE `+planningtx.RecordWorkflowEpochForRecordSQL+` END, $5
		FROM records r WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)
		ON CONFLICT (tenant_id, project_id, record_id, node_id, flow_config_revision, flow_key, workflow_epoch) DO UPDATE SET workdays = EXCLUDED.workdays`,
		tenantID, projectID, recordID, nodeID, *days)
	return err
}
