package workitem

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	crossSpaceSyncSucceeded = "succeeded"
	crossSpaceSyncSkipped   = "skipped"
	crossSpaceSyncFailed    = "failed"
)

// CrossSpaceEventReaders supplies only the snapshots needed to enqueue sync.
// Applying a claimed job additionally needs the worker's mutation callbacks.
func CrossSpaceEventReaders() crossspacetx.WorkerCollaborators {
	return crossspacetx.WorkerCollaborators{
		LoadSyncRecord:       loadCrossSpaceWorkerRecord,
		LoadPinnedWorkflow:   loadCrossSpaceWorkerPin,
		CaptureNodeSnapshot:  captureCrossSpaceWorkerNode,
		ChangedNodeSchedules: changedCrossSpaceNodeSchedules,
	}
}

func (s *Service) CrossSpaceWorkerCollaborators() crossspacetx.WorkerCollaborators {
	worker := CrossSpaceEventReaders()
	worker.RecoveredSinceEnqueue = crossSpaceWorkItemRecovered
	worker.TargetActionCheck = crossSpaceTargetActionCheck
	worker.CurrentSourceFields = currentCrossSpaceSyncSourceFields
	worker.ReadSourceFieldValues = readCrossSpaceSyncSource
	worker.GuardTargetFieldValues = protectCrossSpaceSyncTarget
	worker.PrepareFieldWrite = s.prepareCrossSpaceFieldWrite
	worker.MatchFlowOrigin = currentCrossSpaceFlowOrigin
	worker.MatchFlowTargetWake = currentCrossSpaceFlowTargetWake
	worker.EvaluateDeliverableWake = s.evaluateCrossSpaceDeliverableWake
	worker.TargetWorkflowMigrated = crossSpaceTargetWorkflowMigrated
	worker.TargetStatusCurrent = crossSpaceTargetStatusCurrent
	worker.PrepareNodeCompletion = s.prepareCrossSpaceNodeCompletion
	worker.PrepareStatusTransition = s.prepareCrossSpaceStatusTransition
	worker.MatchNodeSyncOrigin = matchesCrossSpaceNodeSyncOrigin
	worker.TargetNodeHistoryChanged = crossSpaceNodeSyncTargetHistoryChanged
	worker.WriteNodeAssignments = s.writeCrossSpaceWorkerAssignments
	return worker
}

func crossSpaceSystemActor(actor workitembiz.Actor, tenantID string) bool {
	return actor.IsSystem() && actor.SystemTenantID == tenantID && tenantID != ""
}

type crossSpaceAssigneeRefill struct {
	nodeID, workflowID string
	revision           int64
	memberIDs          []string
}

func (refill *crossSpaceAssigneeRefill) matches(resource ProjectEventResource, data any, changes []RecordHistoryChange) bool {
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
	fields          map[string]configmodel.Field
	workflow        configmodel.ProjectWorkflow
}

func newCrossSpaceSyncAccess(tx *sql.Tx, actor workitembiz.Actor, projectID string, writing bool) recordAccess {
	access := newRecordAccess(tx, actor, projectID)
	access.writing = writing
	return access
}

func loadCrossSpaceSyncRecord(ctx context.Context, access recordAccess, recordID string, endpoint crossspacemodel.CrossSpaceRelationEndpoint, fields bool) (crossSpaceSyncRecord, error) {
	var result crossSpaceSyncRecord
	if err := access.checkRecordVisibility(ctx, recordID, authzsql.Active); err != nil {
		return result, err
	}
	record, err := loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID, false)
	if err != nil {
		return result, err
	}
	if record.typeDisabled || record.flowKey == "" || !record.matches(endpoint) {
		return result, invisibleRecord()
	}
	err = access.tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision,0) FROM projects
		WHERE tenant_id=$1 AND id=$2 AND space_id=$3`, access.actor.TenantID(), access.projectID, endpoint.SpaceID).
		Scan(&result.projectRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return result, invisibleRecord()
	}
	if err != nil {
		return result, err
	}
	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID(), access.projectID, result.projectRevision)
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
		index := slices.IndexFunc(definition.Workflows, func(workflow configmodel.ProjectWorkflow) bool { return workflow.ID == record.flowKey })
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
		if !exists || field.HasReadRestrictions() || field.HasWriteRestrictions() ||
			len(policy.read.roles)+len(policy.read.groups)+len(policy.write.roles)+len(policy.write.groups) != 0 {
			delete(result.fields, id)
		}
	}
	return result, nil
}

func syncWorkerField(field configmodel.Field) crossspacemodel.SyncFieldValue {
	return crossspacemodel.SyncFieldValue{
		Kind:          field.Kind,
		ValidateValue: func(value json.RawMessage) error { return validateRecordFieldValue(field, value) },
	}
}

func loadCrossSpaceWorkerRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, endpoint crossspacemodel.CrossSpaceRelationEndpoint, fields, writing bool) (crossspacemodel.SyncRecord, error) {
	access := newCrossSpaceSyncAccess(tx, workitembiz.Actor{SystemTenantID: tenantID}, projectID, writing)
	record, err := loadCrossSpaceSyncRecord(ctx, access, recordID, endpoint, fields)
	if err != nil {
		return crossspacemodel.SyncRecord{}, err
	}
	result := crossspacemodel.SyncRecord{
		ID: record.link.ID, ProjectID: record.link.ProjectID, WorkflowID: record.link.flowKey,
		Status: record.link.Status, Revision: record.link.Revision, ProjectRevision: record.projectRevision,
	}
	if fields {
		result.Fields = make(map[string]crossspacemodel.SyncFieldValue, len(record.fields))
		for id, field := range record.fields {
			result.Fields[id] = syncWorkerField(field)
		}
	} else {
		result.AdoptedSource = configengine.ProjectCrossSpaceFlowWorkflow(record.workflow, false)
		result.AdoptedTarget = configengine.ProjectCrossSpaceFlowWorkflow(record.workflow, true)
		result.AdoptedPrerequisite = configengine.ProjectCrossSpaceFlowPrerequisiteTarget(record.workflow)
	}
	return result, nil
}

func crossSpaceCommandRecord(record crossspacemodel.SyncRecord) crossSpaceSyncRecord {
	return crossSpaceSyncRecord{
		link: crossSpaceLinkRecord{
			CrossSpaceRecordEndpoint: crossspacemodel.CrossSpaceRecordEndpoint{
				RecordLinkEndpoint: crossspacemodel.RecordLinkEndpoint{ID: record.ID, Status: record.Status, Revision: record.Revision},
				ProjectID:          record.ProjectID,
			},
			flowKey: record.WorkflowID,
		},
		projectRevision: record.ProjectRevision,
	}
}

func crossSpaceTargetActionCheck(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, transition bool) (func(context.Context) (bool, error), error) {
	access := newCrossSpaceSyncAccess(tx, workitembiz.Actor{SystemTenantID: job.TenantID}, job.TargetProjectID, true)
	action, err := access.loadRecordActionAccess(ctx, job.TargetRecordID)
	if err != nil {
		return nil, err
	}
	policy := action.policy.Update
	if transition {
		policy = action.policy.Transition
	}
	return func(ctx context.Context) (bool, error) {
		return action.allows(ctx, access, workitembiz.Record{ID: job.TargetRecordID}, policy, false)
	}, nil
}

func readCrossSpaceSyncSource(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, fieldIDs []string) (map[string]json.RawMessage, error) {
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

func protectCrossSpaceSyncTarget(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, patch map[string]json.RawMessage) (map[string]json.RawMessage, bool, error) {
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

func currentCrossSpaceSyncSourceFields(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT requested.id FROM unnest($6::text[]) requested(id)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)
		JOIN audit_events origin ON (origin.tenant_id, origin.project_id, origin.id) = ($1, $2, $4)
		WHERE r.revision >= $5 AND r.archived_at IS NULL AND r.deleted_at IS NULL
		AND origin.resource_type = 'work_item' AND origin.resource_id = r.id::text
		AND origin.event_type = 'work_item.updated' AND origin.resource_revision = $5
		AND EXISTS (SELECT 1 FROM jsonb_array_elements(origin.private_changes) change
			WHERE change->>'field' = 'value' AND change->>'fieldId' = requested.id
			AND change->'before' IS DISTINCT FROM change->'after'
			AND change->'after' = COALESCE(r.attributes->requested.id, 'null'::jsonb))
		AND NOT EXISTS (SELECT 1 FROM audit_events newer
			WHERE (newer.tenant_id, newer.project_id, newer.resource_id) = (r.tenant_id, r.project_id, r.id::text)
			AND newer.resource_type = 'work_item' AND newer.event_type = 'work_item.updated'
			AND newer.private_changes IS NOT NULL AND newer.resource_revision > $5
			AND newer.private_changes @> jsonb_build_array(jsonb_build_object('field', 'value', 'fieldId', requested.id)))
		ORDER BY requested.id COLLATE "C"`, job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceEventID,
		job.SourceRevision, job.FieldIDs)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var fieldID string
		err := row.Scan(&fieldID)
		return fieldID, err
	})
}

func crossSpaceWorkItemRecovered(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob) (bool, error) {
	var crossedRecovery bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r WHERE r.tenant_id=$1
		AND (((r.project_id,r.id)=($2,$3) AND r.recovered_revision>$4)
		OR ((r.project_id,r.id)=($5,$6) AND r.recovered_revision>$7)))`,
		job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceRevision, job.TargetProjectID, job.TargetRecordID, job.TargetRevision).
		Scan(&crossedRecovery)
	return crossedRecovery, err
}

func crossSpaceTargetWorkflowMigrated(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob) (bool, error) {
	var migrated bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM audit_events
		WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND resource_type='work_item'
		AND event_type='work_item.workflow_migrated' AND resource_revision>$4)`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, job.TargetRevision).Scan(&migrated)
	return migrated, err
}

func crossSpaceTargetStatusCurrent(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, transition crossspacemodel.CrossSpaceFlowTarget) (bool, error) {
	var unchanged bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)
		AND archived_at IS NULL AND deleted_at IS NULL AND status=$4 AND status_entered_revision <= $5)`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, transition.FromStatusID, job.TargetRevision).Scan(&unchanged)
	return unchanged, err
}

func loadCrossSpaceWorkerPin(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, workflowID, nodeID string) (crossspacemodel.SyncWorkflowProjection, error) {
	_, pin, err := recordWorkflowMigrationOrigin(ctx, tx, tenantID, projectID, recordID)
	if err != nil || pin == nil {
		return crossspacemodel.SyncWorkflowProjection{}, err
	}
	workflow := crossSpaceFlowPinnedDefinition(pin, workflowID)
	result := crossspacemodel.SyncWorkflowProjection{
		Present:            true,
		Source:             configengine.ProjectCrossSpaceFlowWorkflow(workflow, false),
		Target:             configengine.ProjectCrossSpaceFlowWorkflow(workflow, true),
		PrerequisiteTarget: configengine.ProjectCrossSpaceFlowPrerequisiteTarget(workflow),
	}
	if pin.NodeFlow != nil && nodeID != "" {
		result.DeliverableNode = slices.ContainsFunc(pin.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
			return node.ID == nodeID && node.AutoCompleteOnDeliverables
		})
	}
	return result, nil
}

// --- Cross-space field write ---
type crossSpaceFieldWrite struct {
	tx             *sql.Tx
	job            crossspacemodel.SyncJob
	configRevision int64
	recordRevision int64
	values         map[string]json.RawMessage
}

func newCrossSpaceFieldWrite(tx *sql.Tx, job crossspacemodel.SyncJob, source, target crossSpaceSyncRecord,
	mappings []crossspacemodel.CrossSpaceSyncFieldMapping, values map[string]json.RawMessage,
) (crossSpaceFieldWrite, error) {
	if tx == nil || job.ID == "" || job.TenantID == "" || job.EdgeID == "" || job.RelationID == "" || job.SourceEventID == "" ||
		job.SourceProjectID == "" || job.TargetProjectID == "" || job.SourceProjectID == job.TargetProjectID ||
		job.SourceRecordID == "" || job.TargetRecordID == "" || job.GrantRevision < 1 || job.RuleRevision < 1 ||
		(job.Direction != crossspacemodel.CrossSpaceSyncSourceToTarget && job.Direction != crossspacemodel.CrossSpaceSyncTargetToSource) ||
		job.WorkflowRuleID != "" || job.NodeSync != nil || job.TargetNodeID != "" || job.TargetNodeAttempt != 0 ||
		(source.link.ProjectID != job.SourceProjectID || source.link.ID != job.SourceRecordID) ||
		(target.link.ProjectID != job.TargetProjectID || target.link.ID != job.TargetRecordID) ||
		job.SourceRevision < 1 || source.link.Revision < job.SourceRevision ||
		job.TargetRevision < 1 || target.link.Revision < job.TargetRevision || target.projectRevision < 1 || len(values) == 0 {
		return crossSpaceFieldWrite{}, crossSpaceSyncWriteDenied()
	}
	owned := make(map[string]json.RawMessage, len(values))
	for fieldID, value := range values {
		if !crossspacemodel.IsSyncFieldKind(target.fields[fieldID].Kind) || !json.Valid(value) ||
			!slices.ContainsFunc(mappings, func(mapping crossspacemodel.CrossSpaceSyncFieldMapping) bool {
				return mapping.TargetFieldID == fieldID && slices.Contains(job.FieldIDs, mapping.SourceFieldID)
			}) {
			return crossSpaceFieldWrite{}, crossSpaceSyncWriteDenied()
		}
		owned[fieldID] = bytes.Clone(value)
	}
	return crossSpaceFieldWrite{
		tx: tx, job: job, configRevision: target.projectRevision,
		recordRevision: target.link.Revision, values: owned,
	}, nil
}

func (write crossSpaceFieldWrite) matches(access recordAccess) bool {
	return write.tx != nil && write.tx == access.tx && write.job.ID != "" &&
		crossSpaceSystemActor(access.actor, write.job.TenantID) && write.job.TargetProjectID == access.projectID &&
		access.writing && !access.admin && !access.projectEditor
}

func (s *Service) prepareCrossSpaceFieldWrite(_ context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, source, target crossspacemodel.SyncRecord,
	mappings []crossspacemodel.CrossSpaceSyncFieldMapping, patch map[string]json.RawMessage,
) (func(context.Context) error, error) {
	targetRecord := crossSpaceCommandRecord(target)
	targetRecord.fields = make(map[string]configmodel.Field, len(target.Fields))
	for id, field := range target.Fields {
		targetRecord.fields[id] = configmodel.Field{Kind: field.Kind}
	}
	write, err := newCrossSpaceFieldWrite(tx, job, crossSpaceCommandRecord(source), targetRecord, mappings, patch)
	if err != nil {
		return nil, err
	}
	access := newCrossSpaceSyncAccess(tx, workitembiz.Actor{SystemTenantID: job.TenantID}, job.TargetProjectID, true)
	return func(ctx context.Context) error { return s.applyCrossSpaceFieldWrite(ctx, write, access) }, nil
}

func (s *Service) applyCrossSpaceFieldWrite(ctx context.Context, write crossSpaceFieldWrite, access recordAccess) error {
	if !write.matches(access) {
		return crossSpaceSyncWriteDenied()
	}
	tx, actor, projectID, recordID := write.tx, access.actor, access.projectID, write.job.TargetRecordID
	if err := access.requireVisible(ctx, recordID); err != nil {
		return err
	}
	before, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, recordID)
	if err != nil {
		return err
	}
	if before.Revision != write.recordRevision {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	action, err := access.loadRecordActionAccess(ctx, recordID)
	if err != nil {
		return err
	}
	if err := action.require(ctx, access, before, action.policy.Update, true); err != nil {
		return err
	}
	if err := requireRecordMutable(before); err != nil {
		return err
	}
	if err := access.checkFieldWrites(ctx, before, write.values); err != nil {
		return err
	}
	result := before
	result.Values, _, err = prepareRecordValues(ctx, tx, actor.TenantID(), projectID, write.configRevision,
		access.memberID(), before, recordUpdate{UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{Values: write.values}, generatedValues: true}, nil, nil, access.projectDefinitions, access.facts)
	if err != nil {
		return err
	}
	changed := changedRecordFields(before.Values, result.Values)
	if len(changed) == 0 {
		return nil
	}
	if write.job.SharedProjects {
		if err := fenceRelatedFieldAudience(ctx, access); err != nil {
			if errors.Is(err, errFieldsRequireExclusiveProject) {
				return crossspacemodel.ErrFieldSyncNeedsExclusiveProjects
			}
			return err
		}
	}
	for _, id := range changed {
		if _, ok := write.values[id]; !ok {
			return crossSpaceSyncWriteDenied()
		}
	}
	publications, err := s.publicationChecks(ctx, access, write.configRevision)
	if err != nil {
		return err
	}
	if publications != nil {
		if err := publications.RequireFields(ctx, write.configRevision, before, changed); err != nil {
			return err
		}
	}
	var plannedRefills map[string][]string
	if before.HasNodeFlow {
		plannedRefills, err = planRecordNodeAssigneeRefills(ctx, access, before, result, "", "")
		if err != nil {
			return err
		}
		if write.job.SharedProjects && len(plannedRefills) != 0 {
			return crossspacemodel.ErrFieldSyncNeedsExclusiveProjects
		}
	}
	attributes, err := json.Marshal(result.Values)
	if err != nil {
		return invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	result.Revision, err = (recordCommandWriter{effects: s.recordWrites}).UpdateActiveRecordAttributesTx(ctx, tx, actor.TenantID(), projectID, recordID, string(attributes), before.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return err
	}
	if err := s.syncRecordSearchText(ctx, tx, actor.TenantID(), projectID, result, false, changed); err != nil {
		return err
	}
	if err := claimRecordAttachments(ctx, tx, actor, projectID, result, changed); err != nil {
		return err
	}
	audit := &crossSpaceFieldAudit{
		tx: tx, tenantID: actor.TenantID(), projectID: projectID, jobID: write.job.ID,
		record: recordResource(result), changed: changed, changes: recordContentChanges(before, result, changed),
	}
	if err := s.writeEvent(ctx, tx, workitembiz.Actor{SystemTenantID: audit.tenantID}, audit.projectID,
		"work_item.updated", audit.record, map[string]any{"titleChanged": false, "fieldIds": changed}, audit.changes, audit, writtenRecord(projectID, result)); err != nil {
		return err
	}
	if len(plannedRefills) != 0 {
		refills, err := initializeRecordNodeAssignees(ctx, tx, actor.TenantID(), projectID, recordID, plannedRefills)
		if err != nil {
			return err
		}
		for _, nodeID := range slices.Sorted(maps.Keys(refills)) {
			members := refills[nodeID]
			audit.refill = &crossSpaceAssigneeRefill{nodeID: nodeID, workflowID: result.WorkflowID, revision: result.Revision, memberIDs: members}
			if err := s.writeEvent(ctx, tx, workitembiz.Actor{SystemTenantID: audit.tenantID}, audit.projectID,
				recordNodeAssigneesEvent, audit.record, workitemmodel.RecordNodeAssigneesChangedData(result.WorkflowID, nodeID, nil, members), nil, audit, writtenRecord(projectID, result)); err != nil {
				return err
			}
		}
	}
	return access.requireRecordAudienceAfterWrite(ctx, recordID)
}

// An applied field command can attest its exact content update and each roster
// it actually initialized. The receipt is used only to append project events.
type crossSpaceFieldAudit struct {
	tx                         *sql.Tx
	tenantID, projectID, jobID string
	record                     ProjectEventResource
	changed                    []string
	changes                    []RecordHistoryChange
	refill                     *crossSpaceAssigneeRefill
}

func (audit *crossSpaceFieldAudit) SyncJobID() string { return audit.jobID }

func (audit *crossSpaceFieldAudit) Matches(tx *sql.Tx, actor workitembiz.Actor, projectID, eventType string,
	resource ProjectEventResource, data any, changes []RecordHistoryChange, cause workitemmodel.AutomationCause,
) bool {
	if audit == nil || tx == nil || audit.tx != tx || audit.jobID == "" || audit.tenantID == "" ||
		!crossSpaceSystemActor(actor, audit.tenantID) || cause != (workitemmodel.AutomationCause{}) || audit.projectID != projectID ||
		resource != audit.record || resource.Type != "work_item" || resource.ID == "" || resource.Revision < 1 {
		return false
	}
	if audit.refill != nil {
		return eventType == recordNodeAssigneesEvent && audit.refill.matches(resource, data, changes)
	}
	details, ok := data.(map[string]any)
	if !ok || eventType != "work_item.updated" || len(details) != 2 || details["titleChanged"] != false || len(audit.changed) == 0 {
		return false
	}
	ids, ok := details["fieldIds"].([]string)
	return ok && slices.Equal(ids, audit.changed) && len(audit.changes) == len(audit.changed) &&
		slices.EqualFunc(changes, audit.changes, func(got, want RecordHistoryChange) bool {
			return got.Field == "value" && got.Field == want.Field && got.FieldID == want.FieldID &&
				bytes.Equal(got.Before, want.Before) && bytes.Equal(got.After, want.After)
		})
}

// --- Cross-space status transition ---
type crossSpaceStatusWrite struct {
	tx                       *sql.Tx
	job                      crossspacemodel.SyncJob
	workflowID, from, to     string
	configRevision, revision int64
	cause                    automationmodel.Cause
}

func newCrossSpaceStatusWrite(tx *sql.Tx, job crossspacemodel.SyncJob, edge crossspacemodel.CrossSpaceFlowTarget,
	target crossSpaceSyncRecord, cause automationmodel.Cause,
) (crossSpaceStatusWrite, error) {
	if tx == nil || job.ID == "" || job.TenantID == "" || job.RelationID == "" || job.EdgeID == "" ||
		job.WorkflowRuleID == "" || job.SourceEventID == "" || job.TargetEventID != "" ||
		job.SourceProjectID == "" || job.SourceRecordID == "" || job.SourceProjectID == job.TargetProjectID ||
		job.GrantRevision < 1 || job.RuleRevision < 1 || job.SourceRevision < 1 || job.TargetRevision < 1 ||
		(job.Direction != crossspacemodel.CrossSpaceSyncSourceToTarget && job.Direction != crossspacemodel.CrossSpaceSyncTargetToSource) ||
		job.NodeSync != nil || len(job.FieldIDs) != 0 || job.TargetNodeID != "" || job.TargetNodeAttempt != 0 ||
		job.TargetProjectID == "" || job.TargetRecordID == "" || job.TargetProjectID != target.link.ProjectID ||
		job.TargetRecordID != target.link.ID || target.link.Revision < job.TargetRevision || target.projectRevision < 1 ||
		edge.NodeID != "" || edge.WorkflowID == "" || edge.WorkflowID != target.link.flowKey ||
		edge.FromStatusID == "" || edge.ToStatusID == "" || edge.FromStatusID == edge.ToStatusID || edge.FromStatusID != target.link.Status {
		return crossSpaceStatusWrite{}, crossSpaceSyncWriteDenied()
	}
	return crossSpaceStatusWrite{
		tx: tx, job: job, workflowID: edge.WorkflowID, from: edge.FromStatusID, to: edge.ToStatusID,
		configRevision: target.projectRevision, revision: target.link.Revision, cause: cause,
	}, nil
}

func (s *Service) prepareCrossSpaceStatusTransition(_ context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, rule crossspacemodel.CrossSpaceFlowTarget,
	target crossspacemodel.SyncRecord, cause automationmodel.Cause,
) (func(context.Context) error, error) {
	command, err := newCrossSpaceStatusWrite(tx, job, rule, crossSpaceCommandRecord(target), cause)
	if err != nil {
		return nil, err
	}
	access := newCrossSpaceSyncAccess(tx, workitembiz.Actor{SystemTenantID: job.TenantID}, job.TargetProjectID, true)
	return func(ctx context.Context) error {
		configRev := command.configRevision
		status := command.to
		input := recordUpdate{UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{
			Status:                 &status,
			Revision:               command.revision,
			ExpectedConfigRevision: &configRev,
			CrossSpaceStatus: &workitemtx.CrossSpaceStatusWriteInput{
				Tx:             command.tx,
				JobID:          command.job.ID,
				TenantID:       command.job.TenantID,
				ProjectID:      command.job.TargetProjectID,
				RecordID:       command.job.TargetRecordID,
				WorkflowID:     command.workflowID,
				FromStatus:     command.from,
				ToStatus:       command.to,
				ConfigRevision: command.configRevision,
				Revision:       command.revision,
				Cause:          workitemmodel.AutomationCause{ProjectID: command.cause.ProjectID, RunID: command.cause.RunID},
			},
		}}
		_, err := s.updateRecordInTransaction(ctx, access, command.configRevision, command.job.TargetRecordID, input, false)
		return err
	}, nil
}

// --- Cross-space automatic node completion ---
type crossSpaceNodeCompletion struct {
	tx             *sql.Tx
	job            crossspacemodel.SyncJob
	workflowID     string
	node           recordNodeAttemptRef
	recordRevision int64
	cause          automationmodel.Cause
}

func newCrossSpaceNodeCompletion(tx *sql.Tx, job crossspacemodel.SyncJob, target crossspacemodel.CrossSpaceFlowTarget, record crossSpaceSyncRecord,
	cause automationmodel.Cause,
) (crossSpaceNodeCompletion, error) {
	if tx == nil || job.ID == "" || job.TenantID == "" || job.RelationID == "" || job.EdgeID == "" ||
		job.WorkflowRuleID == "" || (job.SourceEventID == "" && job.TargetEventID == "") ||
		job.SourceProjectID == "" || job.SourceRecordID == "" || job.SourceProjectID == job.TargetProjectID ||
		job.GrantRevision < 1 || job.RuleRevision < 1 || job.SourceRevision < 1 || job.TargetRevision < 1 ||
		(job.Direction != crossspacemodel.CrossSpaceSyncSourceToTarget && job.Direction != crossspacemodel.CrossSpaceSyncTargetToSource) ||
		job.NodeSync != nil || len(job.FieldIDs) != 0 || job.TargetNodeID == "" || job.TargetNodeAttempt < 1 ||
		job.TargetProjectID == "" || job.TargetRecordID == "" || job.TargetProjectID != record.link.ProjectID ||
		job.TargetRecordID != record.link.ID || record.link.Revision < job.TargetRevision ||
		target.NodeID != job.TargetNodeID || target.WorkflowID == "" || target.WorkflowID != record.link.flowKey ||
		target.FromStatusID != "" || target.ToStatusID != "" {
		return crossSpaceNodeCompletion{}, crossSpaceSyncWriteDenied()
	}
	return crossSpaceNodeCompletion{
		tx: tx, job: job, workflowID: target.WorkflowID, recordRevision: record.link.Revision, cause: cause,
		node: recordNodeAttemptRef{NodeID: job.TargetNodeID, Attempt: job.TargetNodeAttempt},
	}, nil
}

func (command crossSpaceNodeCompletion) matches(ctx context.Context, access recordAccess) bool {
	return command.tx != nil && command.tx == access.tx && command.job.ID != "" && command.job.TenantID != "" &&
		crossSpaceSystemActor(access.actor, command.job.TenantID) && automationtx.CauseFrom(ctx, access.tx, access.actor.TenantID()) == command.cause &&
		access.projectID == command.job.TargetProjectID && access.writing && !access.admin && !access.projectEditor
}

func (s *Service) prepareCrossSpaceNodeCompletion(_ context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, rule crossspacemodel.CrossSpaceFlowTarget,
	target crossspacemodel.SyncRecord, cause automationmodel.Cause,
) (func(context.Context) (bool, error), error) {
	command, err := newCrossSpaceNodeCompletion(tx, job, rule, crossSpaceCommandRecord(target), cause)
	if err != nil {
		return nil, err
	}
	access := newCrossSpaceSyncAccess(tx, workitembiz.Actor{SystemTenantID: job.TenantID}, job.TargetProjectID, true)
	return func(ctx context.Context) (bool, error) { return s.completeCrossSpaceNode(ctx, command, access) }, nil
}

func (s *Service) completeCrossSpaceNode(ctx context.Context, command crossSpaceNodeCompletion, access recordAccess) (bool, error) {
	if !command.matches(ctx, access) {
		return false, crossSpaceSyncWriteDenied()
	}
	tx, actor, projectID, recordID := access.tx, access.actor, access.projectID, command.job.TargetRecordID
	if err := access.requireVisible(ctx, recordID); err != nil {
		return false, err
	}
	before, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, recordID)
	if err != nil {
		return false, err
	}
	if before.WorkflowID != command.workflowID || before.Revision != command.recordRevision {
		return false, conflict("node_attempt_conflict", "节点已进入别的流程版本或处理轮次")
	}
	action, err := access.loadRecordActionAccess(ctx, before.ID)
	if err != nil {
		return false, err
	}
	if err := action.require(ctx, access, before, action.policy.Transition, true); err != nil {
		return false, err
	}
	if err := requireRecordMutable(before); err != nil {
		return false, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID(), projectID, recordID)
	if err != nil {
		return false, err
	}
	nodeIndex := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ID == command.node.NodeID })
	if nodeIndex < 0 || flow.NodeFlow.Nodes[nodeIndex].AutoCompleteOnDeliverables || !configengine.CrossSpaceFlowAutomaticNode(flow.NodeFlow.Nodes[nodeIndex]) {
		return false, conflict("node_attempt_conflict", "此节点未配置为可联动的自动节点")
	}
	current := state.CurrentAttempts()
	index, exists := current[command.node.NodeID]
	if !exists || state.Attempts[index].Attempt != command.node.Attempt || state.Attempts[index].ArchivedByWorkflowMigration {
		return false, conflict("node_attempt_conflict", "节点已进入别的流程版本或处理轮次")
	}
	attempt := &state.Attempts[index]
	if attempt.State == nodeCompleted {
		return false, nil
	}
	if attempt.State != nodeActive || len(attempt.Votes) != 0 {
		return false, conflict("node_not_active", "只有进行中的自动节点可由联动完成")
	}
	startCause, err := s.checkRecordNodeCompletionStart(ctx, access, before, true)
	if err != nil {
		return false, err
	}
	var finishCause automationmodel.Cause
	if check := s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessors; check != nil {
		c, err := check(ctx, tx, actor.TenantID(), projectID, before.ID, command.node.NodeID, false, true, true)
		if err != nil {
			return false, err
		}
		finishCause = automationmodel.Cause{ProjectID: c.ProjectID, RunID: c.RunID}
	}
	spaceCause, err := checkCrossSpaceFlowPrerequisites(ctx, access, before.ID, crossspacemodel.CrossSpaceFlowTarget{NodeID: command.node.NodeID}, true)
	if err != nil {
		return false, err
	}
	var proofCause automationmodel.Cause
	if check := s.planningHooks.PlanDeliverableAndSchedule.CheckPlanDeliverablesCompleted; check != nil {
		c, err := check(ctx, tx, actor.TenantID(), projectID, before, command.node.NodeID, flow.NodeFlow.Nodes[nodeIndex].PlanDeliverables, true)
		if err != nil {
			return false, err
		}
		proofCause = automationmodel.Cause{ProjectID: c.ProjectID, RunID: c.RunID}
	}
	if err := s.requireReviewIssuesClosed(ctx, access, before.ID, flow.NodeFlow.Nodes[nodeIndex], attempt.Attempt); err != nil {
		return false, err
	}
	activationCause, err := recordNodeActivationAutomationCause(ctx, tx, actor.TenantID(), projectID, before, *attempt)
	if err != nil {
		return false, err
	}
	eventCause := automationtx.CauseFrom(ctx, tx, actor.TenantID())
	for _, cause := range []automationmodel.Cause{startCause, finishCause, spaceCause, proofCause, activationCause} {
		eventCause = automationmodel.MergeCause(eventCause, cause)
	}
	ctx = automationtx.WithCause(ctx, tx, actor.TenantID(), eventCause)
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	mutation := recordNodeMutation{
		record: before, openedFrom: len(state.Attempts), collectAutomationCause: true, crossSpaceCompletion: &command,
	}
	now := nodeActionTime()
	workitemmodel.FinishRecordNodeAttempt(attempt, graph.Outgoing[command.node.NodeID], before.Values, now)
	mutation.captureCompletion(attempt, false)
	if err := s.advanceRecordNodeStarts(ctx, tx, actor.TenantID(), projectID, before.ID, graph, &state, current, now, true); err != nil {
		return false, err
	}
	if err := s.commitRecordNodeMutation(ctx, access, before, flow, state, current, &mutation, true); err != nil {
		return false, err
	}
	systemActor := workitembiz.Actor{SystemTenantID: actor.TenantID()}
	ctx = automationtx.WithCause(ctx, tx, systemActor.TenantID(), mutation.automationCause)
	evidence := deliverableCauseEvidence{
		collectPrerequisiteCauses: true,
		inherited:                 completedRecordCause{tx: tx, tenantID: systemActor.TenantID(), projectID: projectID, recordID: recordID, cause: mutation.automationCause},
	}
	_, err = s.reconcileDeliverableNodesWithCauseEvidence(ctx, tx, systemActor, projectID, evidence, recordID)
	return err == nil, err
}

type crossSpaceNodeCompletionAudit struct {
	command    crossSpaceNodeCompletion
	record     ProjectEventResource
	successors []string
	activated  map[recordNodeAttemptRef]automationmodel.Cause
	from, to   string
	toCategory string
	cause      automationmodel.Cause
}

func (command crossSpaceNodeCompletion) completionAudit(before, after workitembiz.Record, state recordNodeState,
	mutation recordNodeMutation,
) (crossSpaceNodeCompletionAudit, error) {
	if before.ID != command.job.TargetRecordID || after.ID != before.ID || before.WorkflowID != command.workflowID ||
		after.WorkflowID != before.WorkflowID || before.Revision != command.recordRevision || after.Revision != before.Revision+1 ||
		mutation.openedFrom < 0 || mutation.openedFrom > len(state.Attempts) {
		return crossSpaceNodeCompletionAudit{}, crossSpaceSyncWriteDenied()
	}
	completed := slices.IndexFunc(state.Attempts[:mutation.openedFrom], func(attempt configmodel.RecordNodeAttempt) bool {
		return attempt.NodeID == command.node.NodeID && attempt.Attempt == command.node.Attempt &&
			attempt.State == nodeCompleted && !attempt.ArchivedByWorkflowMigration
	})
	if completed < 0 {
		return crossSpaceNodeCompletionAudit{}, crossSpaceSyncWriteDenied()
	}
	audit := crossSpaceNodeCompletionAudit{
		command: command, record: recordResource(after), successors: slices.Clone(state.Attempts[completed].SelectedSuccessorIDs),
		activated: make(map[recordNodeAttemptRef]automationmodel.Cause), from: before.Status, to: after.Status,
		toCategory: statusCategory(after.Workflow, after.Status), cause: mutation.automationCause,
	}
	for _, attempt := range state.Attempts[mutation.openedFrom:] {
		if attempt.State == nodeActive {
			audit.activated[recordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt}] =
				automationmodel.MergeCause(audit.cause, automationmodel.Cause{ProjectID: attempt.AutomationCause.ProjectID, RunID: attempt.AutomationCause.RunID})
		}
	}
	return audit, nil
}

func (audit crossSpaceNodeCompletionAudit) SyncJobID() string { return audit.command.job.ID }

func (audit crossSpaceNodeCompletionAudit) Matches(tx *sql.Tx, actor workitembiz.Actor, projectID, eventType string,
	resource ProjectEventResource, data any, changes []RecordHistoryChange, cause workitemmodel.AutomationCause,
) bool {
	job := audit.command.job
	fields, ok := data.(map[string]any)
	if !ok || tx == nil || tx != audit.command.tx || job.ID == "" || !crossSpaceSystemActor(actor, job.TenantID) ||
		projectID != job.TargetProjectID || resource != audit.record || resource.Type != "work_item" ||
		resource.ID != job.TargetRecordID || resource.Revision != audit.command.recordRevision+1 || len(changes) != 0 {
		return false
	}
	gotCause := automationmodel.Cause{ProjectID: cause.ProjectID, RunID: cause.RunID}
	switch eventType {
	case "work_item.node_completed":
		successors, ok := fields["selectedSuccessorIds"].([]string)
		return ok && len(fields) == 4 && fields["workflowId"] == audit.command.workflowID && fields["nodeId"] == audit.command.node.NodeID &&
			fields["attempt"] == audit.command.node.Attempt && slices.Equal(successors, audit.successors) && gotCause == audit.cause
	case "work_item.node_activated":
		nodeID, _ := fields["nodeId"].(string)
		attempt, _ := fields["attempt"].(int)
		expectedCause, known := audit.activated[recordNodeAttemptRef{NodeID: nodeID, Attempt: attempt}]
		return known && len(fields) == 3 && fields["workflowId"] == audit.command.workflowID && gotCause == expectedCause
	case "work_item.status_changed":
		if audit.from == audit.to || fields["previousStatus"] != audit.from || fields["status"] != audit.to || gotCause != audit.cause {
			return false
		}
		if audit.toCategory == "" {
			return len(fields) == 2
		}
		return len(fields) == 3 && fields["statusCategory"] == audit.toCategory
	default:
		return false
	}
}

func (s *Service) appendCrossSpaceNodeCompletionEvents(ctx context.Context, actor workitembiz.Actor, audit crossSpaceNodeCompletionAudit, rows workitemtx.EventRecords,
	attempts []configmodel.RecordNodeAttempt, completion map[string]any,
) error {
	appendEvent := func(ctx context.Context, eventType string, data map[string]any) error {
		return s.writeEvent(ctx, audit.command.tx, actor, audit.command.job.TargetProjectID, eventType,
			audit.record, data, nil, audit, rows)
	}
	if err := appendEvent(ctx, "work_item.node_completed", completion); err != nil {
		return err
	}
	for _, attempt := range attempts {
		if attempt.State == nodeActive {
			cause := automationmodel.MergeCause(automationtx.CauseFrom(ctx, audit.command.tx, actor.TenantID()),
				automationmodel.Cause{ProjectID: attempt.AutomationCause.ProjectID, RunID: attempt.AutomationCause.RunID})
			activationContext := automationtx.WithCause(ctx, audit.command.tx, actor.TenantID(), cause)
			if err := appendEvent(activationContext, "work_item.node_activated", map[string]any{
				"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": audit.command.workflowID,
			}); err != nil {
				return err
			}
		}
	}
	if audit.from != audit.to {
		data := map[string]any{"previousStatus": audit.from, "status": audit.to}
		if audit.toCategory != "" {
			data["statusCategory"] = audit.toCategory
		}
		return appendEvent(ctx, "work_item.status_changed", data)
	}
	return nil
}

// --- Cross-space flow origin & wake ---
func scanCrossSpaceAuditAutomationCause(row scanner) (bool, automationmodel.Cause, error) {
	var cause automationmodel.Cause
	err := row.Scan(&cause.ProjectID, &cause.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, automationmodel.Cause{}, nil
	}
	return err == nil, cause, err
}

const (
	crossSpaceOriginAuditCauseSQL = `COALESCE(origin.caused_by_automation_project_id,
		CASE WHEN origin.actor_automation_run_id IS NOT NULL THEN origin.project_id END, ''),
		COALESCE(origin.caused_by_automation_run_id, origin.actor_automation_run_id, '')`
	crossSpaceTriggerAuditCauseSQL = `COALESCE(trigger.caused_by_automation_project_id,
		CASE WHEN trigger.actor_automation_run_id IS NOT NULL THEN trigger.project_id END, ''),
		COALESCE(trigger.caused_by_automation_run_id, trigger.actor_automation_run_id, '')`
	crossSpaceFlowOriginBaseSQL = `SELECT ` + crossSpaceOriginAuditCauseSQL + ` FROM audit_events origin
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		WHERE (origin.tenant_id,origin.project_id,origin.resource_id,origin.id)=(r.tenant_id,r.project_id,r.id::text,$4)
		AND origin.resource_type='work_item' AND origin.resource_revision=$5
		AND (
			((origin.actor_member_id IS NOT NULL OR origin.actor_application_id IS NOT NULL)
				AND origin.actor_automation_run_id IS NULL AND origin.actor_cross_space_sync_job_id IS NULL)
			OR ($9 AND (
				origin.actor_cross_space_sync_job_id IS NOT NULL OR origin.actor_automation_run_id IS NOT NULL
				OR (((origin.event_type='work_item.node_activated' AND origin.request_id=$10) OR origin.request_id=$11)
					AND origin.actor_member_id IS NULL AND origin.actor_application_id IS NULL
					AND origin.actor_installation_id IS NULL))))
		AND r.archived_at IS NULL AND r.deleted_at IS NULL AND r.revision >= $5 AND r.flow_key=$6 `
)

func currentCrossSpaceFlowOrigin(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, rule crossspacemodel.CrossSpaceFlowRule) (bool, automationmodel.Cause, error) {
	source := rule.Source
	allowInternalWake := rule.Mode == crossspacemodel.CrossSpaceFlowPrerequisite && job.TargetNodeID != ""
	if source.Kind == crossspacemodel.CrossSpaceFlowStatusTransition {
		return scanCrossSpaceAuditAutomationCause(tx.QueryRowContext(ctx, crossSpaceFlowOriginBaseSQL+`AND origin.event_type='work_item.status_changed'
			AND origin.details->>'previousStatus'=$7 AND origin.details->>'status'=$8
			AND r.status=$8 AND r.status_entered_revision=$5`,
			job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceEventID, job.SourceRevision,
			source.WorkflowID, source.FromStatusID, source.ToStatusID, allowInternalWake, crossProjectNodeStartActorID, deliverableAutomaticNodeActorID))
	}
	eventType := "work_item.node_completed"
	if source.Kind == crossspacemodel.CrossSpaceFlowNodeActivated {
		eventType = "work_item.node_activated"
	}
	return scanCrossSpaceAuditAutomationCause(tx.QueryRowContext(ctx, crossSpaceFlowOriginBaseSQL+`AND origin.event_type=$7
		AND origin.details->>'workflowId'=$6 AND origin.details->>'nodeId'=$8
		AND EXISTS (SELECT 1 FROM record_node_attempts attempt
			WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)=($1,$2,$3,$8)
			AND to_jsonb(attempt.attempt)=origin.details->'attempt'
			AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
			AND (attempt.snapshot->>'state'='completed' OR ($7='work_item.node_activated' AND attempt.snapshot->>'state'='active')))
		AND NOT EXISTS (SELECT 1 FROM audit_events newer
			WHERE (newer.tenant_id,newer.project_id,newer.resource_id)=(r.tenant_id,r.project_id,r.id::text) AND newer.resource_type='work_item'
			AND newer.event_type='work_item.workflow_migrated' AND newer.resource_revision>$5)`,
		job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceEventID, job.SourceRevision,
		source.WorkflowID, eventType, source.NodeID, allowInternalWake, crossProjectNodeStartActorID, deliverableAutomaticNodeActorID))
}

func currentCrossSpaceFlowTargetWake(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, target crossspacemodel.CrossSpaceFlowTarget) (bool, automationmodel.Cause, error) {
	return scanCrossSpaceAuditAutomationCause(tx.QueryRowContext(ctx, `SELECT `+crossSpaceTriggerAuditCauseSQL+` FROM audit_events trigger
		WHERE (trigger.tenant_id,trigger.project_id,trigger.id)=($1,$2,$3)
		AND ((trigger.resource_type='work_item'
			AND trigger.resource_id=$4 AND trigger.resource_revision=$5
			AND trigger.details->>'workflowId'=$6 AND (trigger.event_type='work_item.workflow_migrated'
				OR (trigger.event_type='work_item.node_activated'
					AND (trigger.details->>'nodeId',trigger.details->'attempt')=($7,to_jsonb($8::integer)))))
		OR (trigger.resource_type='cross_space_link' AND trigger.event_type IN ('work_item.cross_space_linked','work_item.cross_space_unlinked')
			AND (($9='source_to_target' AND (trigger.details->>'targetProjectId',trigger.details->>'targetRecordId')=($2,$4))
				OR ($9='target_to_source' AND (trigger.details->>'sourceProjectId',trigger.details->>'sourceRecordId')=($2,$4))))
		OR (trigger.resource_type='work_item'
			AND trigger.event_type IN ('work_item.status_changed','work_item.workflow_migrated','work_item.archived','`+eventmodel.RecordTerminatedEvent+`','`+eventmodel.RecordDeletedEvent+`')
			AND EXISTS (SELECT 1 FROM record_review_issues receipt
				JOIN records r ON (r.tenant_id,r.project_id,r.id)=(receipt.tenant_id,receipt.project_id,receipt.source_record_id)
				JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(receipt.tenant_id,receipt.project_id,receipt.issue_record_id)
				WHERE (receipt.tenant_id,receipt.project_id,receipt.issue_record_id)
					=(trigger.tenant_id,trigger.project_id,parse_work_item_uuid(trigger.resource_id))
				AND receipt.source_record_id::text=$4 AND r.flow_key=$6 AND receipt.gate_node_id=$7
				AND receipt.gate_from_attempt<=$8 AND `+reviewtx.CurrentReviewIssueSourceSQL+` AND `+reviewtx.ReviewIssueClosedSQL+`)))`,
		job.TenantID, job.TargetProjectID, job.TargetEventID, job.TargetRecordID, job.TargetRevision,
		target.WorkflowID, job.TargetNodeID, job.TargetNodeAttempt, job.Direction))
}

func (s *Service) evaluateCrossSpaceDeliverableWake(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob) (bool, bool, error) {
	var current bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_node_attempts attempt
		WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)=($1,$2,$3,$4,$5)
			AND attempt.snapshot->>'state'='active'
			AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
			AND NOT EXISTS (SELECT 1 FROM audit_events migrated
				WHERE (migrated.tenant_id,migrated.project_id,migrated.resource_id)=
					(attempt.tenant_id,attempt.project_id,attempt.record_id::text)
					AND migrated.resource_type='work_item' AND migrated.event_type='work_item.workflow_migrated'
					AND migrated.resource_revision>$6))`, job.TenantID, job.TargetProjectID, job.TargetRecordID,
		job.TargetNodeID, job.TargetNodeAttempt, job.TargetRevision).Scan(&current)
	if err != nil {
		return false, false, err
	}
	if !current {
		return false, false, nil
	}
	evidence := deliverableCauseEvidence{collectPrerequisiteCauses: true}
	if _, err := s.reconcileDeliverableNodesWithCauseEvidence(ctx, tx, workitembiz.Actor{SystemTenantID: job.TenantID}, job.TargetProjectID, evidence, job.TargetRecordID); err != nil {
		return false, false, err
	}
	var completed bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_node_attempts attempt
		WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)=($1,$2,$3,$4,$5)
			AND attempt.snapshot->>'state'='completed')`, job.TenantID, job.TargetProjectID, job.TargetRecordID,
		job.TargetNodeID, job.TargetNodeAttempt).Scan(&completed)
	return current, completed, err
}

// --- Cross-space node assignment & schedule sync ---
type crossSpaceNodeSyncSnapshot struct {
	FlowRevision    int64                                        `json:"flowRevision"`
	Phase           string                                       `json:"phase"`
	Attempt         int                                          `json:"attempt"`
	MemberDigest    string                                       `json:"memberDigest"`
	ScheduleDigest  string                                       `json:"scheduleDigest,omitempty"`
	PlanRevision    int64                                        `json:"planRevision,omitempty"`
	RecordRevision  int64                                        `json:"-"`
	MemberIDs       []string                                     `json:"-"`
	Schedule        *Schedule                                    `json:"-"`
	Assignment      crossspacemodel.CrossSpaceNodeSyncAssignment `json:"-"`
	sourceNode      configmodel.ProjectWorkflowNode
	explicitMembers []string
}

type recordPlanNodeScheduleRow struct {
	NodeID   string   `json:"nodeId"`
	Schedule Schedule `json:"schedule"`
}

func loadRecordPlanNodeSchedules(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (int64, []recordPlanNodeScheduleRow, error) {
	var revision int64
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(plan.revision, 0),
		CASE WHEN plan.flow_config_revision = r.flow_config_revision AND plan.flow_key = r.flow_key
			THEN plan.node_schedules ELSE '[]'::jsonb END
	FROM records r LEFT JOIN LATERAL (
		SELECT revision, flow_config_revision, flow_key, node_schedules
		FROM record_plan_revisions
		WHERE tenant_id = r.tenant_id AND project_id = r.project_id AND record_id = r.id
		ORDER BY revision DESC LIMIT 1
	) plan ON true
	WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3`, tenantID, projectID, recordID).Scan(&revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, missing("record_not_found", "工作项不存在或无法访问")
	}
	if err != nil {
		return 0, nil, err
	}
	var nodes []recordPlanNodeScheduleRow
	if err := json.Unmarshal(raw, &nodes); err != nil {
		return 0, nil, err
	}
	return revision, nodes, nil
}

func captureCrossSpaceNodeSyncSnapshot(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	ref crossspacemodel.CrossSpaceNodeSyncNodeRef, targetRoleID string, includeSchedule, target bool,
) (crossSpaceNodeSyncSnapshot, error) {
	var snapshot crossSpaceNodeSyncSnapshot
	record, err := findFullRecord(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return snapshot, err
	}
	if record.WorkflowID != ref.WorkflowID || !record.HasNodeFlow {
		return snapshot, invisibleRecord()
	}
	if target {
		if err := requireRecordMutable(record); err != nil {
			return snapshot, err
		}
	}
	snapshot.RecordRevision = record.Revision
	revision, flow, err := recordWorkflowMigrationOrigin(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return snapshot, err
	}
	if revision < 1 || flow == nil || flow.NodeFlow == nil {
		return snapshot, invisibleRecord()
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ID == ref.NodeID })
	if index < 0 {
		return snapshot, invisibleRecord()
	}
	node := flow.NodeFlow.Nodes[index]
	if node.Restricted || node.Completion == automaticNodeCompletion {
		return snapshot, invisibleRecord()
	}
	snapshot.FlowRevision = revision
	snapshot.Phase = nodeInactive
	snapshot.Assignment = pinnedCrossSpaceNodeSyncAssignment(node, flow.Roles)
	if target {
		state, err := loadRecordNodeState(ctx, tx, tenantID, projectID, recordID, flow.NodeFlow.Nodes)
		if err != nil {
			return snapshot, err
		}
		current := state.CurrentAttempts()
		if index, exists := current[node.ID]; exists {
			snapshot.Phase = state.Attempts[index].State
			snapshot.Attempt = state.Attempts[index].Attempt
		} else {
			snapshot.Attempt = state.NextAttempt(node.ID) - 1
			if workitemmodel.RecordNodeWaitingForStart(*flow, state, current)[node.ID] {
				snapshot.Phase = nodeWaiting
			}
		}
		if !workitemmodel.RecordNodeAssigneePhaseEditable(node, record, *flow, snapshot.Phase, false) {
			return snapshot, invisibleRecord()
		}
	}

	var explicit []string
	if snapshot.Assignment.Mode != nodeAssigneeModeRoleLinked {
		if targetRoleID != "" {
			return snapshot, invisibleRecord()
		}
		sets, err := loadRecordNodeAssigneeSets(ctx, tx, tenantID, projectID, recordID)
		if err != nil {
			return snapshot, err
		}
		explicit = sets[node.ID]
	}
	switch {
	case target && snapshot.Assignment.Mode == nodeAssigneeModeRoleLinked:
		if !slices.Contains(workitemmodel.ActiveNodeAssigneeRoles(node, record), targetRoleID) {
			return snapshot, invisibleRecord()
		}
		snapshot.MemberIDs = record.RoleAssignments[targetRoleID]
	case target:
		snapshot.MemberIDs = explicit
	default:
		snapshot.sourceNode = node
		snapshot.explicitMembers = explicit
		members, _, err := resolveRecordNodeAssigneesWithReady(ctx, tx, tenantID, projectID, recordID, record.RoleAssignments, node, explicit)
		if err != nil {
			return snapshot, err
		}
		snapshot.MemberIDs = slices.Collect(maps.Keys(members))
	}
	snapshot.MemberIDs = append([]string{}, snapshot.MemberIDs...)
	slices.Sort(snapshot.MemberIDs)
	snapshot.MemberDigest, err = crossSpaceNodeSyncDigest(snapshot.MemberIDs)
	if err != nil || !includeSchedule {
		return snapshot, err
	}
	planRevision, nodeSchedules, err := loadRecordPlanNodeSchedules(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return snapshot, err
	}
	snapshot.PlanRevision = planRevision
	snapshot.Schedule = crossSpaceNodeSyncReadSchedule(nodeSchedules, node.ID)
	snapshot.ScheduleDigest, err = crossSpaceNodeSyncDigest(snapshot.Schedule)
	return snapshot, err
}

func pinnedCrossSpaceNodeSyncAssignment(node configmodel.ProjectWorkflowNode, roles []configmodel.ProjectRoleDefinition) crossspacemodel.CrossSpaceNodeSyncAssignment {
	assignment := crossspacemodel.CrossSpaceNodeSyncAssignment{Mode: node.AssigneeMode, Milestone: node.Milestone}
	for _, role := range roles {
		if slices.Contains(node.RoleIDs, role.ID) {
			assignment.Roles = append(assignment.Roles, crossspacemodel.CrossSpaceNodeSyncAssignmentRole{ID: role.ID, Multiple: role.Multiple})
		}
	}
	slices.SortFunc(assignment.Roles, func(a, b crossspacemodel.CrossSpaceNodeSyncAssignmentRole) int { return cmp.Compare(a.ID, b.ID) })
	return assignment
}

func crossSpaceNodeSyncReadSchedule(nodes []recordPlanNodeScheduleRow, nodeID string) *Schedule {
	for _, entry := range nodes {
		if entry.NodeID == nodeID {
			return &entry.Schedule
		}
	}
	return nil
}

func crossSpaceNodeSyncDigest(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func nodeSnapshotForWorker(value crossSpaceNodeSyncSnapshot) crossspacemodel.NodeSyncSnapshot {
	return crossspacemodel.NodeSyncSnapshot{
		FlowRevision: value.FlowRevision, Phase: value.Phase, Attempt: value.Attempt,
		MemberDigest: value.MemberDigest, ScheduleDigest: value.ScheduleDigest, PlanRevision: value.PlanRevision,
		RecordRevision: value.RecordRevision, MemberIDs: value.MemberIDs, Schedule: (*crossspacemodel.NodeSyncSchedule)(value.Schedule), Assignment: value.Assignment,
	}
}

func nodeSnapshotForCommand(value crossspacemodel.NodeSyncSnapshot) crossSpaceNodeSyncSnapshot {
	return crossSpaceNodeSyncSnapshot{
		FlowRevision: value.FlowRevision, Phase: value.Phase, Attempt: value.Attempt,
		MemberDigest: value.MemberDigest, ScheduleDigest: value.ScheduleDigest, PlanRevision: value.PlanRevision,
		RecordRevision: value.RecordRevision, MemberIDs: value.MemberIDs, Schedule: (*Schedule)(value.Schedule), Assignment: value.Assignment,
	}
}

func captureCrossSpaceWorkerNode(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	ref crossspacemodel.CrossSpaceNodeSyncNodeRef, roleID string, includeSchedule, target bool,
) (crossspacemodel.WorkerNodeSnapshot, error) {
	captured, err := captureCrossSpaceNodeSyncSnapshot(ctx, tx, tenantID, projectID, recordID, ref, roleID, includeSchedule, target)
	result := crossspacemodel.WorkerNodeSnapshot{NodeSyncSnapshot: nodeSnapshotForWorker(captured)}
	if err != nil || target {
		return result, err
	}
	result.PreviousMembersMatch = func(ctx context.Context, roles map[string][]string) (bool, error) {
		previous, _, err := resolveRecordNodeAssigneesWithReady(ctx, tx, tenantID, projectID, recordID, roles, captured.sourceNode, captured.explicitMembers)
		if err != nil || len(previous) != len(captured.MemberIDs) {
			return false, err
		}
		for _, member := range captured.MemberIDs {
			if !previous[member] {
				return false, nil
			}
		}
		return true, nil
	}
	return result, nil
}

func nodeSyncAssignmentRoleIDs(assignment crossspacemodel.CrossSpaceNodeSyncAssignment) []string {
	roles := make([]string, 0, len(assignment.Roles))
	for _, role := range assignment.Roles {
		roles = append(roles, role.ID)
	}
	return roles
}

func matchesCrossSpaceNodeSyncOrigin(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, rule crossspacemodel.CrossSpaceNodeSyncRule,
	assignment crossspacemodel.CrossSpaceNodeSyncAssignment,
) (bool, error) {
	var eventType string
	err := tx.QueryRowContext(ctx, `SELECT origin.event_type FROM audit_events origin
		WHERE (origin.tenant_id,origin.project_id,origin.resource_id,origin.id)=($1,$2,$3,$4)
		AND (origin.actor_member_id IS NOT NULL OR origin.actor_application_id IS NOT NULL)
		AND origin.actor_automation_run_id IS NULL AND origin.actor_cross_space_sync_job_id IS NULL
		AND ((origin.resource_type='work_item' AND origin.resource_revision=$5 AND (
			(origin.event_type='work_item.node_assignees_changed' AND $8 <> 'role_linked'
				AND origin.details->>'nodeId'=$6 AND origin.details->>'workflowId'=$7)
			OR (origin.event_type='work_item.roles_changed' AND $8 IN ('role_linked','role_scope')
				AND origin.details->'roleIds' ?| $9::text[])))
		OR ($10 AND origin.resource_type='work_item_plan' AND origin.event_type='work_item.plan_updated'
			AND origin.resource_revision=$11 AND origin.details->'recordRevision'=to_jsonb($5::bigint)))`,
		job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceEventID, job.SourceRevision,
		rule.Source.NodeID, rule.Source.WorkflowID, assignment.Mode, nodeSyncAssignmentRoleIDs(assignment),
		rule.Mode == crossspacemodel.CrossSpaceNodeSyncAssigneesAndSchedule, job.NodeSync.Source.PlanRevision).Scan(&eventType)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if eventType == "work_item.plan_updated" {
		nodes, err := changedCrossSpaceNodeSchedules(ctx, tx, job.TenantID, job.SourceProjectID, job.SourceRecordID, job.NodeSync.Source.PlanRevision)
		return nodes[rule.Source.NodeID], err
	}
	return true, nil
}

func crossSpaceNodeSyncTargetHistoryChanged(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob,
	rule crossspacemodel.CrossSpaceNodeSyncRule, before, after crossspacemodel.NodeSyncSnapshot,
) (bool, error) {
	roles := nodeSyncAssignmentRoleIDs(after.Assignment)
	if rule.TargetRoleID != "" {
		roles = []string{rule.TargetRoleID}
	}
	var changed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM audit_events
		WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND resource_type='work_item' AND resource_revision>$4
		AND (event_type='work_item.workflow_migrated'
			OR (event_type='work_item.node_assignees_changed' AND $6 <> 'role_linked' AND details->>'nodeId'=$5)
			OR (event_type='work_item.roles_changed' AND details->'roleIds' ?| $7::text[])
			OR (event_type='work_item.role_appearance_changed' AND
				(details->'activatedRoleIds' ?| $7::text[] OR details->'deactivatedRoleIds' ?| $7::text[]))))`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, job.TargetRevision, rule.Target.NodeID, after.Assignment.Mode, roles).Scan(&changed)
	if err != nil || changed || rule.Mode != crossspacemodel.CrossSpaceNodeSyncAssigneesAndSchedule || after.PlanRevision == before.PlanRevision {
		return changed, err
	}
	err = tx.QueryRowContext(ctx, `WITH baseline AS (
		SELECT entry->'schedule' AS schedule
		FROM record_plan_revisions p CROSS JOIN LATERAL jsonb_array_elements(p.node_schedules) entry
		WHERE (p.tenant_id,p.project_id,p.record_id,p.revision,p.flow_config_revision,p.flow_key)=($1,$2,$3,$4,$5,$6)
		AND entry->>'nodeId'=$7)
		SELECT EXISTS (SELECT 1 FROM record_plan_revisions p
		WHERE (p.tenant_id,p.project_id,p.record_id)=($1,$2,$3) AND p.revision>$4
		AND (SELECT entry->'schedule'
			FROM jsonb_array_elements(CASE WHEN (p.flow_config_revision,p.flow_key)=($5,$6)
				THEN p.node_schedules ELSE '[]'::jsonb END) entry
			WHERE entry->>'nodeId'=$7) IS DISTINCT FROM (SELECT schedule FROM baseline))`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, before.PlanRevision, before.FlowRevision, rule.Target.WorkflowID, rule.Target.NodeID).Scan(&changed)
	return changed, err
}

func changedCrossSpaceNodeSchedules(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	revision int64,
) (map[string]bool, error) {
	type planPin struct {
		revision int64
		nodes    []recordPlanNodeScheduleRow
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.revision, CASE WHEN p.flow_config_revision=r.flow_config_revision AND p.flow_key=r.flow_key
		THEN p.node_schedules ELSE '[]'::jsonb END
		FROM record_plan_revisions p JOIN records r
			ON (r.tenant_id,r.project_id,r.id)=(p.tenant_id,p.project_id,p.record_id)
		WHERE (p.tenant_id,p.project_id,p.record_id)=($1,$2,$3) AND p.revision<=$4
		ORDER BY p.revision DESC LIMIT 2`, tenantID, projectID, recordID, revision)
	pins, err := scanRows(rows, err, func(row scanner) (planPin, error) {
		var pin planPin
		var raw []byte
		if err := row.Scan(&pin.revision, &raw); err != nil {
			return pin, err
		}
		err := json.Unmarshal(raw, &pin.nodes)
		return pin, err
	})
	if err != nil || len(pins) == 0 || pins[0].revision != revision {
		return nil, err
	}
	var previous []recordPlanNodeScheduleRow
	if len(pins) > 1 {
		previous = pins[1].nodes
	}
	current := pins[0].nodes
	changed := make(map[string]bool)
	for _, node := range current {
		if !schedulesEqual(&node.Schedule, crossSpaceNodeSyncReadSchedule(previous, node.NodeID)) {
			changed[node.NodeID] = true
		}
	}
	for _, node := range previous {
		if crossSpaceNodeSyncReadSchedule(current, node.NodeID) == nil {
			changed[node.NodeID] = true
		}
	}
	return changed, nil
}

type crossSpaceNodeAssignmentWrite struct {
	tx                    *sql.Tx
	job                   crossspacemodel.SyncJob
	nodeID, workflowID    string
	roleID, phase         string
	attempt               int
	initialRecordRevision int64
	planRevision          int64
	before, members       []string
	membersChanged        bool
	schedule              *Schedule
}

func cloneSchedule(schedule *Schedule) *Schedule {
	if schedule == nil {
		return nil
	}
	copySchedule := *schedule
	if schedule.EstimateMinutes != nil {
		estimate := *schedule.EstimateMinutes
		copySchedule.EstimateMinutes = &estimate
	}
	return &copySchedule
}

func newCrossSpaceNodeAssignmentWrite(access recordAccess, job crossspacemodel.SyncJob, rule crossspacemodel.CrossSpaceNodeSyncRule,
	source, target crossSpaceNodeSyncSnapshot, record workitembiz.Record, membersChanged, scheduleChanged bool,
) (crossSpaceNodeAssignmentWrite, error) {
	if access.tx == nil || job.NodeSync == nil || job.ID == "" || job.TenantID == "" || job.RelationID == "" || job.EdgeID == "" ||
		job.WorkflowRuleID == "" || job.WorkflowRuleID != rule.ID || job.SourceEventID == "" || job.TargetEventID != "" ||
		job.SourceProjectID == "" || job.SourceRecordID == "" || job.SourceProjectID == job.TargetProjectID ||
		job.TargetProjectID == "" || job.TargetRecordID == "" || job.GrantRevision < 1 || job.RuleRevision < 1 ||
		(job.Direction != crossspacemodel.CrossSpaceSyncSourceToTarget && job.Direction != crossspacemodel.CrossSpaceSyncTargetToSource) ||
		job.SourceRevision < 1 || source.RecordRevision < job.SourceRevision || job.TargetRevision < 1 ||
		target.RecordRevision < job.TargetRevision || target.RecordRevision != record.Revision ||
		target.FlowRevision < 1 || target.FlowRevision != job.NodeSync.Target.FlowRevision ||
		target.Phase != job.NodeSync.Target.Phase || target.Attempt != job.NodeSync.Target.Attempt ||
		job.TargetNodeID != "" || job.TargetNodeAttempt != 0 || len(job.FieldIDs) != 0 ||
		rule.Target.NodeID == "" || rule.Target.WorkflowID == "" || (!membersChanged && !scheduleChanged) ||
		membersChanged != !slices.Equal(source.MemberIDs, target.MemberIDs) ||
		(scheduleChanged && (rule.Mode != crossspacemodel.CrossSpaceNodeSyncAssigneesAndSchedule || schedulesEqual(source.Schedule, target.Schedule))) {
		return crossSpaceNodeAssignmentWrite{}, crossSpaceSyncWriteDenied()
	}
	command := crossSpaceNodeAssignmentWrite{
		tx: access.tx, job: job, nodeID: rule.Target.NodeID, workflowID: rule.Target.WorkflowID, roleID: rule.TargetRoleID,
		phase: target.Phase, attempt: target.Attempt, initialRecordRevision: target.RecordRevision,
		before: slices.Clone(sliceOrEmpty(target.MemberIDs)), members: slices.Clone(sliceOrEmpty(source.MemberIDs)), membersChanged: membersChanged,
	}
	if scheduleChanged {
		command.planRevision = target.PlanRevision + 1
		command.schedule = cloneSchedule(source.Schedule)
	}
	if !command.matches(access, record, command.initialRecordRevision) {
		return crossSpaceNodeAssignmentWrite{}, crossSpaceSyncWriteDenied()
	}
	return command, nil
}

func (command crossSpaceNodeAssignmentWrite) matches(access recordAccess, record workitembiz.Record, revision int64) bool {
	return command.tx != nil && command.tx == access.tx && command.job.ID != "" && command.job.TenantID != "" &&
		crossSpaceSystemActor(access.actor, command.job.TenantID) && access.writing && !access.admin && !access.projectEditor &&
		access.projectID == command.job.TargetProjectID && record.ID == command.job.TargetRecordID &&
		record.Revision == revision && record.WorkflowID == command.workflowID && record.HasNodeFlow && record.ArchivedAt == nil
}

func (command crossSpaceNodeAssignmentWrite) audit() crossSpaceNodeAssignmentAudit {
	revision := command.initialRecordRevision
	if command.membersChanged {
		revision++
	}
	return crossSpaceNodeAssignmentAudit{command: command, recordRevision: revision}
}

type crossSpaceNodeAssignmentAudit struct {
	command        crossSpaceNodeAssignmentWrite
	recordRevision int64
	revoked        []recordNodeAttemptRef
	refill         *crossSpaceAssigneeRefill
}

func (audit *crossSpaceNodeAssignmentAudit) SyncJobID() string { return audit.command.job.ID }

func (audit *crossSpaceNodeAssignmentAudit) Matches(tx *sql.Tx, actor workitembiz.Actor, projectID, eventType string,
	resource ProjectEventResource, data any, changes []RecordHistoryChange, cause workitemmodel.AutomationCause,
) bool {
	if audit == nil {
		return false
	}
	command := audit.command
	job := command.job
	if tx == nil || tx != command.tx || job.ID == "" || job.TenantID == "" || !crossSpaceSystemActor(actor, job.TenantID) ||
		cause != (workitemmodel.AutomationCause{}) || projectID != job.TargetProjectID || resource.ID != job.TargetRecordID || resource.ID == "" || len(changes) != 0 {
		return false
	}
	if eventType == "work_item.plan_updated" {
		payload, ok := data.(map[string]any)
		return ok && len(payload) == 2 && resource.Type == "work_item_plan" && command.planRevision > 0 &&
			resource.Revision == command.planRevision && payload["planRevision"] == command.planRevision &&
			payload["recordRevision"] == audit.recordRevision
	}
	if resource.Type != "work_item" || resource.Revision != audit.recordRevision || audit.recordRevision < 1 || !command.membersChanged {
		return false
	}
	switch eventType {
	case recordRolesChangedEvent:
		payload, ok := data.(map[string][]string)
		return ok && len(payload) == 1 && command.roleID != "" && slices.Equal(payload["roleIds"], []string{command.roleID})
	case "work_item.node_confirmations_revoked":
		payload, ok := data.(map[string][]recordNodeAttemptRef)
		return ok && len(payload) == 1 && len(audit.revoked) != 0 && slices.Equal(payload["attempts"], audit.revoked)
	case recordNodeAssigneesEvent:
		if audit.refill != nil {
			return command.roleID != "" && audit.refill.matches(resource, data, changes)
		}
		payload, ok := data.(map[string]any)
		if !ok || len(payload) != 4 || command.roleID != "" || payload["nodeId"] != command.nodeID || payload["workflowId"] != command.workflowID {
			return false
		}
		before, beforeOK := payload["previousMemberIds"].([]string)
		members, membersOK := payload["memberIds"].([]string)
		return beforeOK && membersOK && slices.Equal(before, command.before) && slices.Equal(members, command.members)
	default:
		return false
	}
}

func (s *Service) writeCrossSpaceWorkerAssignments(ctx context.Context, tx *sql.Tx, job crossspacemodel.SyncJob, rule crossspacemodel.CrossSpaceNodeSyncRule,
	source, target crossspacemodel.NodeSyncSnapshot, membersChanged, scheduleChanged bool,
) (string, string, error) {
	access := newCrossSpaceSyncAccess(tx, workitembiz.Actor{SystemTenantID: job.TenantID}, job.TargetProjectID, true)
	return s.writeCrossSpaceNodeSyncTarget(ctx, access, job, rule, nodeSnapshotForCommand(source), nodeSnapshotForCommand(target), membersChanged, scheduleChanged)
}

func nodeSyncEndpointOutcome(err error) (status, code string, result error) {
	if crossspacemodel.SyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	return "", "", err
}

func nodeSyncMemberOutcome(err error) (status, code string, result error) {
	switch domain := crossspacemodel.SyncDomainStatus(err); {
	case domain == 403:
		return crossSpaceSyncSkipped, "target_assignees_unavailable", nil
	case domain == 404:
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	case domain >= 400 && domain < 500:
		return crossSpaceSyncFailed, "target_node_rejected", nil
	default:
		return "", "", err
	}
}

func (s *Service) writeCrossSpaceNodeSyncTarget(ctx context.Context, access recordAccess, job crossspacemodel.SyncJob, rule crossspacemodel.CrossSpaceNodeSyncRule,
	source, target crossSpaceNodeSyncSnapshot, membersChanged, scheduleChanged bool,
) (status, code string, err error) {
	record, err := findFullRecord(ctx, access.tx, job.TenantID, job.TargetProjectID, job.TargetRecordID)
	if err != nil {
		return nodeSyncEndpointOutcome(err)
	}
	flow, err := validateCrossSpaceNodeSyncMembers(ctx, access, record, rule, source.MemberIDs, target.Phase)
	if err != nil {
		return nodeSyncMemberOutcome(err)
	}
	command, err := newCrossSpaceNodeAssignmentWrite(access, job, rule, source, target, record, membersChanged, scheduleChanged)
	if err != nil {
		return nodeSyncMemberOutcome(err)
	}
	if membersChanged {
		if err := s.applyCrossSpaceNodeAssignmentMembers(ctx, command, access, &record, flow); err != nil {
			return nodeSyncMemberOutcome(err)
		}
	}
	if scheduleChanged {
		if err := s.applyCrossSpaceNodeAssignmentSchedule(ctx, command, access, record); err != nil {
			if domain := crossspacemodel.SyncDomainStatus(err); domain >= 400 && domain < 500 {
				return crossSpaceSyncFailed, "target_node_rejected", nil
			}
			return "", "", err
		}
	}
	return crossSpaceSyncSucceeded, "applied", nil
}

func validateCrossSpaceNodeSyncMembers(ctx context.Context, access recordAccess, record workitembiz.Record, rule crossspacemodel.CrossSpaceNodeSyncRule,
	members []string, phase string,
) (*recordFlowSnapshot, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	unavailable := forbidden("target_assignees_unavailable", "部分人员不能在目标节点担任负责人")
	if !validDefinitionIDs(members, maxRecordNodeAssignees) {
		return nil, unavailable
	}
	if len(members) > 0 {
		editors, err := recordNodeAssignableEditors(ctx, tx, actor.TenantID(), projectID, record.ID, members)
		if err != nil {
			return nil, err
		}
		if len(editors) != len(members) {
			return nil, unavailable
		}
	}
	if rule.TargetRoleID != "" {
		index := slices.IndexFunc(record.RoleDefinitions, func(role configmodel.ProjectRoleDefinition) bool { return role.ID == rule.TargetRoleID })
		if index < 0 || (!record.RoleDefinitions[index].Multiple && len(members) > 1) {
			return nil, unavailable
		}
		return nil, nil
	}
	flow, err := recordNodeFlow(ctx, tx, actor.TenantID(), projectID, record.ID)
	if err != nil {
		return nil, err
	}
	if flow == nil || flow.NodeFlow == nil {
		return nil, invisibleRecord()
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ID == rule.Target.NodeID })
	if index < 0 {
		return nil, invisibleRecord()
	}
	node := flow.NodeFlow.Nodes[index]
	if !editableRecordNodeAssignees(node, record, *flow, phase, false) ||
		len(workitemmodel.AssignableRecordNodeMembers(node, record.RoleAssignments, members)) != len(members) {
		return nil, unavailable
	}
	return flow, nil
}

func (s *Service) applyCrossSpaceNodeAssignmentMembers(ctx context.Context, command crossSpaceNodeAssignmentWrite, access recordAccess, record *workitembiz.Record, flow *recordFlowSnapshot) error {
	if !command.matches(access, *record, command.initialRecordRevision) || !command.membersChanged {
		return crossSpaceSyncWriteDenied()
	}
	if command.roleID != "" {
		return s.applyCrossSpaceNodeAssignmentRole(ctx, command, access, record)
	}
	if flow == nil || flow.NodeFlow == nil {
		return invisibleRecord()
	}
	tx, actor, projectID := access.tx, access.actor, access.projectID
	state, err := loadRecordNodeState(ctx, tx, actor.TenantID(), projectID, record.ID, flow.NodeFlow.Nodes)
	if err != nil {
		return err
	}
	activeIndex, hasAttempt := state.CurrentAttempts()[command.nodeID]
	if command.phase == nodeActive {
		if !hasAttempt || state.Attempts[activeIndex].Attempt != command.attempt || state.Attempts[activeIndex].State != nodeActive {
			return conflict("node_attempt_conflict", "目标节点轮次已更新")
		}
	}
	receipt := command.audit()
	return s.writeRecordNodeAssigneesWithAudit(ctx, access, record, command.nodeID, command.before, command.members,
		&state, activeIndex, command.phase, &receipt)
}

func (s *Service) applyCrossSpaceNodeAssignmentRole(ctx context.Context, command crossSpaceNodeAssignmentWrite, access recordAccess, record *workitembiz.Record) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	roleID, members := command.roleID, command.members
	before := *record
	assignments := make(map[string][]string, len(before.RoleAssignments)+1)
	maps.Copy(assignments, before.RoleAssignments)
	if len(members) == 0 {
		delete(assignments, roleID)
	} else {
		assignments[roleID] = members
	}
	record.RoleAssignments = assignments
	planned, err := planRecordNodeAssigneeRefills(ctx, access, before, *record, "", "")
	if err != nil {
		return err
	}
	revoked, err := invalidateRecordNodeRoleVotes(ctx, tx, s.recordWrites.NodeStarts, actor.TenantID(), projectID, record.ID, before.RoleAssignments, assignments)
	if err != nil {
		return err
	}
	if err := (recordAssignmentWriter{}).ReplaceRecordRoleAssignmentsTx(ctx, tx, actor.TenantID(), projectID, record.ID, roleID, map[string][]string{roleID: members}); err != nil {
		return err
	}
	if err := bumpRecordRevisionChecked(ctx, tx, actor.TenantID(), projectID, record); err != nil {
		return err
	}
	if err := access.requireRecordAudienceAfterWrite(ctx, record.ID); err != nil {
		return err
	}
	receipt := command.audit()
	resource := recordResource(*record)
	if err := s.writeEvent(ctx, tx, actor, projectID, recordRolesChangedEvent, resource, map[string][]string{"roleIds": {roleID}}, nil, &receipt, writtenRecord(projectID, *record)); err != nil {
		return err
	}
	if len(revoked) != 0 {
		receipt.revoked = revoked
		if err := s.writeEvent(ctx, tx, actor, projectID, "work_item.node_confirmations_revoked", resource,
			map[string][]recordNodeAttemptRef{"attempts": revoked}, nil, &receipt, writtenRecord(projectID, *record)); err != nil {
			return err
		}
	}
	refills, err := initializeRecordNodeAssignees(ctx, tx, actor.TenantID(), projectID, record.ID, planned)
	if err != nil {
		return err
	}
	for _, nodeID := range slices.Sorted(maps.Keys(refills)) {
		members := refills[nodeID]
		receipt.refill = &crossSpaceAssigneeRefill{nodeID: nodeID, workflowID: record.WorkflowID, revision: record.Revision, memberIDs: members}
		if err := s.writeEvent(ctx, tx, actor, projectID, recordNodeAssigneesEvent, resource,
			workitemmodel.RecordNodeAssigneesChangedData(record.WorkflowID, nodeID, nil, members), nil, &receipt, writtenRecord(projectID, *record)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) applyCrossSpaceNodeAssignmentSchedule(ctx context.Context, command crossSpaceNodeAssignmentWrite, access recordAccess, record workitembiz.Record) error {
	receipt := command.audit()
	if !command.matches(access, record, receipt.recordRevision) || command.planRevision == 0 {
		return crossSpaceSyncWriteDenied()
	}
	apply := s.planningHooks.PlanDeliverableAndSchedule.ApplyCrossSpaceNodeSchedule
	if apply == nil {
		return errors.New("cross-space node schedule planning hook is not configured")
	}
	if err := apply(ctx, access.tx, access.actor, access.projectID, record, command.nodeID, command.planRevision, command.schedule, &receipt); err != nil {
		return err
	}
	return s.writeEvent(ctx, access.tx, access.actor, access.projectID, "work_item.plan_updated",
		workitemmodel.ProjectEventResource{Type: "work_item_plan", ID: record.ID, Revision: command.planRevision},
		map[string]any{"planRevision": command.planRevision, "recordRevision": record.Revision}, nil, &receipt, workitemtx.EventRecords{})
}
