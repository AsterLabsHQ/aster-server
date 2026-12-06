package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/google/uuid"

	"ones.local/backend/internal/authzsql"
)

const maxWorkflowUpgradeAttempts = 10

type ProjectWorkflowUpgradeCounts struct {
	Eligible          int64 `json:"eligible"`
	NeedsConfirmation int64 `json:"needsConfirmation"`
	Completed         int64 `json:"completed"`
}

type ProjectWorkflowUpgradeStatus struct {
	DefinitionRevision int64                            `json:"definitionRevision"`
	State              string                           `json:"state"`
	ErrorCode          string                           `json:"errorCode,omitempty"`
	Upgraded           int64                            `json:"upgraded"`
	NeedsConfirmation  int64                            `json:"needsConfirmation"`
	Completed          int64                            `json:"completed"`
	Items              []RecordWorkflowMigrationOutcome `json:"items"`
	NextAfter          string                           `json:"nextAfter,omitempty"`
}

type workflowUpgradeCandidate struct {
	id, typeID, workflowID, statusID string
	flow                             recordFlowSnapshot
}

type workflowUpgradeFlowKey struct{ typeID, workflowID string }

func workflowUpgradeScope(scope configScope, actor Principal, definition ProjectDefinition, revision int64, role string,
	write bool) recordWorkflowMigrationScope {
	access := newRecordAccess(scope.tx, actor, scope.project)
	access.admin, access.projectEditor, access.writing = role == "admin", role == "editor", write
	return recordWorkflowMigrationScope{access: access, definition: definition, config: revision,
		kinds: indexBy(definition.Types, func(kind ProjectWorkItemType) string { return kind.ID }),
		flows: indexBy(definition.Workflows, func(flow ProjectWorkflow) string { return flow.ID })}
}

func listWorkflowUpgradeCandidates(ctx context.Context, scope recordWorkflowMigrationScope, targetRevision int64,
	after, typeID string) ([]workflowUpgradeCandidate, error) {
	access := scope.access
	return queryRows(ctx, access.tx, func(row scanner) (workflowUpgradeCandidate, error) {
		var item workflowUpgradeCandidate
		var snapshot []byte
		if err := row.Scan(&item.id, &item.typeID, &item.workflowID, &item.statusID, &snapshot); err != nil {
			return item, err
		}
		return item, json.Unmarshal(snapshot, &item.flow)
	}, `SELECT r.id,r.type_id,r.flow_key,r.status,flow.snapshot FROM records r
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.config_revision<$5 AND r.archived_at IS NULL
			AND r.id>COALESCE(NULLIF($6,'')::uuid,'00000000-0000-0000-0000-000000000000'::uuid)
			AND ($8='' OR r.type_id=$8)
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`
		ORDER BY r.id LIMIT $7`, access.actor.TenantID, access.projectID, access.memberID(), access.admin,
		targetRevision, after, maxRecordWorkflowMigrationBatch, typeID)
}

func assessWorkflowUpgradeCandidates(ctx context.Context, scope recordWorkflowMigrationScope, candidates []workflowUpgradeCandidate) (
	[]RecordWorkflowMigrationRecordInput, []RecordWorkflowMigrationOutcome, error,
) {
	targets := make(map[workflowUpgradeFlowKey]recordFlowSnapshot)
	selected := make([]RecordWorkflowMigrationRecordInput, 0, len(candidates))
	outcomes := make([]RecordWorkflowMigrationOutcome, 0)
	for _, candidate := range candidates {
		key := workflowUpgradeFlowKey{candidate.typeID, candidate.workflowID}
		kind, exists := scope.kinds[key.typeID]
		sameWorkflow := exists && (slices.Contains(kind.WorkflowIDs, key.workflowID) || key.workflowID == "" && kind.DefaultWorkflowID == "")
		var target recordFlowSnapshot
		if sameWorkflow {
			var cached bool
			if target, cached = targets[key]; !cached {
				var err error
				target, err = buildRecordFlow(scope.definition, kind, key.workflowID, defaultWorkflow())
				if err != nil {
					return nil, nil, err
				}
				targets[key] = target
			}
			if sameDefinition(candidate.flow, target) {
				continue
			}
		}
		if workflowStatusCategory(candidate.flow.Statuses, candidate.statusID) == "done" {
			outcomes = append(outcomes, RecordWorkflowMigrationOutcome{RecordID: candidate.id, Status: "completed", Issues: []ConfigurationIssue{}})
			continue
		}
		if !sameWorkflow {
			outcomes = append(outcomes, workflowUpgradeConfirmation(candidate.id, "workflow_migration_workflow_missing", "请选择目标流程"))
			continue
		}
		if !slices.ContainsFunc(target.Statuses, func(status WorkflowStatus) bool { return status.ID == candidate.statusID }) {
			outcomes = append(outcomes, workflowUpgradeConfirmation(candidate.id, "workflow_migration_status_missing", "请选择被移除状态的去向"))
			continue
		}
		if candidate.flow.NodeFlow != nil {
			current, err := loadRecordNodeState(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID,
				candidate.id, candidate.flow.NodeFlow.Nodes)
			if err != nil {
				return nil, nil, err
			}
			if target.NodeFlow == nil || workflowUpgradeRemovedActiveNode(current, target.NodeFlow.Nodes) {
				outcomes = append(outcomes, workflowUpgradeConfirmation(candidate.id, "workflow_migration_active_node_removed", "请选择被移除节点的去向"))
				continue
			}
		}
		selected = append(selected, RecordWorkflowMigrationRecordInput{RecordID: candidate.id, TargetWorkflowID: candidate.workflowID})
	}
	ids := make([]string, 0, len(selected))
	for _, item := range selected {
		ids = append(ids, item.RecordID)
	}
	revisions, err := scope.access.loadWorkItemRevisions(ctx, ids, authzsql.Active)
	if err != nil {
		return nil, nil, err
	}
	eligible := selected[:0]
	for _, item := range selected {
		if revision := revisions[item.RecordID]; revision != "" {
			item.ExpectedRevision = revision
			eligible = append(eligible, item)
		}
	}
	return eligible, outcomes, nil
}

func workflowUpgradeRemovedActiveNode(current recordNodeState, target []ProjectWorkflowNode) bool {
	ids := indexBy(target, func(node ProjectWorkflowNode) string { return node.ID })
	for id, index := range current.currentAttempts() {
		if current.Attempts[index].State == nodeActive && ids[id].ID == "" {
			return true
		}
	}
	return false
}

func workflowUpgradeConfirmation(id, code, message string) RecordWorkflowMigrationOutcome {
	return RecordWorkflowMigrationOutcome{RecordID: id, Status: "needs_confirmation",
		Issues: []ConfigurationIssue{{Code: code, Message: message}}}
}

func (scope configScope) countProjectWorkflowUpgrade(ctx context.Context, actor Principal, definition ProjectDefinition,
	revision int64, role string) (ProjectWorkflowUpgradeCounts, error) {
	runtime := workflowUpgradeScope(scope, actor, definition, revision, role, false)
	var counts ProjectWorkflowUpgradeCounts
	for after := ""; ; {
		candidates, err := listWorkflowUpgradeCandidates(ctx, runtime, revision, after, "")
		if err != nil || len(candidates) == 0 {
			return counts, err
		}
		selected, immediate, err := assessWorkflowUpgradeCandidates(ctx, runtime, candidates)
		if err != nil {
			return counts, err
		}
		for _, item := range immediate {
			switch item.Status {
			case "completed":
				counts.Completed++
			case "needs_confirmation":
				counts.NeedsConfirmation++
			}
		}
		if len(selected) > 0 {
			entries, err := planAutomaticWorkflowUpgrade(ctx, runtime, selected)
			if err != nil {
				return counts, err
			}
			for _, entry := range entries {
				if entry.canMigrate() {
					counts.Eligible++
				} else if len(entry.item.Issues) > 0 {
					counts.NeedsConfirmation++
				}
			}
		}
		after = candidates[len(candidates)-1].id
	}
}

func planAutomaticWorkflowUpgrade(ctx context.Context, runtime recordWorkflowMigrationScope,
	selected []RecordWorkflowMigrationRecordInput) ([]recordWorkflowMigrationEntry, error) {
	input := RecordWorkflowMigrationInput{ExpectedConfigRevision: runtime.config, Records: selected}
	_, entries, err := runtime.plan(ctx, input)
	if err != nil {
		return nil, err
	}
	recheckPredecessors := false
	for i := range entries {
		entry := &entries[i]
		if entry.canMigrate() && enteredRecordDone(entry.before, entry.after) {
			entry.issue("workflow_migration_auto_would_finish", "升级将使工作项完成，请先确认")
			recheckPredecessors = true
		}
	}
	if recheckPredecessors {
		if err := runtime.checkBatchPredecessors(ctx, input, entries); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func (scope configScope) enqueueProjectWorkflowUpgrade(ctx context.Context, actor Principal, revision int64, typeID string) error {
	return scope.exec(ctx, `INSERT INTO project_workflow_upgrade_jobs (tenant_id,project_id,definition_revision,actor_member_id,type_id)
		VALUES ($1,$2,$3,$4,NULLIF($5,''))`, revision, actor.MemberID, typeID)
}

func (s *Store) RunNextProjectWorkflowUpgrade(ctx context.Context) (bool, error) {
	ctx = s.withNotificationWriter(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	scope := configScope{tx: tx}
	var actor Principal
	var target int64
	var after, typeID string
	err = tx.QueryRowContext(ctx, `SELECT job.tenant_id,job.project_id,job.definition_revision,job.actor_member_id,
		COALESCE(job.last_record_id::text,''),COALESCE(job.type_id,'') FROM project_workflow_upgrade_jobs job
		JOIN active_projects project ON (project.tenant_id,project.id)=(job.tenant_id,job.project_id)
		WHERE job.state='pending' AND job.available_at<=clock_timestamp()
		ORDER BY job.available_at,job.created_at,job.tenant_id,job.project_id,job.definition_revision
		LIMIT 1 FOR UPDATE OF job SKIP LOCKED`).Scan(&scope.tenant, &scope.project, &target, &actor.MemberID, &after, &typeID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	actor.TenantID = scope.tenant
	actor.RequestID = "workflow-upgrade-" + strconv.FormatInt(target, 10)
	if _, err := tx.ExecContext(ctx, "SAVEPOINT workflow_upgrade_batch"); err != nil {
		return true, err
	}
	if err := scope.processProjectWorkflowUpgrade(ctx, actor, target, after, typeID); err != nil {
		jobErr := fmt.Errorf("project %s definition %d workflow upgrade: %w", scope.project, target, err)
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT workflow_upgrade_batch"); err != nil {
			return true, errors.Join(jobErr, err)
		}
		if err := scope.exec(ctx, `UPDATE project_workflow_upgrade_jobs SET attempts=attempts+1,
			state=CASE WHEN attempts+1 >= $4 THEN 'blocked' ELSE 'pending' END,
			finished_at=CASE WHEN attempts+1 >= $4 THEN clock_timestamp() END,
			error_code=CASE WHEN attempts+1 >= $4 THEN 'workflow_upgrade_retry_exhausted' END,
			available_at=CASE WHEN attempts+1 >= $4 THEN available_at
				ELSE clock_timestamp()+make_interval(secs=>LEAST(300,1<<LEAST(attempts,9))) END
			WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, target, maxWorkflowUpgradeAttempts); err != nil {
			return true, errors.Join(jobErr, err)
		}
		return true, errors.Join(jobErr, tx.Commit())
	}
	return true, tx.Commit()
}

func (scope configScope) processProjectWorkflowUpgrade(ctx context.Context, actor Principal, target int64, after, typeID string) error {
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
		return scope.finishProjectWorkflowUpgrade(ctx, target, "blocked", domain.Code)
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
			return scope.finishProjectWorkflowUpgrade(ctx, target, "superseded", "")
		}
		definition = latest
	}
	runtime := workflowUpgradeScope(scope, actor, definition, revision, role, true)
	candidates, err := listWorkflowUpgradeCandidates(ctx, runtime, target, after, typeID)
	if err != nil {
		return err
	}
	if len(candidates) == 0 {
		return scope.finishProjectWorkflowUpgrade(ctx, target, "finished", "")
	}
	selected, outcomes, err := assessWorkflowUpgradeCandidates(ctx, runtime, candidates)
	if err != nil {
		return err
	}
	if len(selected) > 0 {
		entries, err := planAutomaticWorkflowUpgrade(ctx, runtime, selected)
		if err != nil {
			return err
		}
		eligible := make([]recordWorkflowMigrationEntry, 0, len(entries))
		for _, entry := range entries {
			if entry.item.Action == "unchanged" && len(entry.item.Issues) == 0 {
				continue
			}
			item := RecordWorkflowMigrationOutcome{RecordID: entry.item.RecordID, Status: "needs_confirmation",
				Issues: sliceOrEmpty(entry.item.Issues)}
			if entry.canMigrate() {
				eligible = append(eligible, entry)
				item.Status = "upgraded"
			}
			outcomes = append(outcomes, item)
		}
		if len(eligible) != 0 {
			if _, err := runtime.apply(ctx, eligible); err != nil {
				return err
			}
		}
	}
	for _, item := range outcomes {
		issues, err := json.Marshal(sliceOrEmpty(item.Issues))
		if err != nil {
			return err
		}
		if err := scope.exec(ctx, `INSERT INTO project_workflow_upgrade_results (tenant_id,project_id,definition_revision,record_id,status,issues)
			VALUES ($1,$2,$3,$4,$5,$6)`, target, item.RecordID, item.Status, string(issues)); err != nil {
			return err
		}
	}
	if len(candidates) < maxRecordWorkflowMigrationBatch {
		return scope.finishProjectWorkflowUpgrade(ctx, target, "finished", "")
	}
	return scope.exec(ctx, `UPDATE project_workflow_upgrade_jobs SET last_record_id=$4,attempts=0,available_at=clock_timestamp()
		WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, target, candidates[len(candidates)-1].id)
}

func sameWorkflowUpgradeTarget(previous, latest ProjectDefinition, typeID string) (bool, error) {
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

func sameTypeWorkflowUpgradeTarget(previous, latest ProjectDefinition, typeID string) (bool, error) {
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
		oldFlow, err := buildRecordFlow(previous, before, id, defaultWorkflow())
		if err != nil {
			return false, err
		}
		newFlow, err := buildRecordFlow(latest, after, id, defaultWorkflow())
		if err != nil || !sameDefinition(oldFlow, newFlow) {
			return false, err
		}
	}
	return true, nil
}

func (scope configScope) finishProjectWorkflowUpgrade(ctx context.Context, revision int64, state, errorCode string) error {
	return scope.exec(ctx, `UPDATE project_workflow_upgrade_jobs SET state=$4,finished_at=clock_timestamp(),error_code=NULLIF($5,''),
		attempts=CASE WHEN $4='finished' THEN 0 ELSE attempts END
		WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, revision, state, errorCode)
}

func (s *Store) ProjectWorkflowUpgrade(ctx context.Context, actor Principal, projectID string, revision int64,
	after string, limit int) (ProjectWorkflowUpgradeStatus, error) {
	if revision <= 0 || limit < 1 || limit > 100 {
		return ProjectWorkflowUpgradeStatus{}, invalid("invalid_workflow_upgrade_query", "请提供有效的发布版本和分页大小")
	}
	if after != "" {
		id, err := uuid.Parse(after)
		if err != nil || id.Version() != 7 || id.String() != after {
			return ProjectWorkflowUpgradeStatus{}, invalid("invalid_workflow_upgrade_query", "请提供有效的工作项分页位置")
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectWorkflowUpgradeStatus{}, err
	}
	defer tx.Rollback()
	_, role, err := manageProjectConfiguration(ctx, tx, actor, projectID, false)
	if err != nil {
		return ProjectWorkflowUpgradeStatus{}, err
	}
	status := ProjectWorkflowUpgradeStatus{DefinitionRevision: revision, Items: []RecordWorkflowMigrationOutcome{}}
	err = tx.QueryRowContext(ctx, `SELECT state,COALESCE(error_code,'') FROM project_workflow_upgrade_jobs
		WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, actor.TenantID, projectID, revision).Scan(&status.State, &status.ErrorCode)
	if errors.Is(err, sql.ErrNoRows) {
		return status, missing("project_workflow_upgrade_not_found", "这个定义版本没有自动升级任务")
	}
	if err != nil {
		return status, err
	}
	scope := ` FROM project_workflow_upgrade_results outcome JOIN records r
		ON (r.tenant_id,r.project_id,r.id)=(outcome.tenant_id,outcome.project_id,outcome.record_id)
		WHERE (outcome.tenant_id,outcome.project_id,outcome.definition_revision)=($1,$2,$3)
		AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)
	args := []any{actor.TenantID, projectID, revision, actor.MemberID, role == "admin"}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE outcome.status='upgraded'),
		count(*) FILTER (WHERE outcome.status='needs_confirmation'),
		count(*) FILTER (WHERE outcome.status='completed')`+scope, args...).
		Scan(&status.Upgraded, &status.NeedsConfirmation, &status.Completed); err != nil {
		return status, err
	}
	items, err := queryRows(ctx, tx, func(row scanner) (RecordWorkflowMigrationOutcome, error) {
		var item RecordWorkflowMigrationOutcome
		var issues []byte
		if err := row.Scan(&item.RecordID, &item.Status, &issues); err != nil {
			return item, err
		}
		return item, json.Unmarshal(issues, &item.Issues)
	}, `SELECT outcome.record_id,outcome.status,outcome.issues`+scope+
		` AND outcome.record_id>COALESCE(NULLIF($6,'')::uuid,'00000000-0000-0000-0000-000000000000'::uuid)
		ORDER BY outcome.record_id LIMIT $7`, append(args, after, limit+1)...)
	if err != nil {
		return status, err
	}
	if len(items) > limit {
		items = items[:limit]
		status.NextAfter = items[len(items)-1].RecordID
	}
	if len(items) > 0 {
		status.Items = items
	}
	return status, tx.Commit()
}
