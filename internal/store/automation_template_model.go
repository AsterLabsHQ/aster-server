package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
)

type AutomationTemplate = automationkit.AutomationTemplate

const maxAutomationTemplates = automationkit.MaxAutomationTemplates

func normalizeAutomationTemplates(templates []AutomationTemplate) error {
	return automationkit.NormalizeAutomationTemplates(templates, validateAutomationTriggerShape)
}

func normalizeAutomationTemplate(preset *AutomationTemplate, seen map[string]bool) error {
	return automationkit.NormalizeAutomationTemplate(preset, seen, validateAutomationTriggerShape)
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
	return automationkit.TemplateError(id, err)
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
