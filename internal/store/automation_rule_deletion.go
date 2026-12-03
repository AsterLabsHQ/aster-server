package store

import (
	"context"
)

func (s *Store) DeleteAutomationRule(ctx context.Context, actor Principal, projectID, ruleID string, expectedRevision int64) error {
	if expectedRevision < 1 {
		return invalid("invalid_revision", "预期规则修订号须为正整数")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	configRevision, err := authorizeAutomationRuleManagement(ctx, tx, actor, projectID)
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
	if _, err := tx.ExecContext(ctx, `UPDATE notification_channel_deliveries d
		SET status='canceled',failure_reason='rule_deleted',finished_at=statement_timestamp(),
			next_attempt_at=NULL,lease_token=NULL,lease_expires_at=NULL
		FROM automation_runs run
		WHERE (run.tenant_id,run.project_id,run.rule_id)=($1,$2,$3)
			AND (d.tenant_id,d.project_id,d.run_id)=(run.tenant_id,run.project_id,run.id)
			AND d.status IN ('pending','retrying','leased')`, actor.TenantID, projectID, ruleID); err != nil {
		return err
	}
	rule.Enabled = false // The audit records the effective state; the last revision is immutable.
	if err := appendAutomationRuleConfigurationEvent(ctx, tx, actor, projectID, configRevision, 0, rule.AutomationRule,
		"automation.rule_deleted"); err != nil {
		return err
	}
	return tx.Commit()
}
