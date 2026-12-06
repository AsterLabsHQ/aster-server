package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/crossspacekit"
)

type crossSpaceAssigneeRefill struct {
	nodeID, workflowID string
	revision           int64
	memberIDs          []string
}

func (refill *crossSpaceAssigneeRefill) matches(resource eventResource, data any, changes []RecordHistoryChange) bool {
	if refill == nil || resource.Revision != refill.revision || len(changes) != 0 {
		return false
	}
	details, ok := data.(map[string]any)
	if !ok || len(details) != 4 || details["nodeId"] != refill.nodeID || details["workflowId"] != refill.workflowID {
		return false
	}
	before, beforeOK := details["previousMemberIds"].([]string)
	members, membersOK := details["memberIds"].([]string)
	return beforeOK && len(before) == 0 && membersOK && len(members) > 0 && slices.Equal(members, refill.memberIDs)
}

type crossSpaceSyncRecord struct {
	link            crossSpaceLinkRecord
	projectRevision int64
	fields          map[string]Field
	workflow        ProjectWorkflow
}

func newCrossSpaceSyncAccess(tx *sql.Tx, actor Principal, projectID string, writing bool) recordAccess {
	return recordAccess{tx: tx, actor: actor, projectID: projectID, writing: writing,
		fieldAccess: make(map[string]map[string]recordFieldAccess), groupAccess: &recordGroupAccess{},
		formulaAccess: &recordFormulaAccess{}, roleDefaults: &recordRoleDefaultsSnapshot{}}
}

func loadCrossSpaceSyncRecord(ctx context.Context, access recordAccess, recordID string, endpoint CrossSpaceRelationEndpoint, fields bool) (crossSpaceSyncRecord, error) {
	var result crossSpaceSyncRecord
	if err := access.checkRecordVisibility(ctx, recordID, authzsql.Active); err != nil {
		return result, err
	}
	record, err := loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return result, err
	}
	if record.typeDisabled || record.flowKey == "" || !record.matches(endpoint) {
		return result, invisibleRecord()
	}
	err = access.tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision,0) FROM projects
		WHERE tenant_id=$1 AND id=$2 AND space_id=$3`, access.actor.TenantID, access.projectID, endpoint.SpaceID).
		Scan(&result.projectRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return result, invisibleRecord()
	}
	if err != nil {
		return result, err
	}
	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID, access.projectID, result.projectRevision)
	if err != nil {
		return result, err
	}
	if endpoint.ProjectID != access.projectID {
		return result, invisibleRecord()
	}
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil || kind.Disabled || !slices.Contains(kind.WorkflowIDs, record.flowKey) {
		return result, invisibleRecord()
	}
	result.link = record
	if !fields {
		index := slices.IndexFunc(definition.Workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == record.flowKey })
		if index < 0 {
			return result, invisibleRecord()
		}
		result.workflow = definition.Workflows[index]
		return result, nil
	}
	policies, err := access.fieldPolicies(ctx, record.TypeID)
	if err != nil {
		return result, err
	}
	result.fields = projectTypeFields(definition, kind)
	for id, field := range result.fields {
		policy, exists := policies[id]
		if !exists || field.hasReadRestrictions() || field.hasWriteRestrictions() ||
			len(policy.read.roles)+len(policy.read.groups)+len(policy.write.roles)+len(policy.write.groups) != 0 {
			delete(result.fields, id)
		}
	}
	return result, nil
}

func readCrossSpaceSyncSource(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, fieldIDs []string) (map[string]json.RawMessage, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT jsonb_object_agg(value.key,value.value)
		FROM jsonb_each(r.attributes) value WHERE value.key=ANY($4::text[])), '{}'::jsonb)
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, job.TenantID, job.SourceProjectID,
		job.SourceRecordID, fieldIDs).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var values map[string]json.RawMessage
	err = json.Unmarshal(raw, &values)
	return values, err
}

func protectCrossSpaceSyncTarget(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, patch map[string]json.RawMessage) (map[string]json.RawMessage, bool, error) {
	payload, err := json.Marshal(patch)
	if err != nil {
		return nil, false, err
	}
	var raw []byte
	var edited bool
	err = tx.QueryRowContext(ctx, `WITH newer_edits AS (
		SELECT DISTINCT changes.item->>'fieldId' AS id FROM audit_events a
		CROSS JOIN LATERAL jsonb_array_elements(a.private_changes) changes(item)
		WHERE (a.tenant_id,a.project_id,a.resource_id)=($1,$2,$3::uuid::text) AND a.resource_type='work_item'
		AND a.event_type='work_item.updated' AND a.resource_revision>$4
		AND a.private_changes IS NOT NULL
		AND changes.item->>'field'='value' AND $5::jsonb ? (changes.item->>'fieldId')
	) SELECT COALESCE(jsonb_object_agg(proposed.key,proposed.value) FILTER (WHERE newer_edits.id IS NULL),'{}'::jsonb),
		count(newer_edits.id)>0 FROM records r CROSS JOIN jsonb_each($5::jsonb) proposed
		LEFT JOIN newer_edits ON newer_edits.id=proposed.key
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND COALESCE(r.attributes->proposed.key,'null'::jsonb) IS DISTINCT FROM proposed.value`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, job.TargetRevision, string(payload)).Scan(&raw, &edited)
	if err != nil {
		return nil, false, err
	}
	var guarded map[string]json.RawMessage
	err = json.Unmarshal(raw, &guarded)
	return guarded, edited, err
}

func crossSpaceSyncDomainStatus(err error) int {
	return crossspacekit.SyncDomainStatus(err)
}
