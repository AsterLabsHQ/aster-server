package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

func planDeliverableIncomplete() error {
	return conflict("plan_deliverable_incomplete", "请先完成要求的交付物")
}

const planDeliverableConclusionUnmetCode = "plan_deliverable_conclusion_unmet"

// r is the generated child and g is its binding. The current attempt for a
// reused node ID can only count in the child workflow the binding selected.
const currentPlanDeliverableConclusionPinSQL = `g.conclusion_node_id <> ''
	AND (r.flow_key,r.flow_config_revision,` + recordWorkflowEpochForRecordSQL + `)
		= (g.conclusion_workflow_id,g.conclusion_flow_config_revision,g.conclusion_workflow_epoch)`

func planDeliverableConclusionUnmet() error {
	return conflict(planDeliverableConclusionUnmetCode, "要求的交付物尚未给出符合要求的结论")
}

// planDeliverableConclusionIDs lists required bindings by the conclusion their deliverable must reach.
func planDeliverableConclusionIDs(plan *SpacePlanDeliverables, requirement string) []string {
	ids := []string{}
	if plan == nil {
		return ids
	}
	for _, definition := range plan.Generate {
		if definition.RequireCompletion && definition.RequireConclusion == requirement {
			ids = append(ids, definition.ID)
		}
	}
	return ids
}

func requiredPlanDeliverableIDs(plan *SpacePlanDeliverables) []string {
	if plan == nil {
		return nil
	}
	var ids []string
	for _, definition := range plan.Generate {
		if definition.RequireCompletion {
			ids = append(ids, definition.ID)
		}
	}
	return ids
}

// conditionalPlanDeliverableIDs lists required bindings that are generated only when their
// conditions matched. Such a binding gates completion only once it has been generated.
func conditionalPlanDeliverableIDs(plan *SpacePlanDeliverables) []string {
	if plan == nil {
		return []string{}
	}
	ids := []string{}
	for _, definition := range plan.Generate {
		if definition.RequireCompletion && len(definition.Conditions) > 0 {
			ids = append(ids, definition.ID)
		}
	}
	return ids
}

func requireTaskPlanDeliverablesCompleted(ctx context.Context, tx *sql.Tx, tenantID, projectID string, source Record) error {
	return requireTaskPlanDeliverablesCompletedWithStatuses(ctx, tx, tenantID, projectID, source, nil)
}

func requireTaskPlanDeliverablesCompletedWithStatuses(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	source Record, plannedCategories map[string]string) error {
	_, err := checkTaskPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, source, plannedCategories, false)
	return err
}

func checkTaskPlanDeliverablesCompleted(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	source Record, plannedCategories map[string]string, collectCause bool) (automationCause, error) {
	var configRevision int64
	err := tx.QueryRowContext(ctx, `SELECT r.config_revision FROM records r JOIN tasks t
		ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenantID, projectID, source.ID).Scan(&configRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return automationCause{}, nil
	}
	if err != nil {
		return automationCause{}, err
	}
	release, err := loadAdoptedSpaceRelease(ctx, tx, tenantID, projectID, configRevision)
	if err != nil || release == nil {
		return automationCause{}, err
	}
	index := slices.IndexFunc(release.Configuration.Types, func(kind SpaceType) bool { return kind.ID == source.TypeID })
	if index < 0 {
		return automationCause{}, nil
	}
	return checkPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, source, "", release.Configuration.Types[index].PlanDeliverables, plannedCategories, collectCause)
}

// Evaluate the pinned prerequisites even if the acting member cannot read a
// deliverable. The result exposes neither its identity nor the failed binding.
func requirePlanDeliverablesCompleted(ctx context.Context, tx *sql.Tx, tenantID, projectID string, source Record,
	nodeID string, plan *SpacePlanDeliverables) error {
	return requirePlanDeliverablesCompletedWithStatuses(ctx, tx, tenantID, projectID, source, nodeID, plan, nil)
}

func requirePlanDeliverablesCompletedWithStatuses(ctx context.Context, tx *sql.Tx, tenantID, projectID string, source Record,
	nodeID string, plan *SpacePlanDeliverables, plannedCategories map[string]string) error {
	_, err := checkPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, source, nodeID, plan, plannedCategories, false)
	return err
}

func checkPlanDeliverablesCompleted(ctx context.Context, tx *sql.Tx, tenantID, projectID string, source Record,
	nodeID string, plan *SpacePlanDeliverables, plannedCategories map[string]string, collectCause bool) (automationCause, error) {
	required := requiredPlanDeliverableIDs(plan)
	if len(required) == 0 {
		return automationCause{}, nil
	}
	defaults, err := json.Marshal(defaultWorkflow().Statuses)
	if err != nil {
		return automationCause{}, err
	}
	planned, err := json.Marshal(plannedCategories)
	if err != nil {
		return automationCause{}, err
	}
	var complete, concluded bool
	var cause automationCause
	// A generated row exists for a conditional binding only when its conditions matched. Deleted or
	// archived deliverables keep their row, so they still block like any unfinished requirement.
	err = tx.QueryRowContext(ctx, `WITH source AS (
		SELECT r.id, r.config_revision, r.flow_config_revision, r.flow_key,
			`+recordWorkflowEpochForRecordSQL+` AS workflow_epoch
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.deleted_at IS NULL
	), generated AS MATERIALIZED (
			SELECT g.binding_id, g.deliverable_id, g.conclusion_node_id, g.conclusion_workflow_id,
				g.conclusion_flow_config_revision, g.conclusion_workflow_epoch FROM source
			JOIN record_plan_generated_deliverables g ON (g.tenant_id,g.project_id,g.source_id)=($1,$2,source.id)
			WHERE g.source_node_id=$4 AND g.binding_id=ANY($5::text[])
				AND (($4='' AND g.source_config_revision=source.config_revision) OR
					($4<>'' AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
						=(source.flow_config_revision,source.flow_key,source.workflow_epoch)))
	), fulfilled AS MATERIALIZED (
			SELECT g.binding_id, origin.project_id, origin.run_id, CASE
				WHEN g.binding_id=ANY($10::text[]) THEN COALESCE(element.outcome IN ('passed','neutral'), false)
				WHEN g.binding_id=ANY($11::text[]) THEN COALESCE(element.outcome='passed', false)
				ELSE true END AS conclusion_met FROM generated g
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,g.deliverable_id)
			JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision)=(r.tenant_id,r.project_id,r.config_revision)
			LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
				=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
			LEFT JOIN LATERAL (`+automationStatusOriginSelectSQL("r", "$8::boolean")+`) origin ON true
			-- Only the conclusion node's current attempt counts, and only once it has completed:
			-- a blocked failure keeps that attempt active, and a rollback opens a new attempt.
			LEFT JOIN LATERAL (
				SELECT attempt.snapshot->'conclusion'->>'outcome' AS outcome FROM record_node_attempts attempt
				WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
						=(r.tenant_id,r.project_id,r.id,g.conclusion_node_id)
					AND `+currentPlanDeliverableConclusionPinSQL+`
					AND attempt.snapshot->>'state'='completed' AND jsonb_typeof(attempt.snapshot->'conclusion')='object'
			) element ON true
			WHERE r.archived_at IS NULL AND r.deleted_at IS NULL
				AND COALESCE($7::jsonb->>r.id::text, (SELECT status_definition->>'category'
					FROM jsonb_array_elements(`+pinnedRecordStatusesSQL("$6")+`) AS status_definition
					WHERE status_definition->>'id'=r.status LIMIT 1))='done'
	), first_origin AS (
		SELECT project_id, run_id FROM fulfilled WHERE run_id IS NOT NULL AND run_id<>''
		ORDER BY project_id COLLATE "C", run_id COLLATE "C" LIMIT 1
	)
	SELECT NOT EXISTS (SELECT 1 FROM unnest($5::text[]) required(binding_id)
		WHERE NOT EXISTS (SELECT 1 FROM fulfilled WHERE fulfilled.binding_id=required.binding_id)
			AND (required.binding_id <> ALL($9::text[]) OR EXISTS (SELECT 1 FROM generated WHERE generated.binding_id=required.binding_id))),
		NOT EXISTS (SELECT 1 FROM fulfilled WHERE NOT fulfilled.conclusion_met),
		COALESCE(first_origin.project_id,''), COALESCE(first_origin.run_id,'')
	FROM (SELECT 1) base LEFT JOIN first_origin ON true`, tenantID, projectID, source.ID, nodeID, required, string(defaults), string(planned),
		collectCause, conditionalPlanDeliverableIDs(plan), planDeliverableConclusionIDs(plan, PlanDeliverableConclusionNotFailed),
		planDeliverableConclusionIDs(plan, PlanDeliverableConclusionPassed)).
		Scan(&complete, &concluded, &cause.ProjectID, &cause.RunID)
	if err == nil && !complete {
		return automationCause{}, planDeliverableIncomplete()
	}
	if err == nil && !concluded {
		return automationCause{}, planDeliverableConclusionUnmet()
	}
	return cause, err
}
