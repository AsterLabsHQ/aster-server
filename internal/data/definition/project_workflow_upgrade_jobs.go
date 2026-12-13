package definition

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

func (s *Service) RunNextProjectWorkflowUpgrade(ctx context.Context) (bool, error) {
	executor, err := s.requireWorkflowUpgrades()
	if err != nil {
		return false, err
	}
	const queue = "workflow_upgrade"
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT job.tenant_id,job.project_id,job.definition_revision
		FROM project_workflow_upgrade_jobs job
		JOIN active_projects project ON (project.tenant_id,project.id)=(job.tenant_id,job.project_id)
		WHERE job.state='pending' AND job.available_at<=statement_timestamp()
		AND NOT EXISTS (SELECT 1 FROM background_job_leases lease
			WHERE (lease.queue_kind,lease.tenant_id,lease.scope_id,lease.job_key)=($1,job.tenant_id,job.project_id,job.definition_revision::text)
				AND (lease.blocked_at IS NOT NULL OR lease.available_at>statement_timestamp() OR lease.leased_until>statement_timestamp()))
		ORDER BY job.available_at,job.created_at,job.tenant_id,job.project_id,job.definition_revision LIMIT 16`, queue)
	if err != nil {
		return false, err
	}
	type candidate struct {
		key    jobs.Key
		target int64
	}
	candidates, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (candidate, error) {
		result := candidate{key: jobs.Key{Queue: queue}}
		err := row.Scan(&result.key.TenantID, &result.key.ScopeID, &result.target)
		result.key.ID = strconv.FormatInt(result.target, 10)
		return result, err
	})
	if err != nil {
		return false, err
	}
	store := jobs.NewStore(s.tx.DB(), jobs.Policy{RetryBase: time.Second, RetryLimit: 5 * time.Minute})
	for _, candidate := range candidates {
		lease, err := store.Claim(ctx, candidate.key)
		if err != nil {
			return false, err
		}
		if lease == nil {
			continue
		}
		worked, err := s.runClaimedWorkflowUpgrade(ctx, store, lease, candidate.key, candidate.target, executor)
		if worked || err != nil {
			return worked, err
		}
	}
	return false, nil
}

func (s *Service) runClaimedWorkflowUpgrade(ctx context.Context, store *jobs.Store, lease *jobs.Lease, key jobs.Key,
	target int64, executor WorkflowUpgradeBatchExecutor,
) (bool, error) {
	ctx, stop := store.KeepAlive(ctx, lease)
	defer func() {
		stop()
		settle, cancel := jobrunner.SettlementContext(ctx)
		defer cancel()
		_ = store.Release(settle, lease)
	}()
	var worked bool
	txErr := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope := configScope{service: s, tx: tx, tenant: key.TenantID, project: key.ScopeID}
		var memberID, after, typeID string
		err := tx.QueryRowContext(ctx, `SELECT job.actor_member_id,
			COALESCE(job.last_record_id::text,''),COALESCE(job.type_id,'') FROM project_workflow_upgrade_jobs job
			JOIN active_projects project ON (project.tenant_id,project.id)=(job.tenant_id,job.project_id)
			WHERE (job.tenant_id,job.project_id,job.definition_revision)=($1,$2,$3)
			AND job.state='pending' AND job.available_at<=statement_timestamp()
			FOR UPDATE OF job SKIP LOCKED`, scope.args(target)...).Scan(&memberID, &after, &typeID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		worked = true
		subject, err := authz.NewMemberSubject(scope.tenant, memberID)
		if err != nil {
			return err
		}
		actor := definitionbiz.Actor{Subject: subject, RequestID: "workflow-upgrade-" + key.ID}
		if err := scope.processProjectWorkflowUpgrade(ctx, executor, actor, target, after, typeID); err != nil {
			return err
		}
		return store.Complete(ctx, tx, lease)
	})
	if txErr == nil {
		return worked, nil
	}
	if errors.Is(txErr, jobs.ErrLeaseLost) {
		return false, nil
	}
	settle, cancel := jobrunner.SettlementContext(ctx)
	defer cancel()
	settleErr := s.tx.ReadWrite(settle, func(tx *sql.Tx) error {
		var exist bool
		err := tx.QueryRowContext(settle, `SELECT true FROM project_workflow_upgrade_jobs
			WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3) AND state='pending'
			FOR UPDATE`, key.TenantID, key.ScopeID, target).Scan(&exist)
		if errors.Is(err, sql.ErrNoRows) {
			return store.Complete(settle, tx, lease)
		}
		if err != nil {
			return err
		}
		failure, err := store.FailTx(settle, tx, lease, "workflow_upgrade_error")
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(settle, `UPDATE project_workflow_upgrade_jobs SET attempts=$4,
			state=CASE WHEN $6::boolean THEN 'blocked' ELSE 'pending' END,
			finished_at=CASE WHEN $6::boolean THEN clock_timestamp() END,
			error_code=CASE WHEN $6::boolean THEN 'workflow_upgrade_retry_exhausted' END,
			available_at=COALESCE($5::timestamptz,available_at)
			WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`,
			key.TenantID, key.ScopeID, target, failure.Attempt, failure.NextAttemptAt, failure.Blocked)
		return err
	})
	if errors.Is(settleErr, jobs.ErrLeaseLost) {
		return false, nil
	}
	return true, fmt.Errorf("project %s definition %d workflow upgrade: %w", key.ScopeID, target, errors.Join(txErr, settleErr))
}

func (scope configScope) processProjectWorkflowUpgrade(ctx context.Context, executor WorkflowUpgradeBatchExecutor,
	actor definitionbiz.Actor, target int64, after, typeID string,
) error {
	tx := scope.tx
	revision, role, err := manageProjectConfiguration(ctx, tx, actor, scope.project, true)
	if err == nil {
		err = requireTenantMember(ctx, tx, actor)
	}
	if err != nil {
		var domain *Error
		if !errors.As(err, &domain) {
			return err
		}
		return scope.finishProjectWorkflowUpgradeJob(ctx, target, "blocked", domain.Code)
	}
	currentDefinition, err := currentProjectDefinitionRevision(ctx, tx, scope.tenant, scope.project, revision)
	if err != nil {
		return err
	}
	definition, err := loadProjectDefinition(ctx, tx, scope.tenant, scope.project, target)
	if err != nil {
		return err
	}
	if currentDefinition != target {
		latest, err := loadProjectDefinition(ctx, tx, scope.tenant, scope.project, currentDefinition)
		if err != nil {
			return err
		}
		same, err := sameWorkflowUpgradeTarget(definition, latest, typeID)
		if err != nil {
			return err
		}
		if !same {
			return scope.finishProjectWorkflowUpgradeJob(ctx, target, "superseded", "")
		}
		definition = latest
	}
	batch, err := executor.RunWorkflowUpgradeBatch(ctx, tx, actor, scope.project, role, revision, target, after, typeID, definition)
	if err != nil {
		return err
	}
	if batch.CandidateCount == 0 {
		return scope.finishProjectWorkflowUpgradeJob(ctx, target, "finished", "")
	}
	for _, item := range batch.Outcomes {
		issues, err := json.Marshal(sliceOrEmpty(item.Issues))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_workflow_upgrade_results (tenant_id,project_id,definition_revision,record_id,status,issues)
			VALUES ($1,$2,$3,$4,$5,$6)`, scope.args(target, item.RecordID, item.Status, string(issues))...); err != nil {
			return err
		}
	}
	if batch.CandidateCount < batch.BatchLimit {
		return scope.finishProjectWorkflowUpgradeJob(ctx, target, "finished", "")
	}
	_, err = tx.ExecContext(ctx, `UPDATE project_workflow_upgrade_jobs SET last_record_id=$4,attempts=0,available_at=clock_timestamp()
		WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, scope.args(target, batch.LastRecordID)...)
	return err
}

func sameWorkflowUpgradeTarget(previous, latest definitionbiz.ProjectDefinition, typeID string) (bool, error) {
	if typeID != "" {
		return sameTypeWorkflowUpgradeTarget(previous, latest, typeID)
	}
	for _, kind := range previous.Types {
		same, err := sameTypeWorkflowUpgradeTarget(previous, latest, kind.ID)
		if err != nil || !same {
			return false, err
		}
	}
	return true, nil
}

func sameTypeWorkflowUpgradeTarget(previous, latest definitionbiz.ProjectDefinition, typeID string) (bool, error) {
	find := func(definition definitionbiz.ProjectDefinition) (ProjectWorkItemType, bool) {
		for _, kind := range definition.Types {
			if kind.ID == typeID {
				return kind, true
			}
		}
		return ProjectWorkItemType{}, false
	}
	before, exists := find(previous)
	after, stillExists := find(latest)
	if !exists || !stillExists || before.DefaultWorkflowID != after.DefaultWorkflowID || !slices.Equal(before.WorkflowIDs, after.WorkflowIDs) {
		return false, nil
	}
	workflows := before.WorkflowIDs
	if len(workflows) == 0 {
		workflows = []string{before.DefaultWorkflowID}
	}
	for _, id := range workflows {
		oldFlow, err := configengine.BuildRecordFlowSnapshot(previous, before, id)
		if err != nil {
			return false, err
		}
		newFlow, err := configengine.BuildRecordFlowSnapshot(latest, after, id)
		if err != nil || !bytes.Equal(oldFlow, newFlow) {
			return false, err
		}
	}
	return true, nil
}

func (scope configScope) finishProjectWorkflowUpgradeJob(ctx context.Context, revision int64, state, errorCode string) error {
	_, err := scope.tx.ExecContext(ctx, `UPDATE project_workflow_upgrade_jobs SET state=$4,finished_at=clock_timestamp(),error_code=NULLIF($5,''),
		attempts=CASE WHEN $4='finished' THEN 0 ELSE attempts END
		WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, scope.args(revision, state, errorCode)...)
	return err
}
