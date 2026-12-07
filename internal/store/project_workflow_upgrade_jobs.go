package store

import (
	"context"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/authzsql"
)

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
