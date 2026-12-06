package automation

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/platform/id"
)

const automationMetricDigestQueueSQL = `SELECT r.rule_id, slot.local_date, slot.scheduled_for
	` + automationScheduledGrantedRulesSQL + `
	JOIN LATERAL automation_collection_occurrence(r.trigger->'schedule',r.schedule_active_since,
		$1::timestamptz,` + previewScheduleLastDateSQL + `,false) slot ON true
	WHERE (h.tenant_id,h.project_id)=(p.tenant_id,p.id) AND r.enabled AND r.trigger_event_type='automation.recurring_scheduled'
	ORDER BY slot.scheduled_for,r.rule_id LIMIT 1`

// RunNextMetricDigestAutomation processes one due recordless occurrence. Its
// receipt and notification enqueues commit together under the usual project lock.
func (s *Service) RunNextMetricDigestAutomation(ctx context.Context, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now = now.UTC()
	tenantID, projectID, err := s.scheduledAutomationProject(ctx, tx, tx.QueryRowContext(ctx,
		lockScheduledAutomationProjectStart+automationMetricDigestQueueSQL+lockScheduledAutomationProjectEnd, now, automationExecutorScopes))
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
	if err := s.collaborators.LockExistingRuleGrant(ctx, tx, rule); err != nil {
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

func (s *Service) runMetricDigestOccurrence(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, date, scheduledFor time.Time) (bool, error) {
	runID, err := id.NewString()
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
	err = s.collaborators.Worker.ValidateMetricDigest(rule.Trigger, rule.Conditions, rule.Action)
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

func (s *Service) enqueueChannelMetricDigest(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, runID string) error {
	delivery, err := s.collaborators.Worker.MetricDigestChannel(ctx, tx, rule.TenantID, rule.ProjectID, rule.Action.ChannelID)
	if err != nil {
		return err
	}
	enqueue := s.notificationWriter.EnqueueChannelDelivery
	if enqueue == nil {
		return errMissingNotificationWriter
	}
	delivery.TenantID = rule.TenantID
	delivery.ProjectID = rule.ProjectID
	delivery.RunID = runID
	return enqueue(ctx, tx, delivery)
}
