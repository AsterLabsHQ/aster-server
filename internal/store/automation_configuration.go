package store

import (
	"encoding/json"
)

const automationRuleColumns = `r.tenant_id, r.project_id, r.rule_id, r.revision, r.name, r.installation_id,
	r.authorization_id, r.enabled, r.trigger, r.conditions, r.action, r.start_position, r.created_at,
	r.recurrence_generation, r.recurrence_started_at, r.recurrence_active_since, r.collection_generation, r.collection_active_since,
	r.schedule_generation, r.schedule_active_since`

const automationCurrentRuleFrom = ` FROM automation_rules h JOIN automation_rule_revisions r
	ON (r.tenant_id, r.project_id, r.rule_id, r.revision) = (h.tenant_id, h.project_id, h.id, h.current_revision)
	AND h.deleted_at IS NULL `

func scanAutomationRule(row scanner) (automationRuleRevision, error) {
	var rule automationRuleRevision
	var trigger, conditions, action []byte
	if err := row.Scan(&rule.TenantID, &rule.ProjectID, &rule.ID, &rule.Revision, &rule.Name, &rule.InstallationID,
		&rule.AuthorizationID, &rule.Enabled, &trigger, &conditions, &action, &rule.StartPosition, &rule.UpdatedAt,
		&rule.RecurrenceGeneration, &rule.RecurrenceStartedAt, &rule.RecurrenceActiveSince, &rule.CollectionGeneration, &rule.CollectionActiveSince,
		&rule.ScheduleGeneration, &rule.ScheduleActiveSince); err != nil {
		return automationRuleRevision{}, err
	}
	if err := json.Unmarshal(trigger, &rule.Trigger); err != nil {
		return automationRuleRevision{}, err
	}
	if err := json.Unmarshal(conditions, &rule.Conditions); err != nil {
		return automationRuleRevision{}, err
	}
	rule.UpdatedAt = rule.UpdatedAt.UTC()
	return rule, json.Unmarshal(action, &rule.Action)
}
