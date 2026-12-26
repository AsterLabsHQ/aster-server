package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func planDeliverableIncomplete() error {
	return planningmodel.PlanDeliverableIncomplete()
}

func planDeliverableConclusionUnmet() error {
	return planningmodel.PlanDeliverableConclusionUnmet()
}

func unconditionalRequiredPlanDeliverableIDs(plan *configmodel.ProjectPlanDeliverables) []string {
	if plan == nil {
		return nil
	}
	var ids []string
	for _, definition := range plan.Generate {
		if definition.RequireCompletion && len(definition.Conditions) == 0 {
			ids = append(ids, definition.ID)
		}
	}
	return ids
}

func checkTaskPlanDeliverablesCompleted(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	recordID, typeID string, plannedCategories map[string]string, collectCause bool) (automationmodel.Cause, error) {
	var configRevision int64
	err := tx.QueryRowContext(ctx, `SELECT r.config_revision FROM records r JOIN tasks t
		ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenantID, projectID, recordID).Scan(&configRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return automationmodel.Cause{}, nil
	}
	if err != nil {
		return automationmodel.Cause{}, err
	}
	definition, err := loadProjectDefinitionSnapshot(ctx, tx, tenantID, projectID, configRevision)
	if err != nil {
		return automationmodel.Cause{}, err
	}
	index := slices.IndexFunc(definition.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == typeID })
	if index < 0 {
		return automationmodel.Cause{}, nil
	}
	return checkPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, recordID, "", definition.Types[index].PlanDeliverables, plannedCategories, collectCause)
}

const deliverableAutomationStatusOriginSelectSQL = `SELECT COALESCE(audit.caused_by_automation_project_id, audit.project_id) AS project_id,
	COALESCE(audit.caused_by_automation_run_id, audit.actor_automation_run_id) AS run_id, 0 AS node_attempt
	FROM audit_events audit WHERE ($7::boolean)
	AND (audit.tenant_id, audit.project_id, audit.resource_id) = (r.tenant_id, r.project_id, r.id::text)
	AND audit.resource_type = 'work_item' AND r.archived_at IS NULL AND r.deleted_at IS NULL
	AND audit.event_type = 'work_item.status_changed' AND audit.resource_revision = r.status_entered_revision
	AND audit.details->>'status' = r.status
	ORDER BY audit.id LIMIT 1`

func checkPlanDeliverablesCompleted(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordID string,
	nodeID string, plan *configmodel.ProjectPlanDeliverables, plannedCategories map[string]string, collectCause bool) (automationmodel.Cause, error) {
	required := unconditionalRequiredPlanDeliverableIDs(plan)
	planned, err := json.Marshal(plannedCategories)
	if err != nil {
		return automationmodel.Cause{}, err
	}
	var complete, concluded bool
	var cause automationmodel.Cause
	err = tx.QueryRowContext(ctx, `WITH source AS (
		SELECT r.id, r.config_revision, r.flow_config_revision, r.flow_key,
			`+workitemtx.RecordWorkflowEpochForRecordSQL+` AS workflow_epoch
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.deleted_at IS NULL
	), generated AS MATERIALIZED (
			SELECT g.binding_id, g.deliverable_id, g.conclusion_node_id, g.conclusion_workflow_id,
				g.conclusion_flow_config_revision, g.conclusion_workflow_epoch, g.require_conclusion, g.binding_state FROM source
			JOIN record_plan_generated_deliverables g ON (g.tenant_id,g.project_id,g.source_id)=($1,$2,source.id)
			WHERE g.source_node_id=$4 AND (g.requires_completion OR g.binding_id=ANY($5::text[]))
				AND (($4='' AND g.source_config_revision=source.config_revision) OR
					($4<>'' AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
						=(source.flow_config_revision,source.flow_key,source.workflow_epoch)))
	), fulfilled AS MATERIALIZED (
			SELECT g.binding_id, origin.project_id, origin.run_id, CASE
				WHEN g.require_conclusion='not_failed' THEN COALESCE(element.outcome IN ('passed','neutral'), false)
				WHEN g.require_conclusion='passed' THEN COALESCE(element.outcome='passed', false)
				ELSE true END AS conclusion_met FROM generated g
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,g.deliverable_id)
			JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
				=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
			LEFT JOIN LATERAL (`+deliverableAutomationStatusOriginSelectSQL+`) origin ON true
			LEFT JOIN LATERAL (
				SELECT attempt.snapshot->'conclusion'->>'outcome' AS outcome FROM record_node_attempts attempt
				WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
						=(r.tenant_id,r.project_id,r.id,g.conclusion_node_id)
					AND `+currentPlanDeliverableConclusionPinSQL+`
					AND attempt.snapshot->>'state'='completed' AND jsonb_typeof(attempt.snapshot->'conclusion')='object'
			) element ON true
			WHERE g.binding_state='attached' AND r.archived_at IS NULL AND r.deleted_at IS NULL AND r.terminated_at IS NULL
				AND COALESCE($6::jsonb->>r.id::text, (SELECT status_definition->>'category'
					FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
					WHERE status_definition->>'id'=r.status LIMIT 1))='done'
	), first_origin AS (
		SELECT project_id, run_id FROM fulfilled WHERE run_id IS NOT NULL AND run_id<>''
		ORDER BY project_id COLLATE "C", run_id COLLATE "C" LIMIT 1
	)
	SELECT NOT EXISTS (SELECT 1 FROM unnest($5::text[]) required(binding_id)
		WHERE NOT EXISTS (SELECT 1 FROM generated WHERE generated.binding_id=required.binding_id))
		AND NOT EXISTS (SELECT 1 FROM generated WHERE generated.binding_state='attached'
			AND NOT EXISTS (SELECT 1 FROM fulfilled WHERE fulfilled.binding_id=generated.binding_id)),
		NOT EXISTS (SELECT 1 FROM fulfilled WHERE NOT fulfilled.conclusion_met),
		COALESCE(first_origin.project_id,''), COALESCE(first_origin.run_id,'')
	FROM (SELECT 1) base LEFT JOIN first_origin ON true`, tenantID, projectID, recordID, nodeID, required, string(planned), collectCause).
		Scan(&complete, &concluded, &cause.ProjectID, &cause.RunID)
	if err == nil && !complete {
		return automationmodel.Cause{}, planDeliverableIncomplete()
	}
	if err == nil && !concluded {
		return automationmodel.Cause{}, planDeliverableConclusionUnmet()
	}
	return cause, err
}
