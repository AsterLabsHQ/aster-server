package automation

import (
	"context"
	"database/sql"
	"testing"
	"time"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func TestMetricDigestDomainFailureKeepsReceiptOnPostgres(t *testing.T) {
	ctx := t.Context()
	tx, err := platformdb.BeginManaged(ctx, openAutomationTestDB(t), nil)
	mustAutomation(t, err)
	defer tx.Rollback()
	// Keep the receipt indexes without needing an installed application.
	_, err = tx.ExecContext(ctx, `CREATE TEMP TABLE automation_runs
		(LIKE automation_runs INCLUDING ALL) ON COMMIT DROP`)
	mustAutomation(t, err)
	batch := platformdb.NewCommitBatch(func(context.Context, *sql.Tx, []string) error {
		t.Error("flushed a rejected digest")
		return nil
	})
	var service Service
	service.collaborators.Worker.ValidateMetricDigest = func(AutomationTrigger, []AutomationCondition, AutomationAction) error {
		return nil
	}
	service.notificationWriter.EnqueueMetricDigestInbox = func(ctx context.Context, tx *sql.Tx, write notificationmodel.MetricDigestInboxWrite) (int, error) {
		mustAutomation(t, batch.Add(tx, write.RunID))
		_, err := tx.ExecContext(ctx, `DELETE FROM pg_temp.automation_runs WHERE id = $1`, write.RunID)
		mustAutomation(t, err)
		return 0, invalid("metric_digest_recipient_unavailable", "Recipient unavailable")
	}
	var rule automationRuleRevision
	rule.Revision = 1
	rule.Actions = []AutomationAction{{Kind: automationSendMetricDigest}}
	rule.ScheduleGeneration = sql.NullInt64{Int64: 1, Valid: true}
	now := time.Now().UTC()
	advanced, err := service.runMetricDigestOccurrence(ctx, tx.Tx, rule, automationMetricDigestCandidate{scheduledFor: now, date: now})
	mustAutomation(t, err)
	var status, reason string
	mustAutomation(t, tx.QueryRowContext(ctx, `SELECT status, reason_code FROM automation_runs`).Scan(&status, &reason))
	if !advanced || status != "failed" || reason != "metric_digest_recipient_unavailable" {
		t.Fatalf("advanced=%t status=%q reason=%q", advanced, status, reason)
	}
	mustAutomation(t, tx.Commit())
}
