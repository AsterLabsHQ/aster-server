package store

import (
	"context"
	"time"
)

// RecordPlanPendingDateRules is an administrator-only plan projection.
type RecordPlanPendingDateRules struct {
	Since       time.Time               `json:"since"`
	NeedsReview bool                    `json:"needsReview"`
	Revision    PendingDateRuleRevision `json:"revision"`
}

func markRecordCreateDateRulesPending(ctx context.Context, access recordAccess, record Record) error {
	_, err := access.tx.ExecContext(ctx, `INSERT INTO record_plan_pending_date_rules
		(tenant_id,project_id,record_id,flow_config_revision,flow_key,binding_revision)
		SELECT record.tenant_id,record.project_id,record.id,record.flow_config_revision,record.flow_key,defaults.revision
		FROM records record JOIN project_cross_project_date_rule_bindings defaults
			ON (defaults.tenant_id,defaults.project_id)=(record.tenant_id,record.project_id)
		WHERE (record.tenant_id,record.project_id,record.id)=($1,$2,$3)
		ON CONFLICT (tenant_id,project_id,record_id) DO NOTHING`, access.actor.TenantID, access.projectID, record.ID)
	return err
}
