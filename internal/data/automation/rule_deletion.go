package automation

import (
	"context"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func (s *Service) DeleteAutomationRule(ctx context.Context, actor actor, projectID, ruleID string, expectedRevision int64) error {
	if expectedRevision < 1 {
		return invalid("invalid_revision", "预期规则修订号须为正整数")
	}
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	configRevision, err := s.collaborators.AuthorizeConfiguration(ctx, tx, actor, projectID, true)
	if err != nil {
		return err
	}
	rule, err := loadAutomationRule(ctx, tx, actor.TenantID, projectID, ruleID)
	if err != nil {
		return err
	}
	if rule.Revision != expectedRevision {
		return staleAutomationRule()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE automation_rules SET deleted_at=statement_timestamp(),deleted_by_member_id=$4
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, actor.TenantID, projectID, ruleID, actor.MemberID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE automation_collection_batches SET status='canceled',finished_at=statement_timestamp()
		WHERE (tenant_id,project_id,rule_id)=($1,$2,$3) AND status='running'`, actor.TenantID, projectID, ruleID); err != nil {
		return err
	}
	if s.notificationWriter.CancelRuleChannelDeliveries == nil {
		return errMissingNotificationWriter
	}
	if err := s.notificationWriter.CancelRuleChannelDeliveries(ctx, tx, actor.TenantID, projectID, ruleID); err != nil {
		return err
	}
	rule.Enabled = false // The audit records the effective state; the last revision is immutable.
	if err := s.appendAutomationRuleConfigurationEvent(ctx, tx, actor, projectID, configRevision, 0, rule.AutomationRule,
		"automation.rule_deleted"); err != nil {
		return err
	}
	return transaction.Commit()
}
