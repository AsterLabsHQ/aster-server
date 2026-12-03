package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/google/uuid"
)

type ProjectAutomationTemplate struct {
	AutomationTemplate
	Rule                        *AutomationRule `json:"rule,omitempty"`
	ActivatedFromConfigRevision int64           `json:"activatedFromConfigRevision,omitempty"`
}

type ProjectAutomationTemplateCatalog struct {
	Items          []ProjectAutomationTemplate `json:"items"`
	ConfigRevision int64                       `json:"configRevision"`
}

type ProjectAutomationExecutor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type ActivateProjectAutomationTemplateInput struct {
	ExpectedConfigRevision int64  `json:"expectedConfigRevision"`
	InstallationID         string `json:"installationId"`
}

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

func (s *Store) ListProjectAutomationTemplates(ctx context.Context, actor Principal, projectID string) (ProjectAutomationTemplateCatalog, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectAutomationTemplateCatalog{}, err
	}
	defer tx.Rollback()
	revision, err := requireConfigAdmin(ctx, tx, actor, projectID, false)
	if err != nil {
		return ProjectAutomationTemplateCatalog{}, err
	}
	config, err := readConfig(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return ProjectAutomationTemplateCatalog{}, err
	}
	result := ProjectAutomationTemplateCatalog{ConfigRevision: revision, Items: make([]ProjectAutomationTemplate, 0, len(config.AutomationTemplates))}
	if len(config.AutomationTemplates) > 0 {
		bindings, err := queryRows(ctx, tx, scanProjectAutomationActivation, projectAutomationActivationQuery, actor.TenantID, projectID)
		if err != nil {
			return ProjectAutomationTemplateCatalog{}, err
		}
		byPreset := indexBy(bindings, func(binding projectAutomationActivation) string { return binding.PresetID })
		for _, preset := range config.AutomationTemplates {
			item := ProjectAutomationTemplate{AutomationTemplate: preset}
			if binding, ok := byPreset[preset.ID]; ok {
				item.Rule, item.ActivatedFromConfigRevision = &binding.Rule.AutomationRule, binding.ConfigRevision
			}
			result.Items = append(result.Items, item)
		}
	}
	return result, tx.Commit()
}

func (s *Store) ListProjectAutomationExecutors(ctx context.Context, actor Principal, projectID string) ([]ProjectAutomationExecutor, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireConfigAdmin(ctx, tx, actor, projectID, false); err != nil {
		return nil, err
	}
	executors, err := queryRows(ctx, tx, func(row scanner) (ProjectAutomationExecutor, error) {
		var item ProjectAutomationExecutor
		err := row.Scan(&item.ID, &item.Name)
		return item, err
	}, `SELECT i.id, (SELECT name FROM applications WHERE id = i.application_id) AS name`+automationGrantFrom+` ORDER BY name, i.id`,
		actor.TenantID, projectID, automationExecutorScopes)
	if err != nil {
		return nil, err
	}
	return executors, tx.Commit()
}

func (s *Store) ActivateProjectAutomationTemplate(ctx context.Context, actor Principal, projectID, presetID string, input ActivateProjectAutomationTemplateInput) (AutomationRule, error) {
	if input.ExpectedConfigRevision < 1 || !configIdentifier.MatchString(presetID) || !configIdentifier.MatchString(input.InstallationID) {
		return AutomationRule{}, invalid("invalid_automation_template_activation", "请选择有效的自动化模板、项目配置修订和执行应用")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AutomationRule{}, err
	}
	defer tx.Rollback()
	revision, err := authorizeAutomationRuleManagement(ctx, tx, actor, projectID)
	if err != nil {
		return AutomationRule{}, err
	}
	if revision != input.ExpectedConfigRevision {
		return AutomationRule{}, conflict("stale_config_revision", "项目配置已更新，请重新读取自动化模板")
	}
	config, err := readConfig(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return AutomationRule{}, err
	}
	index := slices.IndexFunc(config.AutomationTemplates, func(preset AutomationTemplate) bool { return preset.ID == presetID })
	if index < 0 {
		return AutomationRule{}, missing("automation_template_not_found", "当前项目配置中没有此自动化模板")
	}
	binding, err := scanProjectAutomationActivation(tx.QueryRowContext(ctx, projectAutomationActivationQuery+` AND b.preset_id = $3`,
		actor.TenantID, projectID, presetID))
	if err == nil {
		if binding.Rule.InstallationID != input.InstallationID {
			return AutomationRule{}, conflict("automation_template_already_activated", "此模板已有项目规则，请在规则配置中管理执行应用")
		}
		if _, err := readAutomationRuleGrant(ctx, tx, binding.Rule, true); err != nil {
			return AutomationRule{}, err
		}
		return binding.Rule.AutomationRule, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return AutomationRule{}, err
	}
	preset := config.AutomationTemplates[index]
	rule, err := saveAutomationRuleRevision(ctx, tx, actor, projectID, revision, uuid.NewString(), 0, AutomationRuleInput{
		Name: preset.Name, InstallationID: input.InstallationID, Enabled: true,
		Trigger: preset.Trigger, Conditions: preset.Conditions, Action: preset.Action,
	})
	if err != nil {
		return AutomationRule{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO automation_template_activations
		(tenant_id, project_id, preset_id, project_config_revision, rule_id, activated_rule_revision) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (tenant_id,project_id,preset_id) DO UPDATE SET project_config_revision=EXCLUDED.project_config_revision,
			rule_id=EXCLUDED.rule_id,activated_rule_revision=EXCLUDED.activated_rule_revision`,
		actor.TenantID, projectID, presetID, revision, rule.ID, rule.Revision); err != nil {
		return AutomationRule{}, err
	}
	if err := appendEvent(ctx, tx, actor, projectID, "automation.template_activated", eventResource{Type: "automation_rule", ID: rule.ID, Revision: rule.Revision},
		map[string]any{"presetId": presetID, "projectConfigRevision": revision, "installationId": rule.InstallationID}); err != nil {
		return AutomationRule{}, err
	}
	return rule, tx.Commit()
}
