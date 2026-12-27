package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

const automationMetricDigestCandidatesSQL = `SELECT r.rule_id, slot.local_date, slot.scheduled_for, job.id AS job_id
	` + automationScheduledGrantedRulesSQL + `
	JOIN LATERAL automation_collection_occurrence(r.trigger->'schedule',r.schedule_active_since,
		$1::timestamptz,` + previewScheduleLastDateSQL + `,false) slot ON true
	CROSS JOIN LATERAL (SELECT '` + automationDigestJobs + `' AS queue_kind,
		jsonb_build_array(r.rule_id,r.revision,r.schedule_generation,to_char(slot.local_date,'YYYY-MM-DD'))::text AS id) job
	WHERE (h.tenant_id,h.project_id)=(p.tenant_id,p.id) AND r.enabled AND r.trigger_event_type='automation.recurring_scheduled'`

const automationMetricDigestQueueSQL = automationMetricDigestCandidatesSQL + `
	AND ` + scheduledAutomationJobSelectedSQL + `
	ORDER BY slot.scheduled_for,r.rule_id LIMIT 1`

type automationMetricDigestCandidate struct {
	ruleID             string
	date, scheduledFor time.Time
}

func (candidate automationMetricDigestCandidate) ruleIdentifier() string { return candidate.ruleID }

// RunNextMetricDigestAutomation processes one due recordless occurrence. Its
// receipt and notification enqueues commit together under the usual project lock.
func (s *Service) RunNextMetricDigestAutomation(ctx context.Context, now time.Time) (bool, error) {
	now = now.UTC()
	key, err := scanAutomationJob(ctx, s.db.QueryRowContext(ctx,
		selectScheduledAutomationJobStart+automationMetricDigestQueueSQL+selectScheduledAutomationJobEnd, now, automationExecutorScopes, ""), automationDigestJobs)
	return runScheduledCandidate(s, ctx, key, err, now, loadMetricDigestCandidate, s.processMetricDigestCandidate,
		func(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, candidate automationMetricDigestCandidate) error {
			_, err := recordMetricDigestOccurrence(ctx, tx, rule, candidate, "failed", "automation_worker_dlq")
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		})
}

func loadMetricDigestCandidate(ctx context.Context, tx *sql.Tx, key jobs.Key, now time.Time) (automationMetricDigestCandidate, error) {
	var candidate automationMetricDigestCandidate
	err := tx.QueryRowContext(ctx, `SELECT due.rule_id,due.local_date,due.scheduled_for FROM projects p
		JOIN LATERAL (`+automationMetricDigestQueueSQL+`) due ON true
		WHERE (p.tenant_id,p.id)=($4,$5)`, now, automationExecutorScopes, key.ID, key.TenantID, key.ScopeID).
		Scan(&candidate.ruleID, &candidate.date, &candidate.scheduledFor)
	return candidate, err
}

func (s *Service) processMetricDigestCandidate(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, _ int64, candidate automationMetricDigestCandidate) (bool, error) {
	if err := s.collaborators.LockExistingRuleGrant(ctx, tx, rule); err != nil {
		if automationDomainCode(err) == "automation_authority_unavailable" {
			return false, nil
		}
		return false, err
	}
	return s.runMetricDigestOccurrence(ctx, tx, rule, candidate)
}

func recordMetricDigestOccurrence(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, candidate automationMetricDigestCandidate, status, reason string) (string, error) {
	runID, err := id.NewString()
	if err != nil {
		return "", err
	}
	var inserted string
	err = tx.QueryRowContext(ctx, `INSERT INTO automation_runs
		(tenant_id,project_id,id,rule_id,rule_revision,trigger_position,status,scheduled_for,occurrence_date,schedule_generation,reason_code)
		VALUES ($1,$2,$3,$4,$5,nextval(pg_get_serial_sequence('event_outbox','position')),$6,$7,$8,$9,NULLIF($10,''))
		ON CONFLICT (tenant_id,project_id,rule_id,schedule_generation,occurrence_date) WHERE schedule_generation IS NOT NULL DO NOTHING
		RETURNING id`, rule.TenantID, rule.ProjectID, runID, rule.ID, rule.Revision, status, candidate.scheduledFor, candidate.date,
		rule.ScheduleGeneration, reason).Scan(&inserted)
	return inserted, err
}

func (s *Service) runMetricDigestOccurrence(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, candidate automationMetricDigestCandidate) (bool, error) {
	runID, err := recordMetricDigestOccurrence(ctx, tx, rule, candidate, "succeeded", "")
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	action := rule.EffectiveActions()[0]
	status, reason := "succeeded", ""
	err = platformdb.WithSavepoint(ctx, tx, func() error {
		skipped, err := s.enqueueMetricDigest(ctx, tx, rule, action, runID)
		if err == nil {
			if skipped {
				status, reason = "skipped", "metric_digest_recipients_unavailable"
			}
			return nil
		}
		reason = automationDomainCode(err)
		if reason == "" {
			return err
		}
		status = "failed"
		return platformdb.ErrRollbackSavepoint
	})
	if err != nil {
		return false, err
	}
	stepsJSON, err := json.Marshal([]automationmodel.AutomationRunStep{{Kind: action.Kind, Status: status, ReasonCode: reason}})
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE automation_runs SET status=$4,reason_code=NULLIF($5,''),steps=$6::jsonb
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, rule.TenantID, rule.ProjectID, runID, status, reason, string(stepsJSON))
	return err == nil, err
}

func (s *Service) enqueueMetricDigest(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, action automationmodel.AutomationAction, runID string) (skipped bool, err error) {
	if err := s.collaborators.Worker.ValidateMetricDigest(rule.Trigger, rule.Conditions, action); err != nil {
		return false, err
	}
	if action.ChannelID != "" {
		return false, s.enqueueChannelMetricDigest(ctx, tx, rule, action, runID)
	}
	enqueue := s.notificationWriter.EnqueueMetricDigestInbox
	if enqueue == nil {
		return false, errMissingNotificationWriter
	}
	count, err := enqueue(ctx, tx, notificationmodel.MetricDigestInboxWrite{TenantID: rule.TenantID, ProjectID: rule.ProjectID,
		RunID: runID, Recipients: action.MemberIDs})
	return count == 0 && err == nil, err
}

func (s *Service) enqueueChannelMetricDigest(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, action automationmodel.AutomationAction, runID string) error {
	delivery, err := s.collaborators.Worker.MetricDigestChannel(ctx, tx, rule.TenantID, rule.ProjectID, action.ChannelID)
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
