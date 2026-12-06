package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ones.local/backend/internal/notificationkit"
)

const (
	MaxMetricDigestCharts  = 10
	MaxMetricDigestMembers = 50
)

func validateMetricDigestAutomation(trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction) error {
	if trigger.EventType != automationRecurringScheduledEvent || action.Kind != automationSendMetricDigest || trigger.Schedule == nil ||
		trigger.TypeID != "" || trigger.FieldID != "" || trigger.StatusID != "" || trigger.WorkflowID != "" ||
		trigger.NodeID != "" || trigger.NodeIDs != nil || trigger.IncludeImported || trigger.Deadline != nil || trigger.Dwell != nil || trigger.Collection != nil || len(conditions) != 0 {
		return invalidAutomationDefinition("度量摘要仅支持定时循环，不能选择工作项或设置触发筛选")
	}
	if err := validateAutomationSchedule(*trigger.Schedule); err != nil {
		return err
	}
	if len(action.Charts) == 0 || len(action.Charts) > MaxMetricDigestCharts || action.TypeID != "" || action.Title != "" ||
		action.Values != nil || action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" ||
		action.Recipients != nil || action.NotificationTemplate != nil {
		return invalidAutomationDefinition("度量摘要须选择 1 至 10 张已保存图表和一个发送目标")
	}
	charts := make(map[string]bool, len(action.Charts))
	for _, ref := range action.Charts {
		if ref.Kind == metricChartDetailOwner || charts[ref.ChartID] || validateMetricChartRef(ref) != nil {
			return invalidAutomationDefinition("度量摘要须引用不同的项目视图、全景视图或看板图表")
		}
		charts[ref.ChartID] = true
	}
	if action.ChannelID != "" {
		if action.MemberIDs != nil || !ValidNotificationChannelID(action.ChannelID) {
			return invalidAutomationDefinition("度量摘要须选择一个有效的渠道，或者选择成员收件人")
		}
	} else if len(action.MemberIDs) == 0 || !validDefinitionIDs(action.MemberIDs, MaxMetricDigestMembers) {
		return invalidAutomationDefinition("度量摘要须选择 1 至 50 位不同的成员收件人，或者选择一个渠道")
	}
	return nil
}

func authorizeMetricDigestConfiguration(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, action AutomationAction) error {
	authorize := requireMetricDigestChartOwnerRead
	if action.ChannelID != "" {
		authorize = requireMetricDigestPublisherChart
	}
	for _, ref := range action.Charts {
		if err := authorize(ctx, tx, actor, ref); err != nil {
			return err
		}
	}
	if len(action.MemberIDs) == 0 {
		return nil
	}
	count, err := activeMetricDigestMemberCount(ctx, tx, actor.TenantID, projectID, action.MemberIDs)
	if err != nil {
		return err
	}
	if count != len(action.MemberIDs) {
		return invalid("metric_digest_recipient_unavailable", "度量摘要收件人须为当前项目的有效成员")
	}
	return nil
}

func activeMetricDigestMemberCount(ctx context.Context, tx *sql.Tx, tenantID, projectID string, members []string) (int, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members member
		JOIN tenant_members roster ON (roster.tenant_id,roster.id)=(member.tenant_id,member.member_id)
		LEFT JOIN users account ON account.id=roster.user_id
		WHERE (member.tenant_id,member.project_id)=($1,$2) AND member.member_id=ANY($3::text[])
		AND roster.disabled_at IS NULL AND (roster.user_id IS NULL OR account.status='active')`, tenantID, projectID, members).Scan(&count)
	return count, err
}

func assignAutomationSchedule(ctx context.Context, tx *sql.Tx, rule *automationRuleRevision, previous int64) error {
	if rule.Trigger.Schedule == nil {
		return nil
	}
	rule.ScheduleGeneration = sql.NullInt64{Int64: rule.Revision, Valid: true}
	var continuouslyEnabled bool
	if previous > 0 {
		prior, err := loadAutomationRule(ctx, tx, rule.TenantID, rule.ProjectID, rule.ID)
		if err != nil {
			return err
		}
		if prior.ScheduleGeneration.Valid && prior.InstallationID == rule.InstallationID && prior.AuthorizationID == rule.AuthorizationID &&
			sameAutomationScheduleCalendar(*prior.Trigger.Schedule, *rule.Trigger.Schedule) {
			rule.ScheduleGeneration = prior.ScheduleGeneration
			rule.ScheduleActiveSince = prior.ScheduleActiveSince
			continuouslyEnabled = prior.Enabled
		}
	}
	if !rule.Enabled || continuouslyEnabled {
		return nil
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	rule.ScheduleActiveSince = sql.NullTime{Time: now.UTC(), Valid: true}
	return nil
}

func sameAutomationScheduleCalendar(left, right AutomationSchedule) bool {
	// Moving the clock or changing the digest leaves completed local dates consumed.
	left.LocalTime, right.LocalTime = "", ""
	return left == right
}

const automationScheduleLastDateSQL = `(SELECT max(previous.occurrence_date) FROM automation_runs previous
	WHERE (previous.tenant_id,previous.project_id,previous.rule_id,previous.schedule_generation)=
	(r.tenant_id,r.project_id,r.rule_id,r.schedule_generation))`

const automationMetricDigestQueueSQL = `SELECT r.rule_id, slot.local_date, slot.scheduled_for
	` + automationScheduledGrantedRulesSQL + `
	JOIN LATERAL automation_collection_occurrence(r.trigger->'schedule',r.schedule_active_since,
		$1::timestamptz,` + automationScheduleLastDateSQL + `,false) slot ON true
	WHERE (h.tenant_id,h.project_id)=(p.tenant_id,p.id) AND r.enabled AND r.trigger_event_type='automation.recurring_scheduled'
	ORDER BY slot.scheduled_for,r.rule_id LIMIT 1`

// RunNextMetricDigestAutomation processes one due recordless occurrence. Its
// receipt and notification enqueues commit together under the usual project lock.
func (s *Store) RunNextMetricDigestAutomation(ctx context.Context, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now = now.UTC()
	tenantID, projectID, err := lockScheduledAutomationProject(ctx, tx, automationMetricDigestQueueSQL, now)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var ruleID string
	var date, scheduledFor time.Time
	err = tx.QueryRowContext(ctx, `SELECT due.rule_id,due.local_date,due.scheduled_for FROM projects p
		JOIN LATERAL (`+automationMetricDigestQueueSQL+`) due ON true
		WHERE (p.tenant_id,p.id)=($3,$4)`, now, automationExecutorScopes, tenantID, projectID).Scan(&ruleID, &date, &scheduledFor)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rule, err := loadAutomationRule(ctx, tx, tenantID, projectID, ruleID)
	if err != nil {
		return false, err
	}
	if _, err := readAutomationRuleGrant(ctx, tx, rule, true); err != nil {
		if automationDomainCode(err) == "automation_authority_unavailable" {
			return false, nil
		}
		return false, err
	}
	advanced, err := s.runMetricDigestOccurrence(ctx, tx, rule, date, scheduledFor)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return advanced, nil
}

func (s *Store) runMetricDigestOccurrence(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, date, scheduledFor time.Time) (bool, error) {
	runID, err := newSystemID()
	if err != nil {
		return false, err
	}
	var inserted string
	err = tx.QueryRowContext(ctx, `INSERT INTO automation_runs
		(tenant_id,project_id,id,rule_id,rule_revision,trigger_position,status,scheduled_for,occurrence_date,schedule_generation)
		VALUES ($1,$2,$3,$4,$5,nextval(pg_get_serial_sequence('event_outbox','position')),'succeeded',$6,$7,$8)
		ON CONFLICT (tenant_id,project_id,rule_id,schedule_generation,occurrence_date) WHERE schedule_generation IS NOT NULL DO NOTHING
		RETURNING id`, rule.TenantID, rule.ProjectID, runID, rule.ID, rule.Revision, scheduledFor, date, rule.ScheduleGeneration).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `SAVEPOINT metric_digest_enqueue`); err != nil {
		return false, err
	}
	status, reason := "succeeded", ""
	err = validateMetricDigestAutomation(rule.Trigger, rule.Conditions, rule.Action)
	if err == nil {
		if rule.Action.ChannelID != "" {
			err = s.enqueueChannelMetricDigest(ctx, tx, rule, runID)
		} else {
			var count int
			enqueue := s.notificationWriter.EnqueueMetricDigestInbox
			if enqueue == nil {
				return false, errMissingNotificationWriter
			}
			count, err = enqueue(ctx, tx, notificationkit.MetricDigestInboxWrite{TenantID: rule.TenantID, ProjectID: rule.ProjectID,
				RunID: runID, Recipients: rule.Action.MemberIDs})
			if err == nil && count == 0 {
				status, reason = "skipped", "metric_digest_recipients_unavailable"
			}
		}
	}
	if err != nil {
		reason = automationDomainCode(err)
		if reason == "" {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT metric_digest_enqueue`); err != nil {
			return false, err
		}
		status = "failed"
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT metric_digest_enqueue`); err != nil {
		return false, err
	}
	if reason != "" {
		_, err := tx.ExecContext(ctx, `UPDATE automation_runs SET status=$4,reason_code=$5
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, rule.TenantID, rule.ProjectID, runID, status, reason)
		return err == nil, err
	}
	return true, nil
}

func previewMetricDigestAutomation(ctx context.Context, tx *sql.Tx, rule automationRuleRevision) (AutomationPreview, error) {
	result := AutomationPreview{RuleID: rule.ID, RuleRevision: rule.Revision, ActionKind: rule.Action.Kind, Status: "skipped"}
	if !rule.Enabled {
		result.ReasonCode = "automation_rule_paused"
		return result, nil
	}
	if _, err := readAutomationRuleGrant(ctx, tx, rule, false); err != nil {
		return AutomationPreview{}, err
	}
	var when time.Time
	err := tx.QueryRowContext(ctx, `SELECT to_char(slot.local_date,'YYYY-MM-DD'),slot.scheduled_for
		FROM automation_rule_revisions r
		JOIN LATERAL automation_collection_occurrence(r.trigger->'schedule',r.schedule_active_since,
			statement_timestamp(),`+automationScheduleLastDateSQL+`,true) slot ON true
		WHERE (r.tenant_id,r.project_id,r.rule_id,r.revision)=($1,$2,$3,$4)`, rule.TenantID, rule.ProjectID,
		rule.ID, rule.Revision).Scan(&result.OccurrenceDate, &when)
	if errors.Is(err, sql.ErrNoRows) {
		result.ReasonCode = "automation_schedule_finished"
		return result, nil
	}
	if err != nil {
		return AutomationPreview{}, err
	}
	when = when.UTC()
	result.ScheduledFor = &when
	if rule.Action.ChannelID != "" {
		if _, err := requireProjectNotificationChannel(ctx, tx, rule.TenantID, rule.ProjectID, rule.Action.ChannelID, false); err != nil {
			if automationDomainCode(err) != automationNotificationChannelUnavailableCode {
				return AutomationPreview{}, err
			}
			result.Status, result.ReasonCode = "failed", automationNotificationChannelUnavailableCode
			return result, nil
		}
	} else {
		count, err := activeMetricDigestMemberCount(ctx, tx, rule.TenantID, rule.ProjectID, rule.Action.MemberIDs)
		if err != nil {
			return AutomationPreview{}, err
		}
		if count == 0 {
			result.ReasonCode = "metric_digest_recipients_unavailable"
			return result, nil
		}
	}
	result.Status = "would_apply"
	return result, nil
}
