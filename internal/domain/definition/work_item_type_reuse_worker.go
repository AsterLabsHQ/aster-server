package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit"
)

const (
	workItemTypeReusePollInterval  = 20 * time.Second
	workItemTypeReuseRetryInterval = 30 * time.Second
	maxWorkItemTypeReuseFailures   = 10
)

// RunNextWorkItemTypeReuse processes one due link and pins both source and target
// revisions. Every definition write shares the status and claim transaction.
func (s *Service) RunNextWorkItemTypeReuse(ctx context.Context) (bool, error) {
	runtime, err := s.requireConfigRuntime()
	if err != nil {
		return false, err
	}
	var worked bool
	var returnErr error
	txErr := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var tenant, project, id string
		err := tx.QueryRowContext(ctx, `SELECT tenant_id,target_project_id,id FROM work_item_type_reuses
			WHERE state IN ('active','blocked') AND next_attempt_at<=clock_timestamp()
			ORDER BY next_attempt_at,id LIMIT 1`).Scan(&tenant, &project, &id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		scope := configScope{service: s, tx: tx, tenant: tenant, project: project, reuseWriteID: id}
		if err := lockTenantDirectory(ctx, tx, tenant, false); err != nil {
			return err
		}
		item, err := readWorkItemTypeReuse(ctx, scope, id, false)
		if err != nil {
			return err
		}
		if err := scope.lockWorkItemTypeReuseEndpoints(ctx, item); err != nil {
			return err
		}
		item, err = readWorkItemTypeReuse(ctx, scope, id, true)
		if err != nil {
			return err
		}
		if !item.dueAt.Valid || (item.State != "active" && item.State != "blocked") {
			return nil
		}
		var due bool
		if err := tx.QueryRowContext(ctx, `SELECT $1::timestamptz <= clock_timestamp()`, item.dueAt.Time).Scan(&due); err != nil {
			return err
		}
		if !due {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `SAVEPOINT apply_type_reuse`); err != nil {
			return err
		}
		subject, err := authz.NewMemberSubject(tenant, item.creator)
		if err != nil {
			return err
		}
		actor := Actor{Subject: subject}
		runCtx := definitionkit.WithWorkItemTypeReuseAudit(ctx, tx, tenant, project, item.creator, id)
		current, projectRole, authorityErr := manageProjectConfiguration(runCtx, tx, actor, project, true)
		next := item
		if authorityErr == nil {
			next, authorityErr = scope.applyWorkItemTypeReuse(runCtx, runtime, actor, item, current, projectRole)
		}
		if authorityErr == nil {
			next.consecutiveFailures = 0
			authorityErr = scope.updateWorkItemTypeReuseAttempt(runCtx, actor, item, next)
			if authorityErr == nil {
				worked = true
				return nil
			}
		}
		if _, rbErr := tx.ExecContext(runCtx, `ROLLBACK TO SAVEPOINT apply_type_reuse`); rbErr != nil {
			return errors.Join(authorityErr, rbErr)
		}
		var problem *Error
		errors.As(authorityErr, &problem)
		waitingForDraft := problem != nil && problem.Code == "work_item_type_reuse_local_draft"
		if waitingForDraft {
			next = item
			next.State = "blocked"
		} else {
			next = failedWorkItemTypeReuseAttempt(item)
		}
		if problem != nil {
			next.IssueCode = problem.Code
			authorityErr = nil
		}
		if err := scope.updateWorkItemTypeReuseAttempt(runCtx, actor, item, next); err != nil {
			// If an audit write failed, roll back the business operation and
			// record the delayed attempt independently so other links can run.
			if _, rollbackErr := tx.ExecContext(runCtx, `ROLLBACK TO SAVEPOINT apply_type_reuse`); rollbackErr != nil {
				return errors.Join(authorityErr, err, rollbackErr)
			}
			if waitingForDraft {
				next = failedWorkItemTypeReuseAttempt(item)
			}
			if delayErr := scope.persistWorkItemTypeReuseAttempt(runCtx, next, true); delayErr != nil {
				return errors.Join(authorityErr, err, delayErr)
			}
			worked = true
			returnErr = errors.Join(authorityErr, err)
			return nil
		}
		worked = true
		returnErr = authorityErr
		return nil
	})
	return worked, errors.Join(returnErr, txErr)
}

func failedWorkItemTypeReuseAttempt(item workItemTypeReuseState) workItemTypeReuseState {
	item.consecutiveFailures++
	item.State, item.IssueCode = "blocked", "work_item_type_reuse_retry"
	item.SyncStopped = item.consecutiveFailures >= maxWorkItemTypeReuseFailures
	if item.SyncStopped {
		item.IssueCode = "work_item_type_reuse_retry_exhausted"
	}
	return item
}

func (scope configScope) applyWorkItemTypeReuse(ctx context.Context, runtime ConfigRuntime, actor Actor, item workItemTypeReuseState,
	current int64, projectRole string,
) (workItemTypeReuseState, error) {
	if item.sourceApprover != "" {
		var targetSpace string
		if err := scope.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id,id)=($1,$2)`,
			scope.args()...).Scan(&targetSpace); err != nil {
			return item, err
		}
		if _, err := requireSpaceAdmin(ctx, scope.tx, actor, targetSpace, false); err != nil {
			return item, err
		}
		approverSubject, err := authz.NewMemberSubject(scope.tenant, item.sourceApprover)
		if err != nil {
			return item, err
		}
		approver := Actor{Subject: approverSubject}
		if err := requireTenantMember(ctx, scope.tx, approver); err != nil {
			return item, err
		}
		if _, err := requireSpaceAdmin(ctx, scope.tx, approver, item.SourceSpaceID, false); err != nil {
			return item, err
		}
	}
	_, sourceRevision, source, err := loadWorkItemTypeReuseSource(ctx, runtime, scope.tx, actor, item)
	if err != nil {
		return item, err
	}
	item.State, item.IssueCode = "active", ""
	if sourceRevision == item.SourceRevision {
		return item, nil
	}
	if err := scope.checkWorkItemTypeReuseCycle(ctx, item.SourceProjectID, source.Types); err != nil {
		return item, err
	}
	currentDefinition, err := loadProjectDefinition(ctx, scope.tx, scope.tenant, scope.project, current)
	if err != nil {
		return item, err
	}
	existingRows, err := scope.tx.QueryContext(ctx, `SELECT kind,source_id,local_id,local_key,claimed
		FROM work_item_type_reuse_components WHERE (tenant_id,target_project_id,reuse_id)=($1,$2,$3)`, scope.args(item.ID)...)
	existing, err := querySpaceRows(existingRows, err, scanWorkItemTypeReuseComponent)
	if err != nil {
		return item, err
	}
	definition, mappings, targetType, changed, err := runtime.PrepareWorkItemTypeReuseDefinition(
		ctx, scope.tx, scope.tenant, scope.project, currentDefinition, source, item.SourceTypeID, item.groupMappings, existing,
	)
	if err != nil {
		return item, err
	}
	if changed {
		revision, err := scope.workItemTypeReuseDraftRevision(ctx)
		if err != nil {
			return item, err
		}
		draft := ProjectDefinitionDraft{
			ProjectID:           scope.project,
			Revision:            revision + 1,
			BaseProjectRevision: current,
			Configuration:       definition,
		}
		preview := newProjectDefinitionPublishPreview(draft)
		plan, err := scope.planProjectDefinitionPublication(ctx, draft, preview, projectRole)
		if err != nil {
			return item, err
		}
		if len(preview.Issues) > 0 {
			return item, conflict(preview.Issues[0].Code, preview.Issues[0].Message)
		}
		if err := scope.persistProjectDefinitionDraft(ctx, &draft); err != nil {
			return item, err
		}
		if err := scope.persistProjectDefinition(ctx, actor, draft, plan, ""); err != nil {
			return item, err
		}
		if item.SourceRevision != 0 {
			automatic, err := scope.workItemTypeReuseAutoUpgradeRequested(ctx, runtime, item, sourceRevision, source)
			if err != nil {
				return item, err
			}
			if automatic {
				if err := scope.enqueueProjectWorkflowUpgrade(ctx, actor, plan.next.Revision, targetType); err != nil {
					return item, err
				}
			}
		}
		if err := scope.persistWorkItemTypeReuseComponents(ctx, item.ID, mappings); err != nil {
			return item, err
		}
		item.TargetProjectRevision = plan.next.Revision
	}
	item.SourceRevision, item.TargetTypeID = sourceRevision, targetType
	return item, nil
}

func (scope configScope) workItemTypeReuseAutoUpgradeRequested(ctx context.Context, runtime ConfigRuntime, item workItemTypeReuseState, revision int64,
	current ProjectDefinition,
) (bool, error) {
	var rows *sql.Rows
	var err error
	if item.SourceTemplateID != "" {
		rows, err = scope.tx.QueryContext(ctx, `SELECT snapshot,auto_upgrade_unfinished FROM project_template_revisions
			WHERE (tenant_id,template_id)=($1,$2) AND revision>$3 AND revision<=$4 ORDER BY revision DESC`,
			scope.tenant, item.SourceTemplateID, item.SourceRevision, revision)
	} else {
		rows, err = scope.tx.QueryContext(ctx, `SELECT definition, EXISTS(SELECT 1 FROM project_workflow_upgrade_jobs job
			WHERE (job.tenant_id,job.project_id,job.definition_revision)=(release.tenant_id,release.project_id,release.revision)
			AND (job.type_id IS NULL OR job.type_id=$5))
			FROM project_config_revisions release WHERE (tenant_id,project_id)=($1,$2)
			AND revision>$3 AND revision<=$4 AND `+projectDefinitionVersionSQL+` ORDER BY revision DESC`,
			scope.tenant, item.SourceProjectID, item.SourceRevision, revision, item.SourceTypeID)
	}
	if err != nil {
		return false, err
	}
	defer rows.Close()
	// A later unrelated release must not erase the choice made for this flow.
	// Stop at a different flow so an older opt-in cannot authorize its replacement.
	for rows.Next() {
		var raw []byte
		var requested bool
		if err := rows.Scan(&raw, &requested); err != nil {
			return false, err
		}
		var definition ProjectDefinition
		if item.SourceTemplateID != "" {
			contents, err := decodeProjectTemplateSnapshot(runtime, raw)
			if err != nil {
				return false, err
			}
			definition = contents.definition
		} else if err := json.Unmarshal(raw, &definition); err != nil {
			return false, err
		}
		same, err := sameTypeWorkflowUpgradeTarget(runtime, definition, current, item.SourceTypeID)
		if err != nil || !same {
			return false, err
		}
		if requested {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (scope configScope) updateWorkItemTypeReuseAttempt(ctx context.Context, actor Actor, previous, next workItemTypeReuseState) error {
	changed := previous.WorkItemTypeReuse != next.WorkItemTypeReuse
	if err := scope.persistWorkItemTypeReuseAttempt(ctx, next, changed); err != nil || !changed {
		return err
	}
	event := "project.type_reuse_synced"
	if next.State == "blocked" {
		event = "project.type_reuse_blocked"
	}
	return appendWorkItemTypeReuseEvent(ctx, scope, actor, event, next)
}

func (scope configScope) persistWorkItemTypeReuseAttempt(ctx context.Context, next workItemTypeReuseState, changed bool) error {
	delay := workItemTypeReusePollInterval
	if next.State == "blocked" {
		delay = workItemTypeReuseRetryInterval
	}
	var delayMillis any
	if !next.SyncStopped {
		delayMillis = delay.Milliseconds()
	}
	// A null delay stops scheduling until a relevant publication restarts the relation.
	_, err := scope.tx.ExecContext(ctx, `UPDATE work_item_type_reuses
		SET next_attempt_at=clock_timestamp()+$4::bigint*interval '1 millisecond', state=$5,
			last_issue_code=NULLIF($6,''), source_revision=$7, target_project_revision=$8, target_type_id=NULLIF($9,''),
			updated_at=CASE WHEN $10 THEN clock_timestamp() ELSE updated_at END, consecutive_failures=$11
		WHERE (tenant_id,target_project_id,id)=($1,$2,$3)`,
		scope.args(next.ID, delayMillis, next.State,
			next.IssueCode, next.SourceRevision, next.TargetProjectRevision, next.TargetTypeID, changed, next.consecutiveFailures)...)
	return err
}

func (scope configScope) persistWorkItemTypeReuseComponents(ctx context.Context, id string, components []ReuseComponentMapping) error {
	if _, err := scope.tx.ExecContext(ctx, `UPDATE work_item_type_reuse_components SET claimed=false
		WHERE (tenant_id,target_project_id,reuse_id)=($1,$2,$3) AND claimed`, scope.args(id)...); err != nil {
		return err
	}
	for _, component := range components {
		if _, err := scope.tx.ExecContext(ctx, `INSERT INTO work_item_type_reuse_components
			(tenant_id,target_project_id,reuse_id,kind,source_id,local_id,local_key,claimed)
			VALUES ($1,$2,$3,$4,$5,$6,$7,true) ON CONFLICT (tenant_id,target_project_id,reuse_id,kind,source_id)
			DO UPDATE SET claimed=true,local_id=excluded.local_id,local_key=excluded.local_key`,
			scope.args(id, component.Source.Kind, component.Source.ID, component.Local.ID, component.Key)...); err != nil {
			return err
		}
	}
	return nil
}

func (scope configScope) workItemTypeReuseDraftRevision(ctx context.Context) (int64, error) {
	var revision int64
	var published bool
	err := scope.tx.QueryRowContext(ctx, `SELECT draft.revision,
		EXISTS(SELECT 1 FROM project_config_revisions c
			WHERE (c.tenant_id,c.project_id,c.definition_draft_revision)=(draft.tenant_id,draft.project_id,draft.revision))
		FROM project_definition_drafts draft WHERE (draft.tenant_id,draft.project_id)=($1,$2)`,
		scope.args()...).Scan(&revision, &published)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err == nil && !published {
		return 0, conflict("work_item_type_reuse_local_draft", "项目存在未发布的定义草稿，复用更新将在草稿发布后继续")
	}
	return revision, err
}
