package store

import "context"

// loadRecordNodeConclusionEvidence evaluates the pinned bindings without
// member visibility filters. Archiving a child does not detach its evidence.
func (access recordAccess) loadRecordNodeConclusionEvidence(ctx context.Context, recordID string,
	node ProjectWorkflowNode,
) (recordNodeConclusionEvidence, error) {
	var evidence recordNodeConclusionEvidence
	if !node.Conclusion.HasElementRules() {
		return evidence, nil
	}
	type element struct {
		required bool
		outcome  string
	}
	items, err := queryRows(ctx, access.tx, func(row scanner) (element, error) {
		var item element
		err := row.Scan(&item.required, &item.outcome)
		return item, err
	}, `WITH source AS (
		SELECT r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key,
			`+recordWorkflowEpochForRecordSQL+` AS workflow_epoch
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.deleted_at IS NULL
	)
	SELECT g.requires_completion, COALESCE(attempt.snapshot->'conclusion'->>'outcome','')
	FROM source
	JOIN record_plan_generated_deliverables g
		ON (g.tenant_id,g.project_id,g.source_id,g.source_node_id,g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
			=(source.tenant_id,source.project_id,source.id,$4,source.flow_config_revision,source.flow_key,source.workflow_epoch)
	LEFT JOIN records r ON (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.deliverable_id)
	LEFT JOIN record_node_attempts attempt
		ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
			=(r.tenant_id,r.project_id,r.id,g.conclusion_node_id)
		AND `+currentPlanDeliverableConclusionPinSQL+`
		AND (attempt.snapshot->>'state'='completed' OR (attempt.snapshot->>'state'='active'
			AND attempt.snapshot->'conclusion'->>'blocked'='true' AND attempt.snapshot->'conclusion'->>'outcome'='failed'))
	WHERE g.binding_state='attached' AND g.conclusion_node_id<>''
	ORDER BY g.binding_id`, access.actor.TenantID, access.projectID, recordID, node.ID)
	if err != nil {
		return evidence, err
	}
	for _, item := range items {
		evidence.addElementOutcome(item.outcome, item.required)
	}
	return evidence, nil
}
