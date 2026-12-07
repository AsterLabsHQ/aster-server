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

	"ones.local/backend/internal/authz"
)

const maxWorkflowUpgradeAttempts = 10

func (s *Service) RunNextProjectWorkflowUpgrade(ctx context.Context) (bool, error) {
	runtime, err := s.requireConfigRuntime()
	if err != nil {
		return false, err
	}
	executor, err := s.requireWorkflowUpgrades()
	if err != nil {
		return false, err
	}
	var worked bool
	var returnErr error
	txErr := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope := configScope{service: s, tx: tx}
		var memberID, after, typeID string
		var target int64
		err := tx.QueryRowContext(ctx, `SELECT job.tenant_id,job.project_id,job.definition_revision,job.actor_member_id,
			COALESCE(job.last_record_id::text,''),COALESCE(job.type_id,'') FROM project_workflow_upgrade_jobs job
			JOIN active_projects project ON (project.tenant_id,project.id)=(job.tenant_id,job.project_id)
			WHERE job.state='pending' AND job.available_at<=clock_timestamp()
			ORDER BY job.available_at,job.created_at,job.tenant_id,job.project_id,job.definition_revision
			LIMIT 1 FOR UPDATE OF job SKIP LOCKED`).Scan(&scope.tenant, &scope.project, &target, &memberID, &after, &typeID)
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
		actor := Actor{Subject: subject, RequestID: "workflow-upgrade-" + strconv.FormatInt(target, 10)}
		if _, err := tx.ExecContext(ctx, "SAVEPOINT workflow_upgrade_batch"); err != nil {
			return err
		}
		if err := scope.processProjectWorkflowUpgrade(ctx, runtime, executor, actor, target, after, typeID); err != nil {
			jobErr := fmt.Errorf("project %s definition %d workflow upgrade: %w", scope.project, target, err)
			if _, rbErr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT workflow_upgrade_batch"); rbErr != nil {
				return errors.Join(jobErr, rbErr)
			}
			if _, updErr := tx.ExecContext(ctx, `UPDATE project_workflow_upgrade_jobs SET attempts=attempts+1,
				state=CASE WHEN attempts+1 >= $4 THEN 'blocked' ELSE 'pending' END,
				finished_at=CASE WHEN attempts+1 >= $4 THEN clock_timestamp() END,
				error_code=CASE WHEN attempts+1 >= $4 THEN 'workflow_upgrade_retry_exhausted' END,
				available_at=CASE WHEN attempts+1 >= $4 THEN available_at
					ELSE clock_timestamp()+make_interval(secs=>LEAST(300,1<<LEAST(attempts,9))) END
				WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, scope.args(target, maxWorkflowUpgradeAttempts)...); updErr != nil {
				return errors.Join(jobErr, updErr)
			}
			// Commit the retry/backoff update and report the batch error.
			returnErr = jobErr
			return nil
		}
		return nil
	})
	return worked, errors.Join(returnErr, txErr)
}

func (scope configScope) processProjectWorkflowUpgrade(ctx context.Context, runtime ConfigRuntime, executor WorkflowUpgradeBatchExecutor,
	actor Actor, target int64, after, typeID string,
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
		same, err := sameWorkflowUpgradeTarget(runtime, definition, latest, typeID)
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

func sameWorkflowUpgradeTarget(runtime ConfigRuntime, previous, latest ProjectDefinition, typeID string) (bool, error) {
	if typeID != "" {
		return sameTypeWorkflowUpgradeTarget(runtime, previous, latest, typeID)
	}
	for _, kind := range previous.Types {
		same, err := sameTypeWorkflowUpgradeTarget(runtime, previous, latest, kind.ID)
		if err != nil || !same {
			return false, err
		}
	}
	return true, nil
}

func sameTypeWorkflowUpgradeTarget(runtime ConfigRuntime, previous, latest ProjectDefinition, typeID string) (bool, error) {
	find := func(definition ProjectDefinition) (ProjectWorkItemType, bool) {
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
		oldFlow, err := runtime.BuildRecordFlowSnapshot(previous, before, id)
		if err != nil {
			return false, err
		}
		newFlow, err := runtime.BuildRecordFlowSnapshot(latest, after, id)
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
