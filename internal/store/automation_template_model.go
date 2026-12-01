package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// AutomationTemplate is a portable rule definition. A project binds its own execution identity.
type AutomationTemplate struct {
	ID         string                `json:"id"`
	Name       string                `json:"name"`
	Trigger    AutomationTrigger     `json:"trigger"`
	Conditions []AutomationCondition `json:"conditions"`
	Action     AutomationAction      `json:"action"`
}

const maxAutomationTemplates = 80

func normalizeAutomationTemplates(templates []AutomationTemplate) error {
	if len(templates) > maxAutomationTemplates {
		return invalid("invalid_automation_template", "配置最多可包含 80 条自动化规则预设")
	}
	seen := make(map[string]bool, len(templates))
	for i := range templates {
		if err := normalizeAutomationTemplate(&templates[i], seen); err != nil {
			return err
		}
	}
	return nil
}

func normalizeAutomationTemplate(preset *AutomationTemplate, seen map[string]bool) error {
	preset.Name = strings.TrimSpace(preset.Name)
	if !configIdentifier.MatchString(preset.ID) || !configText(preset.Name, 120) || seen[preset.ID] {
		return invalid("invalid_automation_template", "自动化规则预设须填写有效的唯一标识与名称")
	}
	seen[preset.ID] = true
	if preset.Conditions == nil {
		preset.Conditions = []AutomationCondition{}
	}
	if preset.Action.Kind == automationSendChannelMessage {
		return invalid("invalid_automation_template", "外部通知渠道归属空间，须在项目规则中选择")
	}
	if preset.Action.Kind == automationSendMetricDigest {
		return invalid("invalid_automation_template", "度量摘要引用已保存图表和发送目标，须在项目规则中配置")
	}
	preset.Action.normalize()
	if err := validateAutomationTriggerShape(preset.Trigger, preset.Conditions, preset.Action); err != nil {
		return automationTemplateError(preset.ID, err)
	}
	preset.Trigger.normalizeSelectors()
	return nil
}

func validateAutomationTemplates(templates []AutomationTemplate, types []Type, definition *ProjectDefinition) error {
	if err := normalizeAutomationTemplates(templates); err != nil || len(templates) == 0 {
		return err
	}
	kinds := indexBy(types, func(kind Type) string { return kind.ID })
	for _, preset := range templates {
		if err := validateAutomationReferences(kinds, definition, preset.Trigger, preset.Conditions, preset.Action); err != nil {
			return automationTemplateError(preset.ID, err)
		}
	}
	return nil
}

func automationTemplateError(id string, err error) error {
	var problem *Error
	if errors.As(err, &problem) {
		return &Error{Code: problem.Code, Status: problem.Status, Message: "自动化规则预设 " + id + "：" + problem.Message}
	}
	return err
}

func captureProjectAutomationTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config ProjectConfig, definition *ProjectDefinition) ([]AutomationTemplate, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+automationRuleColumns+automationCurrentRuleFrom+
		`WHERE h.tenant_id = $1 AND h.project_id = $2 AND NOT EXISTS (
			SELECT 1 FROM automation_template_activations a
			WHERE (a.tenant_id, a.project_id, a.rule_id) = (h.tenant_id, h.project_id, h.id)
		) ORDER BY h.id`, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	presets := config.AutomationTemplates
	seen := indexBy(presets, func(preset AutomationTemplate) string { return preset.ID })
	types := indexBy(config.Types, func(kind Type) string { return kind.ID })
	for rows.Next() {
		rule, err := scanAutomationRule(rows)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[rule.ID]; exists || rule.Action.Kind == automationSendChannelMessage || rule.Action.Kind == automationSendMetricDigest {
			continue
		}
		// Old standalone rules can reference definitions that changed after the rule was saved.
		if validateAutomationReferences(types, definition, rule.Trigger, rule.Conditions, rule.Action) != nil {
			continue
		}
		presets = append(presets, AutomationTemplate{ID: rule.ID, Name: rule.Name, Trigger: rule.Trigger, Conditions: rule.Conditions, Action: rule.Action})
		if len(presets) > maxAutomationTemplates {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := normalizeAutomationTemplates(presets); err != nil {
		return nil, err
	}
	return presets, nil
}
