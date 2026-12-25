package automation

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/google/uuid"

	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type ProjectAutomationTemplate = automationmodel.ProjectAutomationTemplate

type projectAutomationActivation struct {
	PresetID       string
	ConfigRevision int64
	Rule           automationRuleRevision
}

const projectAutomationActivationQuery = `SELECT b.preset_id, b.project_config_revision, ` + automationRuleColumns + automationCurrentRuleFrom + `
	JOIN automation_template_activations b ON (b.tenant_id, b.project_id, b.rule_id) = (h.tenant_id, h.project_id, h.id)
	WHERE b.tenant_id = $1 AND b.project_id = $2`

func scanProjectAutomationActivation(row scanner) (projectAutomationActivation, error) {
	var binding projectAutomationActivation
	var err error
	binding.Rule, err = scanAutomationRuleWithPrefix(row, &binding.PresetID, &binding.ConfigRevision)
	return binding, err
}

func (s *Service) ListProjectAutomationTemplates(ctx context.Context, actor actor, projectID string) (automationbiz.ProjectAutomationTemplateCatalog, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return automationbiz.ProjectAutomationTemplateCatalog{}, err
	}
	defer tx.Rollback()
	revision, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, false)
	if err != nil {
		return automationbiz.ProjectAutomationTemplateCatalog{}, err
	}
	presets, err := s.collaborators.LoadProjectTemplates(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return automationbiz.ProjectAutomationTemplateCatalog{}, err
	}
	result := automationbiz.ProjectAutomationTemplateCatalog{ConfigRevision: revision, Items: make([]ProjectAutomationTemplate, 0, len(presets))}
	if len(presets) > 0 {
		rows, err := tx.QueryContext(ctx, projectAutomationActivationQuery, actor.TenantID, projectID)
		if err != nil {
			return automationbiz.ProjectAutomationTemplateCatalog{}, err
		}
		bindings, err := platformdb.ScanRows(rows, scanProjectAutomationActivation)
		if err != nil {
			return automationbiz.ProjectAutomationTemplateCatalog{}, err
		}
		byPreset := make(map[string]projectAutomationActivation, len(bindings))
		for _, binding := range bindings {
			byPreset[binding.PresetID] = binding
		}
		for _, preset := range presets {
			item := ProjectAutomationTemplate{AutomationTemplate: preset}
			if binding, ok := byPreset[preset.ID]; ok {
				item.Rule, item.ActivatedFromConfigRevision = &binding.Rule.AutomationRule, binding.ConfigRevision
			}
			result.Items = append(result.Items, item)
		}
	}
	return result, tx.Commit()
}

func (s *Service) ListProjectAutomationExecutors(ctx context.Context, actor actor, projectID string) ([]automationbiz.ProjectAutomationExecutor, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, false); err != nil {
		return nil, err
	}
	executors, err := s.collaborators.ListExecutors(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return nil, err
	}
	return executors, tx.Commit()
}

func (s *Service) ActivateProjectAutomationTemplate(ctx context.Context, actor actor, projectID, presetID string, input automationbiz.ActivateProjectAutomationTemplateInput) (automationbiz.AutomationRule, error) {
	if input.ExpectedConfigRevision < 1 || !automationmodel.ValidIdentifier(presetID) || !automationmodel.ValidIdentifier(input.InstallationID) {
		return automationbiz.AutomationRule{}, invalid("invalid_automation_template_activation", "请选择有效的自动化模板、项目配置修订和执行应用")
	}
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	revision, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, true)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	if revision != input.ExpectedConfigRevision {
		return automationbiz.AutomationRule{}, conflict("stale_config_revision", "项目配置已更新，请重新读取自动化模板")
	}
	presets, err := s.collaborators.LoadProjectTemplates(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	index := slices.IndexFunc(presets, func(preset AutomationTemplate) bool { return preset.ID == presetID })
	if index < 0 {
		return automationbiz.AutomationRule{}, missing("automation_template_not_found", "当前项目配置中没有此自动化模板")
	}
	binding, err := scanProjectAutomationActivation(tx.QueryRowContext(ctx, projectAutomationActivationQuery+` AND b.preset_id = $3`,
		actor.TenantID, projectID, presetID))
	if err == nil {
		if binding.Rule.InstallationID != input.InstallationID {
			return automationbiz.AutomationRule{}, conflict("automation_template_already_activated", "此模板已有项目规则，请在规则配置中管理执行应用")
		}
		if err := s.collaborators.LockExistingRuleGrant(ctx, tx, binding.Rule); err != nil {
			return automationbiz.AutomationRule{}, err
		}
		return binding.Rule.AutomationRule, transaction.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return automationbiz.AutomationRule{}, err
	}
	preset := presets[index]
	rule, err := s.saveAutomationRuleRevision(ctx, tx, actor, projectID, revision, uuid.NewString(), 0, automationbiz.AutomationRuleInput{
		Name: preset.Name, InstallationID: input.InstallationID, Enabled: true,
		Trigger: preset.Trigger, ConditionMatch: preset.EffectiveConditionMatch(), Conditions: preset.Conditions, Actions: preset.EffectiveActions(),
	})
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO automation_template_activations
		(tenant_id, project_id, preset_id, project_config_revision, rule_id, activated_rule_revision) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (tenant_id,project_id,preset_id) DO UPDATE SET project_config_revision=EXCLUDED.project_config_revision,
			rule_id=EXCLUDED.rule_id,activated_rule_revision=EXCLUDED.activated_rule_revision`,
		actor.TenantID, projectID, presetID, revision, rule.ID, rule.Revision); err != nil {
		return automationbiz.AutomationRule{}, err
	}
	if err := s.collaborators.AppendRuleEvent(ctx, tx, actor, projectID, "automation.template_activated", rule.ID, rule.Revision,
		map[string]any{"presetId": presetID, "projectConfigRevision": revision, "installationId": rule.InstallationID}); err != nil {
		return automationbiz.AutomationRule{}, err
	}
	return rule, transaction.Commit()
}
