package store

import (
	"context"
	"encoding/json"
)

const crossSpaceFlowPrerequisiteUnmetCode = "cross_space_flow_prerequisite_unmet"

func crossSpaceFlowPrerequisiteUnmet() error {
	return conflict(crossSpaceFlowPrerequisiteUnmetCode, "跨空间流程前置条件尚未满足")
}

type crossSpacePrerequisiteDefinition struct {
	Revision int64              `json:"revision"`
	Snapshot SpaceConfiguration `json:"snapshot"`
}

type crossSpacePrerequisiteOrigin struct {
	Ready               bool                `json:"ready"`
	Adopted             SpaceWorkflow       `json:"adopted"`
	Pinned              *recordFlowSnapshot `json:"pinned"`
	AutomationProjectID string              `json:"automationProjectId"`
	AutomationRunID     string              `json:"automationRunId"`
}

type crossSpacePrerequisiteSnapshot struct {
	RelationState                      string `json:"state"`
	SourceEndpoint, TargetEndpoint     CrossSpaceRelationEndpoint
	SourceDefinition, TargetDefinition crossSpacePrerequisiteDefinition
	Grant                              CrossSpaceFlowGrant            `json:"grant"`
	GrantWorkflows                     []CrossSpaceFlowWorkflow       `json:"grantWorkflows"`
	RuleGrantRevision                  int64                          `json:"ruleGrantRevision"`
	Rule                               CrossSpaceFlowRule             `json:"rule"`
	ReceiverAdopted                    SpaceWorkflow                  `json:"receiverAdopted"`
	ReceiverPinned                     *recordFlowSnapshot            `json:"receiverPinned"`
	Origins                            []crossSpacePrerequisiteOrigin `json:"origins"`
}

func (snapshot crossSpacePrerequisiteSnapshot) satisfied() bool {
	if snapshot.RelationState != crossSpaceRelationActive || !snapshot.Grant.Enabled ||
		snapshot.Grant.Revision != snapshot.RuleGrantRevision || len(snapshot.Origins) == 0 {
		return false
	}
	sourceKind, sourceErr := configuredSpaceType(snapshot.SourceDefinition.Snapshot, snapshot.SourceEndpoint.TypeID)
	targetKind, targetErr := configuredSpaceType(snapshot.TargetDefinition.Snapshot, snapshot.TargetEndpoint.TypeID)
	if sourceErr != nil || targetErr != nil {
		return false
	}
	sourceCatalog := projectCrossSpaceFlowCatalog(snapshot.SourceDefinition.Revision, snapshot.SourceDefinition.Snapshot, sourceKind, snapshot.SourceEndpoint)
	targetCatalog := projectCrossSpaceFlowCatalog(snapshot.TargetDefinition.Revision, snapshot.TargetDefinition.Snapshot, targetKind, snapshot.TargetEndpoint)
	grant := snapshot.Grant
	grant.Workflows = snapshot.GrantWorkflows
	if !crossSpaceFlowRuleValid(snapshot.Rule, grant, sourceCatalog, targetCatalog) {
		return false
	}
	target := snapshot.Rule.Target
	if !crossSpaceFlowPrerequisiteTargetAllowed(target, []CrossSpaceFlowWorkflow{
		projectCrossSpaceFlowPrerequisiteTarget(snapshot.ReceiverAdopted),
	}) || !crossSpaceFlowPrerequisiteTargetAllowed(target, []CrossSpaceFlowWorkflow{
		projectCrossSpaceFlowPrerequisiteTarget(crossSpaceFlowPinnedDefinition(snapshot.ReceiverPinned, target.WorkflowID)),
	}) {
		return false
	}
	for _, origin := range snapshot.Origins {
		if !origin.Ready || !crossSpaceFlowRuleSourceAllowed(snapshot.Rule, []CrossSpaceFlowWorkflow{
			projectCrossSpaceFlowWorkflow(origin.Adopted, false),
		}) || !crossSpaceFlowRuleSourceAllowed(snapshot.Rule, []CrossSpaceFlowWorkflow{
			projectCrossSpaceFlowWorkflow(crossSpaceFlowPinnedDefinition(origin.Pinned, snapshot.Rule.Source.WorkflowID), false),
		}) {
			return false
		}
	}
	return true
}

func requireCrossSpaceFlowPrerequisites(ctx context.Context, access recordAccess, recordID string, target CrossSpaceFlowTarget) error {
	_, err := checkCrossSpaceFlowPrerequisites(ctx, access, recordID, target, false)
	return err
}

// Eligibility and provenance use the same MVCC snapshot. The receiver lock
// serializes its edge mutations; origins are read without taking other locks.
func checkCrossSpaceFlowPrerequisites(ctx context.Context, access recordAccess, recordID string, target CrossSpaceFlowTarget,
	collectCause bool) (automationCause, error) {
	rows, err := access.tx.QueryContext(ctx, crossSpaceFlowPrerequisitesSQL, access.actor.TenantID, access.projectID,
		recordID, target.FromStatusID, target.ToStatusID, target.NodeID, collectCause)
	if err != nil {
		return automationCause{}, err
	}
	defer rows.Close()
	var cause automationCause
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return automationCause{}, err
		}
		var snapshot crossSpacePrerequisiteSnapshot
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			return automationCause{}, err
		}
		if !snapshot.satisfied() {
			return automationCause{}, crossSpaceFlowPrerequisiteUnmet()
		}
		if collectCause {
			for _, origin := range snapshot.Origins {
				cause = mergeAutomationCause(cause, automationCause{ProjectID: origin.AutomationProjectID, RunID: origin.AutomationRunID})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return automationCause{}, err
	}
	return cause, nil
}

// The interpolated expressions are fixed SQL aliases supplied at construction.
func crossSpacePrerequisiteLatestSQL(spaceID, projectID, templateID string) string {
	return `SELECT revision, snapshot FROM (
		SELECT release.revision, release.snapshot FROM space_config_releases release
		WHERE release.tenant_id=$1 AND release.space_id=` + spaceID + ` AND ` + templateID + ` IS NULL AND ` + projectID + ` IS NULL
		UNION ALL
		SELECT release.revision, release.snapshot->'definition' FROM project_templates template
		JOIN project_template_revisions release ON (release.tenant_id,release.space_id,release.template_id,release.revision)
			=(template.tenant_id,template.space_id,template.id,template.current_revision)
		WHERE (template.tenant_id,template.space_id,template.id)=($1,` + spaceID + `,` + templateID + `) AND release.owns_definition
		UNION ALL
		SELECT release.revision, release.snapshot FROM project_definition_releases release
		WHERE (release.tenant_id,release.project_id,release.revision)=($1,` + projectID + `,
			cross_space_project_definition_revision($1,` + spaceID + `,` + projectID + `))
	) published ORDER BY revision DESC LIMIT 1`
}

func crossSpacePrerequisiteAdoptedSQL(projectID, projectRevision, endpointProjectID, templateID, typeID, workflowID string) string {
	return `SELECT workflow.item FROM project_config_revisions config
		LEFT JOIN space_config_releases native ON (native.tenant_id,native.space_id,native.revision)
			=(config.tenant_id,config.space_id,config.space_release_revision)
		LEFT JOIN project_template_revisions independent ON (independent.tenant_id,independent.space_id,independent.template_id,independent.revision)
			=(config.tenant_id,config.space_id,config.definition_template_id,config.definition_template_revision)
		LEFT JOIN project_definition_releases owned ON (owned.tenant_id,owned.project_id,owned.revision)
			=(config.tenant_id,config.project_id,config.definition_project_revision)
		CROSS JOIN LATERAL (SELECT COALESCE(native.snapshot, independent.snapshot->'definition', owned.snapshot) AS data) adopted
		CROSS JOIN LATERAL jsonb_array_elements(adopted.data->'types') kind(item)
		CROSS JOIN LATERAL jsonb_array_elements(adopted.data->'workflows') workflow(item)
		WHERE (config.tenant_id,config.project_id,config.revision)=($1,` + projectID + `,` + projectRevision + `)
		AND cross_space_definition_matches_pin(` + endpointProjectID + `,` + templateID + `, config.project_id,
			config.definition_project_revision, config.definition_template_id, config.space_release_revision)
		AND kind.item->>'id'=` + typeID + ` AND COALESCE(kind.item->>'disabled','false')='false'
		AND kind.item->'workflowIds' ? (` + workflowID + `) AND workflow.item->>'id'=` + workflowID
}

var crossSpaceFlowPrerequisitesSQL = `WITH receiver AS MATERIALIZED (
	SELECT r.project_id, r.id, r.type_id, r.flow_key, project.space_id, project.current_config_revision,
		pin.definition_project_revision, pin.definition_template_id, pin.space_release_revision, flow.snapshot AS pinned_flow
	FROM records r JOIN projects project ON (project.tenant_id,project.id)=(r.tenant_id,r.project_id)
	JOIN project_config_revisions pin ON (pin.tenant_id,pin.project_id,pin.revision)=
		(r.tenant_id,r.project_id,COALESCE(r.flow_config_revision,r.config_revision))
	LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.archived_at IS NULL AND r.deleted_at IS NULL
), gates AS MATERIALIZED (
	SELECT receiver.*, relation.id AS relation_id, relation.state, direction.direction, direction.grant_enabled,
		direction.grant_revision, direction.grant_workflow_ids, direction.grant_workflows, direction.rule_grant_revision,
		ep.*, configured.rule
	FROM receiver JOIN cross_space_relations relation ON relation.tenant_id=$1
		AND (relation.source_space_id=receiver.space_id OR relation.target_space_id=receiver.space_id)
	JOIN cross_space_flow_directions direction ON (direction.tenant_id,direction.relation_id)=($1,relation.id)
	CROSS JOIN LATERAL (SELECT
		CASE WHEN direction.direction='source_to_target' THEN relation.source_space_id ELSE relation.target_space_id END AS origin_space,
		CASE WHEN direction.direction='source_to_target' THEN relation.source_type_id ELSE relation.target_type_id END AS origin_type,
		CASE WHEN direction.direction='source_to_target' THEN relation.source_project_id ELSE relation.target_project_id END AS origin_project,
		CASE WHEN direction.direction='source_to_target' THEN relation.source_template_id ELSE relation.target_template_id END AS origin_template,
		CASE WHEN direction.direction='source_to_target' THEN relation.source_workflow_ids ELSE relation.target_workflow_ids END AS origin_workflows,
		CASE WHEN direction.direction='source_to_target' THEN relation.target_space_id ELSE relation.source_space_id END AS target_space,
		CASE WHEN direction.direction='source_to_target' THEN relation.target_type_id ELSE relation.source_type_id END AS target_type,
		CASE WHEN direction.direction='source_to_target' THEN relation.target_project_id ELSE relation.source_project_id END AS target_project,
		CASE WHEN direction.direction='source_to_target' THEN relation.target_template_id ELSE relation.source_template_id END AS target_template,
		CASE WHEN direction.direction='source_to_target' THEN relation.target_workflow_ids ELSE relation.source_workflow_ids END AS target_workflows) ep
	CROSS JOIN LATERAL jsonb_array_elements(direction.rules) configured(rule)
	WHERE (ep.target_space,ep.target_type)=(receiver.space_id,receiver.type_id)
	AND cross_space_definition_matches_pin(ep.target_project, ep.target_template, receiver.project_id,
		receiver.definition_project_revision, receiver.definition_template_id, receiver.space_release_revision)
	AND direction.rule_enabled AND configured.rule->>'mode'='prerequisite'
	AND configured.rule#>>'{target,workflowId}'=receiver.flow_key
	AND (($6 <> '' AND configured.rule#>>'{target,nodeId}'=$6)
		OR ($6='' AND COALESCE(configured.rule#>>'{target,nodeId}','')=''
			AND (configured.rule#>>'{target,fromStatusId}',configured.rule#>>'{target,toStatusId}')=($4,$5)))
)
SELECT jsonb_build_object(
	'state', gate.state, 'rule', gate.rule, 'ruleGrantRevision', gate.rule_grant_revision,
	'grant', jsonb_build_object('enabled',gate.grant_enabled,'revision',gate.grant_revision,'workflowIds',gate.grant_workflow_ids),
	'grantWorkflows', gate.grant_workflows,
	'sourceEndpoint', jsonb_build_object('spaceId',gate.origin_space,'projectId',gate.origin_project,'templateId',gate.origin_template,'typeId',gate.origin_type,'workflowIds',gate.origin_workflows),
	'targetEndpoint', jsonb_build_object('spaceId',gate.target_space,'projectId',gate.target_project,'templateId',gate.target_template,'typeId',gate.target_type,'workflowIds',gate.target_workflows),
	'sourceDefinition', source_definition, 'targetDefinition', target_definition,
	'receiverPinned', gate.pinned_flow, 'receiverAdopted', receiver_adopted.item,
	'origins', origins.proofs)
FROM gates gate
LEFT JOIN LATERAL (` + crossSpacePrerequisiteLatestSQL("gate.origin_space", "gate.origin_project", "gate.origin_template") + `) source_definition ON true
LEFT JOIN LATERAL (` + crossSpacePrerequisiteLatestSQL("gate.target_space", "gate.target_project", "gate.target_template") + `) target_definition ON true
LEFT JOIN LATERAL (` + crossSpacePrerequisiteAdoptedSQL("gate.project_id", "gate.current_config_revision", "gate.target_project", "gate.target_template", "gate.target_type", "gate.flow_key") + `) receiver_adopted ON true
CROSS JOIN LATERAL (
	SELECT jsonb_agg(DISTINCT jsonb_build_object('ready', proof.ready,
		'adopted', CASE WHEN proof.ready THEN source_adopted.item END, 'pinned', CASE WHEN proof.ready THEN source_flow.snapshot END,
		'automationProjectId', CASE WHEN $7::boolean AND proof.ready THEN COALESCE(motion.cause_project_id, node_event.cause_project_id) END,
		'automationRunId', CASE WHEN $7::boolean AND proof.ready THEN COALESCE(motion.cause_run_id, node_event.cause_run_id) END)) AS proofs
	FROM (
		SELECT edge.source_project_id AS project_id, edge.source_record_id AS record_id
		FROM cross_space_record_links edge WHERE gate.direction='source_to_target'
		AND (edge.tenant_id,edge.relation_id,edge.target_project_id,edge.target_record_id)=($1,gate.relation_id,$2,$3)
		UNION ALL
		SELECT edge.target_project_id, edge.target_record_id
		FROM cross_space_record_links edge WHERE gate.direction='target_to_source'
		AND (edge.tenant_id,edge.relation_id,edge.source_project_id,edge.source_record_id)=($1,gate.relation_id,$2,$3)
	) edge
	LEFT JOIN records origin ON (origin.tenant_id,origin.project_id,origin.id)=($1,edge.project_id,edge.record_id)
	LEFT JOIN projects source_project ON (source_project.tenant_id,source_project.id)=($1,edge.project_id)
	LEFT JOIN project_config_revisions source_pin ON (source_pin.tenant_id,source_pin.project_id,source_pin.revision)=
		($1,edge.project_id,COALESCE(origin.flow_config_revision,origin.config_revision))
	LEFT JOIN project_record_flows source_flow ON (source_flow.tenant_id,source_flow.project_id,source_flow.config_revision,source_flow.type_id,source_flow.flow_key)
		=($1,edge.project_id,origin.flow_config_revision,origin.type_id,origin.flow_key)
	LEFT JOIN LATERAL (` + crossSpacePrerequisiteAdoptedSQL("edge.project_id", "source_project.current_config_revision", "gate.origin_project", "gate.origin_template", "gate.origin_type", "origin.flow_key") + `) source_adopted ON true
	CROSS JOIN LATERAL (SELECT (gate.rule#>'{source}') AS source) trigger_rule
	LEFT JOIN LATERAL (SELECT node.attempt, node.snapshot->>'state' AS state FROM record_node_attempts node
		WHERE (node.tenant_id,node.project_id,node.record_id,node.current_node_id)=($1,origin.project_id,origin.id,trigger_rule.source->>'nodeId')
		AND node.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true') attempt ON true
	LEFT JOIN LATERAL (
		SELECT status_event.id, ` + crossSpaceAuditAutomationCauseSQL("status_event") + `
		FROM audit_events status_event
		WHERE trigger_rule.source->>'kind'='status_transition'
			AND (status_event.tenant_id,status_event.project_id,status_event.resource_id)=($1,origin.project_id,origin.id::text)
			AND status_event.resource_type='work_item' AND status_event.event_type='work_item.status_changed'
			AND status_event.resource_revision=origin.status_entered_revision
			AND status_event.details->>'previousStatus'=trigger_rule.source->>'fromStatusId'
			AND status_event.details->>'status'=trigger_rule.source->>'toStatusId'
		ORDER BY status_event.id LIMIT 1
	) motion(id,cause_project_id,cause_run_id) ON true
	LEFT JOIN LATERAL (
		SELECT ` + crossSpaceAuditAutomationCauseSQL("node_audit") + `
		FROM audit_events node_audit
		WHERE $7::boolean AND (node_audit.tenant_id,node_audit.project_id,node_audit.resource_id)=($1,origin.project_id,origin.id::text)
			AND node_audit.resource_type='work_item'
			AND node_audit.event_type IN ('work_item.node_activated', 'work_item.node_completed')
			AND node_audit.event_type=CASE trigger_rule.source->>'kind'
				WHEN 'node_activated' THEN 'work_item.node_activated' WHEN 'node_completed' THEN 'work_item.node_completed' END
			AND node_audit.details->>'workflowId'=origin.flow_key
			AND node_audit.details->>'nodeId'=trigger_rule.source->>'nodeId'
			AND node_audit.details->>'attempt'=attempt.attempt::text
			AND NOT EXISTS (SELECT 1 FROM audit_events migration
				WHERE (migration.tenant_id,migration.project_id,migration.resource_id)=($1,origin.project_id,origin.id::text)
				AND migration.resource_type='work_item' AND migration.event_type='work_item.workflow_migrated'
				AND migration.resource_revision>node_audit.resource_revision)
		ORDER BY node_audit.resource_revision DESC, node_audit.id DESC LIMIT 1
	) node_event(cause_project_id,cause_run_id) ON true
	CROSS JOIN LATERAL (SELECT COALESCE(origin.id IS NOT NULL AND origin.archived_at IS NULL
		AND project_scope_is_active(source_project.tenant_id, source_project.id)
		AND source_project.space_id=gate.origin_space AND origin.type_id=gate.origin_type
		AND cross_space_definition_matches_pin(gate.origin_project, gate.origin_template, source_pin.project_id,
			source_pin.definition_project_revision, source_pin.definition_template_id, source_pin.space_release_revision)
		AND source_adopted.item IS NOT NULL AND source_flow.snapshot IS NOT NULL
		AND EXISTS (SELECT 1 FROM entity_types kind WHERE (kind.tenant_id,kind.project_id,kind.id)=($1,origin.project_id,origin.type_id)
			AND NOT kind.disabled)
		AND ` + recordVisibilitySQL("origin", "NULL::text", "false") + `
		AND CASE trigger_rule.source->>'kind'
			WHEN 'status_transition' THEN origin.status=trigger_rule.source->>'toStatusId' AND motion.id IS NOT NULL
			WHEN 'node_activated' THEN attempt.state IN ('active','completed')
			WHEN 'node_completed' THEN attempt.state='completed'
			ELSE false END, false) AS ready) proof
	WHERE origin.id IS NULL OR origin.flow_key=gate.rule#>>'{source,workflowId}'
) origins`
