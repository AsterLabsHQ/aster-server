package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
)

const (
	automationMultiStepActionKind          = "multi_step"
	automationMultiStepRequiresActionsCode = "automation_multi_step_requires_actions"
)

const automationRuleColumns = `r.tenant_id, r.project_id, r.rule_id, r.revision, r.name, r.installation_id,
	r.authorization_id, r.enabled, r.trigger, r.conditions, r.condition_match, r.action, r.actions, r.start_position, r.created_at,
	r.recurrence_generation, r.recurrence_started_at, r.recurrence_active_since, r.collection_generation, r.collection_active_since,
	r.schedule_generation, r.schedule_active_since, r.created_by_member_id, r.assignment_generation`

const automationCurrentRuleFrom = ` FROM automation_rules h JOIN automation_rule_revisions r
	ON (r.tenant_id, r.project_id, r.rule_id, r.revision) = (h.tenant_id, h.project_id, h.id, h.current_revision)
	AND h.deleted_at IS NULL `

func scanAutomationRule(row scanner) (automationRuleRevision, error) {
	return scanAutomationRuleWithPrefix(row)
}

func scanAutomationRuleWithPrefix(row scanner, prefix ...any) (automationRuleRevision, error) {
	var rule automationRuleRevision
	var trigger, conditions, action, actions []byte
	if err := row.Scan(append(prefix, &rule.TenantID, &rule.ProjectID, &rule.ID, &rule.Revision, &rule.Name, &rule.InstallationID,
		&rule.AuthorizationID, &rule.Enabled, &trigger, &conditions, &rule.ConditionMatch, &action, &actions, &rule.StartPosition, &rule.UpdatedAt,
		&rule.RecurrenceGeneration, &rule.RecurrenceStartedAt, &rule.RecurrenceActiveSince, &rule.CollectionGeneration, &rule.CollectionActiveSince,
		&rule.ScheduleGeneration, &rule.ScheduleActiveSince, &rule.PublisherID, &rule.AssignmentGeneration)...); err != nil {
		return automationRuleRevision{}, err
	}
	if err := json.Unmarshal(trigger, &rule.Trigger); err != nil {
		return automationRuleRevision{}, err
	}
	if err := json.Unmarshal(conditions, &rule.Conditions); err != nil {
		return automationRuleRevision{}, err
	}
	if err := json.Unmarshal(action, &rule.Action); err != nil {
		return automationRuleRevision{}, err
	}
	if len(actions) > 0 {
		if err := json.Unmarshal(actions, &rule.Actions); err != nil {
			return automationRuleRevision{}, err
		}
	}
	rule.ConditionMatch = rule.EffectiveConditionMatch()
	rule.SyncActions()
	rule.UpdatedAt = rule.UpdatedAt.UTC()
	return rule, nil
}

func loadAutomationRule(ctx context.Context, tx *sql.Tx, tenantID, projectID, ruleID string) (automationRuleRevision, error) {
	rule, err := scanAutomationRule(tx.QueryRowContext(ctx, `SELECT `+automationRuleColumns+automationCurrentRuleFrom+
		`WHERE h.tenant_id = $1 AND h.project_id = $2 AND h.id = $3`, tenantID, projectID, ruleID))
	if errors.Is(err, sql.ErrNoRows) {
		return automationRuleRevision{}, missingAutomationRule()
	}
	return rule, err
}

func requireAutomationRuleHistory(ctx context.Context, tx *sql.Tx, tenantID, projectID, ruleID string) error {
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM automation_rules WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		tenantID, projectID, ruleID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return missingAutomationRule()
	}
	return err
}

func missingAutomationRule() error {
	return missing("automation_rule_not_found", "自动化规则不存在或无法访问")
}

func (s *Service) ListAutomationRules(ctx context.Context, actor actor, projectID string) ([]automationbiz.AutomationRule, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, false); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+automationRuleColumns+automationCurrentRuleFrom+
		`WHERE h.tenant_id = $1 AND h.project_id = $2 ORDER BY r.name, h.id`, actor.TenantID, projectID)
	if err != nil {
		return nil, err
	}
	rules, err := platformdb.ScanRows(rows, func(row scanner) (automationbiz.AutomationRule, error) {
		rule, err := scanAutomationRule(row)
		return rule.AutomationRule, err
	})
	if err != nil {
		return nil, err
	}
	return rules, tx.Commit()
}

func (s *Service) GetAutomationRule(ctx context.Context, actor actor, projectID, ruleID string) (automationbiz.AutomationRule, error) {
	return s.readAutomationRule(ctx, actor, projectID, ruleID, 0)
}

func (s *Service) GetAutomationRuleRevision(ctx context.Context, actor actor, projectID, ruleID string, revision int64) (automationbiz.AutomationRule, error) {
	if revision < 1 {
		return automationbiz.AutomationRule{}, invalid("invalid_revision", "请提供正整数规则修订号")
	}
	return s.readAutomationRule(ctx, actor, projectID, ruleID, revision)
}

func (s *Service) readAutomationRule(ctx context.Context, actor actor, projectID, ruleID string, revision int64) (automationbiz.AutomationRule, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	defer tx.Rollback()
	if _, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, false); err != nil {
		return automationbiz.AutomationRule{}, err
	}
	var rule automationRuleRevision
	if revision == 0 {
		rule, err = loadAutomationRule(ctx, tx, actor.TenantID, projectID, ruleID)
	} else {
		rule, err = scanAutomationRule(tx.QueryRowContext(ctx, `SELECT `+automationRuleColumns+` FROM automation_rule_revisions r
			WHERE (r.tenant_id, r.project_id, r.rule_id, r.revision) = ($1,$2,$3,$4)`, actor.TenantID, projectID, ruleID, revision))
		if errors.Is(err, sql.ErrNoRows) {
			return automationbiz.AutomationRule{}, missing("automation_rule_revision_not_found", "自动化规则修订不存在或无法访问")
		}
	}
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	return rule.AutomationRule, tx.Commit()
}

func (s *Service) PutAutomationRule(ctx context.Context, actor actor, projectID, ruleID string, input automationbiz.AutomationRuleInput) (automationbiz.AutomationRule, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !automationmodel.ValidIdentifier(ruleID) || !automationmodel.ValidName(input.Name, 120) || !automationmodel.ValidIdentifier(input.InstallationID) {
		return automationbiz.AutomationRule{}, invalidAutomationDefinition("请提供有效的规则标识、名称和应用安装标识")
	}
	if input.ExpectedRevision < 0 {
		return automationbiz.AutomationRule{}, invalid("invalid_revision", "预期规则修订号须为非负整数")
	}
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	configRevision, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, true)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	var previous int64
	var deleted bool
	err = tx.QueryRowContext(ctx, `SELECT current_revision,deleted_at IS NOT NULL FROM automation_rules
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, actor.TenantID, projectID, ruleID).Scan(&previous, &deleted)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return automationbiz.AutomationRule{}, err
	}
	if deleted {
		return automationbiz.AutomationRule{}, conflict("automation_rule_deleted", "已删除的自动化规则标识不可再次使用")
	}
	if previous != input.ExpectedRevision {
		return automationbiz.AutomationRule{}, staleAutomationRule()
	}
	rule, err := s.saveAutomationRuleRevision(ctx, tx, actor, projectID, configRevision, ruleID, previous, input)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	eventType := "automation.rule_created"
	if previous > 0 {
		eventType = "automation.rule_updated"
	}
	if err := s.appendAutomationRuleConfigurationEvent(ctx, tx, actor, projectID, configRevision, previous, rule, eventType); err != nil {
		return automationbiz.AutomationRule{}, err
	}
	return rule, transaction.Commit()
}

func (s *Service) appendAutomationRuleConfigurationEvent(ctx context.Context, tx *sql.Tx, actor actor, projectID string,
	configRevision, previousRevision int64, rule automationbiz.AutomationRule, eventType string,
) error {
	details := map[string]any{"revision": rule.Revision, "enabled": rule.Enabled, "projectConfigRevision": configRevision}
	if previousRevision > 0 {
		details["previousRevision"] = previousRevision
	}
	return s.collaborators.AppendRuleEvent(ctx, tx, actor, projectID, eventType, rule.ID, rule.Revision, details)
}

func (s *Service) saveAutomationRuleRevision(ctx context.Context, tx *sql.Tx, actor actor, projectID string, configRevision int64,
	ruleID string, previous int64, input automationbiz.AutomationRuleInput) (automationbiz.AutomationRule, error) {
	authorizationID, assignmentGeneration, err := s.collaborators.LockExecutorGrant(ctx, tx, actor.TenantID, projectID, input.InstallationID, 0)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	actions, usedLegacyAction, err := input.ResolveActions()
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	conditionMatch, err := automationmodel.NormalizeConditionMatch(input.ConditionMatch)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	if previous > 0 && usedLegacyAction {
		// Prevent old clients writing back singular "action" from silently dropping steps.
		prior, err := loadAutomationRule(ctx, tx, actor.TenantID, projectID, ruleID)
		if err != nil {
			return automationbiz.AutomationRule{}, err
		}
		if len(prior.EffectiveActions()) > 1 {
			return automationbiz.AutomationRule{}, conflict(automationMultiStepRequiresActionsCode, "当前规则包含多个动作步骤，请使用 actions 字段更新")
		}
	}
	input.Conditions = automationmodel.NormalizeConditions(input.Conditions)
	if input.Trigger.Deadline != nil && input.Trigger.Deadline.Recurrence != nil && input.Trigger.Deadline.Recurrence.StopWhen != nil {
		input.Trigger.Deadline.Recurrence.StopWhen = automationmodel.NormalizeConditions(input.Trigger.Deadline.Recurrence.StopWhen)
	}
	for i := range actions {
		actions[i].Normalize()
	}
	if err := s.collaborators.ValidateDefinition(ctx, tx, actor.TenantID, projectID, configRevision, input.Trigger, conditionMatch, input.Conditions, actions); err != nil {
		return automationbiz.AutomationRule{}, err
	}
	if automationmodel.RequiresAssignment(actions) {
		if assignmentGeneration <= 0 {
			return automationbiz.AutomationRule{}, automationmodel.AssignmentForbidden()
		}
		for _, action := range actions {
			if action.Kind == automationmodel.AutomationSetAssignees && action.Assignees.Kind == "members" {
				if err := s.collaborators.RequireAssignees(ctx, tx, actor.TenantID, projectID, action.Assignees.MemberIDs); err != nil {
					return automationbiz.AutomationRule{}, err
				}
			}
		}
	} else {
		assignmentGeneration = 0
	}
	if len(actions) == 1 && actions[0].Kind == automationSendMetricDigest {
		if err := s.collaborators.AuthorizeMetricDigest(ctx, tx, actor, projectID, actions[0]); err != nil {
			return automationbiz.AutomationRule{}, err
		}
	}
	for _, action := range actions {
		if action.Kind == automationSendChannelMessage || (action.Kind == automationSendMetricDigest && action.ChannelID != "") {
			if err := s.collaborators.LockProjectNotificationChannel(ctx, tx, actor.TenantID, projectID, action.ChannelID); err != nil {
				return automationbiz.AutomationRule{}, err
			}
		}
	}
	input.Trigger.NormalizeSelectors()
	var timeZone string
	if deadline := input.Trigger.Deadline; deadline != nil {
		timeZone = deadline.TimeZone
	}
	if collection := input.Trigger.Collection; collection != nil {
		timeZone = collection.TimeZone
	}
	if schedule := input.Trigger.Schedule; schedule != nil {
		timeZone = schedule.TimeZone
	}
	if timeZone != "" {
		var available bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_timezone_names WHERE name = $1)`,
			timeZone).Scan(&available); err != nil {
			return automationbiz.AutomationRule{}, err
		}
		if !available {
			return automationbiz.AutomationRule{}, invalidAutomationDefinition("当前排程数据库不支持所选时区")
		}
	}
	if input.Conditions == nil {
		input.Conditions = []AutomationCondition{}
	}
	rule := automationRuleRevision{TenantID: actor.TenantID, AuthorizationID: authorizationID,
		AssignmentGeneration: assignmentGeneration, PublisherID: actor.MemberID,
		AutomationRule: automationbiz.AutomationRule{ID: ruleID, ProjectID: projectID, Revision: previous + 1, Name: input.Name,
			InstallationID: input.InstallationID, Enabled: input.Enabled, Trigger: input.Trigger,
			ConditionMatch: conditionMatch, Conditions: input.Conditions, Actions: actions}}
	rule.SyncActions()
	if err := assignAutomationRecurrence(ctx, tx, &rule, previous); err != nil {
		return automationbiz.AutomationRule{}, err
	}
	if err := assignAutomationCollection(ctx, tx, &rule, previous); err != nil {
		return automationbiz.AutomationRule{}, err
	}
	if err := assignAutomationSchedule(ctx, tx, &rule, previous); err != nil {
		return automationbiz.AutomationRule{}, err
	}
	if rule.Enabled && !automationmodel.IsScheduledTrigger(rule.Trigger) {
		// Fence activation against commit-tail allocation. Store the latest
		// customer-visible commit sequence as the rule's starting watermark.
		head, err := outbox.LockProjectStream(ctx, tx, rule.TenantID, projectID)
		if err != nil {
			return automationbiz.AutomationRule{}, err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((
			SELECT relay.stream_sequence FROM event_relay_queue relay
			JOIN event_outbox event ON (event.tenant_id, event.project_id, event.event_id)
				= (relay.tenant_id, relay.scope_id, relay.event_id)
			WHERE (relay.tenant_id, relay.scope_kind, relay.scope_id) = ($1, 'project', $2)
				AND relay.stream_sequence <= $3 AND event.customer_visible
			ORDER BY relay.stream_sequence DESC LIMIT 1
		), 0)`, rule.TenantID, projectID, head).Scan(&rule.StartPosition); err != nil {
			return automationbiz.AutomationRule{}, err
		}
	}
	if err := persistAutomationRule(ctx, tx, actor.MemberID, &rule); err != nil {
		return automationbiz.AutomationRule{}, err
	}
	return rule.AutomationRule, nil
}

func assignAutomationRecurrence(ctx context.Context, tx *sql.Tx, rule *automationRuleRevision, previous int64) error {
	if rule.Trigger.Deadline == nil || rule.Trigger.Deadline.Recurrence == nil {
		return nil
	}
	rule.RecurrenceGeneration = sql.NullInt64{Int64: rule.Revision, Valid: true}
	var alreadyEnabled bool
	if previous > 0 {
		prior, err := loadAutomationRule(ctx, tx, rule.TenantID, rule.ProjectID, rule.ID)
		if err != nil {
			return err
		}
		if prior.RecurrenceGeneration.Valid && prior.InstallationID == rule.InstallationID && prior.AuthorizationID == rule.AuthorizationID &&
			sameAutomationRecurrenceSchedule(prior.Trigger, rule.Trigger) {
			sameStops, err := sameAutomationConditions(ctx, tx, prior.Trigger.Deadline.Recurrence.StopWhen, rule.Trigger.Deadline.Recurrence.StopWhen)
			if err != nil {
				return err
			}
			if sameStops {
				rule.RecurrenceGeneration = prior.RecurrenceGeneration
				rule.RecurrenceStartedAt = prior.RecurrenceStartedAt
				rule.RecurrenceActiveSince = prior.RecurrenceActiveSince
				alreadyEnabled = prior.Enabled
			}
		}
	}
	if !rule.Enabled || alreadyEnabled {
		return nil
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	rule.RecurrenceActiveSince = sql.NullTime{Time: now.UTC(), Valid: true}
	if !rule.RecurrenceStartedAt.Valid {
		rule.RecurrenceStartedAt = rule.RecurrenceActiveSince
	}
	return nil
}

func sameAutomationRecurrenceSchedule(left, right AutomationTrigger) bool {
	a, b := left.Deadline, right.Deadline
	if a == nil || b == nil || a.Recurrence == nil || b.Recurrence == nil {
		return false
	}
	nodes := func(trigger AutomationTrigger) []string {
		if trigger.NodeID != "" {
			return []string{trigger.NodeID}
		}
		return trigger.NodeIDs // List selectors are sorted when saved.
	}
	// The local clock time can move a scheduled occurrence within its date
	// without changing the date series or replaying an earlier date.
	return left.EventType == right.EventType && left.TypeID == right.TypeID && left.FieldID == right.FieldID &&
		left.WorkflowID == right.WorkflowID && slices.Equal(nodes(left), nodes(right)) &&
		a.Source == b.Source && a.OffsetDays == b.OffsetDays && a.TimeZone == b.TimeZone &&
		a.Recurrence.EveryDays == b.Recurrence.EveryDays
}

func sameAutomationConditions(ctx context.Context, tx *sql.Tx, left, right []AutomationCondition) (bool, error) {
	if len(left) == 0 || len(right) == 0 {
		return len(left) == len(right), nil
	}
	a, err := json.Marshal(automationmodel.NormalizeConditions(left))
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(automationmodel.NormalizeConditions(right))
	if err != nil {
		return false, err
	}
	var same bool
	// Condition lists have no order. JSONB containment also matches the
	// execution comparison for alternate numeric and string spellings.
	err = tx.QueryRowContext(ctx, `SELECT $1::jsonb @> $2::jsonb AND $2::jsonb @> $1::jsonb`, string(a), string(b)).Scan(&same)
	return same, err
}

func (s *Service) PauseAutomationRule(ctx context.Context, actor actor, projectID, ruleID string, expectedRevision int64) (automationbiz.AutomationRule, error) {
	if expectedRevision < 1 {
		return automationbiz.AutomationRule{}, invalid("invalid_revision", "预期规则修订号须为正整数")
	}
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	configRevision, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, true)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	rule, err := loadAutomationRule(ctx, tx, actor.TenantID, projectID, ruleID)
	if err != nil {
		return automationbiz.AutomationRule{}, err
	}
	if rule.Revision != expectedRevision {
		return automationbiz.AutomationRule{}, staleAutomationRule()
	}
	if rule.Enabled {
		rule.Enabled = false
		rule.Revision++
		rule.StartPosition = 0
		if err := persistAutomationRule(ctx, tx, actor.MemberID, &rule); err != nil {
			return automationbiz.AutomationRule{}, err
		}
		if err := s.appendAutomationRuleConfigurationEvent(ctx, tx, actor, projectID, configRevision, expectedRevision,
			rule.AutomationRule, "automation.rule_paused"); err != nil {
			return automationbiz.AutomationRule{}, err
		}
	}
	return rule.AutomationRule, transaction.Commit()
}

func staleAutomationRule() error {
	return conflict("stale_revision", "自动化规则已更新，请刷新后重试")
}

// automationRuleRequiresLegacySentinel reports whether an older worker binary
// would misread or mis-evaluate this rule if its action column held actions[0].
func automationRuleRequiresLegacySentinel(rule automationRuleRevision) bool {
	actions := rule.EffectiveActions()
	if len(actions) != 1 || rule.EffectiveConditionMatch() != automationmodel.ConditionMatchAll {
		return true
	}
	if actions[0].Kind == automationSetDates || actions[0].Kind == automationmodel.AutomationSetAssignees {
		return true
	}
	if slices.ContainsFunc(rule.Conditions, automationConditionRequiresNewWorker) {
		return true
	}
	if rule.Trigger.Deadline != nil && rule.Trigger.Deadline.Recurrence != nil &&
		slices.ContainsFunc(rule.Trigger.Deadline.Recurrence.StopWhen, automationConditionRequiresNewWorker) {
		return true
	}
	return false
}

func automationConditionRequiresNewWorker(condition AutomationCondition) bool {
	return condition.Property != "" || condition.EffectiveOperator() != automationmodel.ConditionOperatorEquals
}

func persistAutomationRule(ctx context.Context, tx *sql.Tx, memberID string, rule *automationRuleRevision) error {
	trigger, err := json.Marshal(rule.Trigger)
	if err != nil {
		return err
	}
	conditions, err := json.Marshal(rule.Conditions)
	if err != nil {
		return err
	}
	actions := rule.EffectiveActions()
	actionsJSON, err := json.Marshal(actions)
	if err != nil {
		return err
	}
	// Older workers must reject actions they cannot interpret.
	var actionJSON []byte
	if !automationRuleRequiresLegacySentinel(*rule) {
		actionJSON, err = json.Marshal(actions[0])
		if err != nil {
			return err
		}
	} else {
		actionJSON = []byte(`{"kind":"` + automationMultiStepActionKind + `"}`)
	}
	conditionMatch := rule.EffectiveConditionMatch()
	if _, err := tx.ExecContext(ctx, `INSERT INTO automation_rules (tenant_id, project_id, id, current_revision) VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, project_id, id) DO UPDATE SET current_revision = EXCLUDED.current_revision`,
		rule.TenantID, rule.ProjectID, rule.ID, rule.Revision); err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO automation_rule_revisions
		(tenant_id, project_id, rule_id, revision, name, installation_id, authorization_id, enabled, trigger, conditions, condition_match, action, actions, start_position,
		 created_by_member_id, recurrence_generation, recurrence_started_at, recurrence_active_since, collection_generation, collection_active_since,
		 schedule_generation, schedule_active_since, assignment_generation)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23) RETURNING created_at`,
		rule.TenantID, rule.ProjectID, rule.ID, rule.Revision, rule.Name, rule.InstallationID, rule.AuthorizationID, rule.Enabled,
		string(trigger), string(conditions), conditionMatch, string(actionJSON), string(actionsJSON), rule.StartPosition, memberID,
		rule.RecurrenceGeneration, rule.RecurrenceStartedAt, rule.RecurrenceActiveSince,
		rule.CollectionGeneration, rule.CollectionActiveSince, rule.ScheduleGeneration, rule.ScheduleActiveSince, rule.AssignmentGeneration).Scan(&rule.UpdatedAt)
	if err != nil {
		return err
	}
	rule.UpdatedAt = rule.UpdatedAt.UTC()
	if !rule.Enabled || automationmodel.IsScheduledTrigger(rule.Trigger) {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO automation_rule_progress (tenant_id, project_id, rule_id, rule_revision, last_position)
		VALUES ($1, $2, $3, $4, $5)`, rule.TenantID, rule.ProjectID, rule.ID, rule.Revision, rule.StartPosition)
	return err
}
