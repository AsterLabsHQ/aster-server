package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/crossspacekit"
)

func crossSpaceWorkerCollaborators() crossspacekit.WorkerCollaborators {
	return crossspacekit.WorkerCollaborators{
		RecoveredSinceEnqueue:    crossSpaceWorkItemRecovered,
		LoadSyncRecord:           loadCrossSpaceWorkerRecord,
		TargetActionCheck:        crossSpaceTargetActionCheck,
		CurrentSourceFields:      currentCrossSpaceSyncSourceFields,
		ReadSourceFieldValues:    readCrossSpaceSyncSource,
		GuardTargetFieldValues:   protectCrossSpaceSyncTarget,
		PrepareFieldWrite:        prepareCrossSpaceFieldWrite,
		LoadPinnedWorkflow:       loadCrossSpaceWorkerPin,
		MatchFlowOrigin:          currentCrossSpaceFlowOrigin,
		MatchFlowTargetWake:      currentCrossSpaceFlowTargetWake,
		EvaluateDeliverableWake:  evaluateCrossSpaceDeliverableWake,
		TargetWorkflowMigrated:   crossSpaceTargetWorkflowMigrated,
		TargetStatusCurrent:      crossSpaceTargetStatusCurrent,
		PrepareNodeCompletion:    prepareCrossSpaceNodeCompletion,
		PrepareStatusTransition:  prepareCrossSpaceStatusTransition,
		CaptureNodeSnapshot:      captureCrossSpaceWorkerNode,
		ChangedNodeSchedules:     changedCrossSpaceNodeSchedules,
		MatchNodeSyncOrigin:      matchesCrossSpaceNodeSyncOrigin,
		TargetNodeHistoryChanged: crossSpaceNodeSyncTargetHistoryChanged,
		WriteNodeAssignments:     writeCrossSpaceWorkerAssignments,
	}
}

func syncWorkerField(field Field) crossspacekit.SyncFieldValue {
	return crossspacekit.SyncFieldValue{Kind: field.Kind,
		ValidateValue: func(value json.RawMessage) error { return validateRecordFieldValue(field, value) }}
}

func loadCrossSpaceWorkerRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, endpoint CrossSpaceRelationEndpoint, fields, writing bool) (crossspacekit.SyncRecord, error) {
	access := newCrossSpaceSyncAccess(tx, Principal{TenantID: tenantID}, projectID, writing)
	record, err := loadCrossSpaceSyncRecord(ctx, access, recordID, endpoint, fields)
	if err != nil {
		return crossspacekit.SyncRecord{}, err
	}
	result := crossspacekit.SyncRecord{ID: record.link.ID, ProjectID: record.link.ProjectID, WorkflowID: record.link.flowKey,
		Status: record.link.Status, Revision: record.link.Revision, ProjectRevision: record.projectRevision}
	if fields {
		result.Fields = make(map[string]crossspacekit.SyncFieldValue, len(record.fields))
		for id, field := range record.fields {
			result.Fields[id] = syncWorkerField(field)
		}
	} else {
		result.AdoptedSource = projectCrossSpaceFlowWorkflow(record.workflow, false)
		result.AdoptedTarget = projectCrossSpaceFlowWorkflow(record.workflow, true)
		result.AdoptedPrerequisite = projectCrossSpaceFlowPrerequisiteTarget(record.workflow)
	}
	return result, nil
}

func crossSpaceCommandRecord(record crossspacekit.SyncRecord) crossSpaceSyncRecord {
	return crossSpaceSyncRecord{link: crossSpaceLinkRecord{
		CrossSpaceRecordEndpoint: CrossSpaceRecordEndpoint{
			RecordLinkEndpoint: RecordLinkEndpoint{ID: record.ID, Status: record.Status, Revision: record.Revision},
			ProjectID:          record.ProjectID,
		},
		flowKey: record.WorkflowID,
	}, projectRevision: record.ProjectRevision}
}

func crossSpaceTargetActionCheck(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, transition bool) (func(context.Context) (bool, error), error) {
	access := newCrossSpaceSyncAccess(tx, Principal{TenantID: job.TenantID}, job.TargetProjectID, true)
	action, err := access.loadRecordActionAccess(ctx, job.TargetRecordID)
	if err != nil {
		return nil, err
	}
	policy := action.policy.Update
	if transition {
		policy = action.policy.Transition
	}
	return func(ctx context.Context) (bool, error) {
		return action.allows(ctx, access, Record{ID: job.TargetRecordID}, policy, false)
	}, nil
}

func prepareCrossSpaceFieldWrite(_ context.Context, tx *sql.Tx, job crossSpaceSyncJob, source, target crossspacekit.SyncRecord,
	mappings []CrossSpaceSyncFieldMapping, patch map[string]json.RawMessage) (func(context.Context) error, error) {
	targetRecord := crossSpaceCommandRecord(target)
	targetRecord.fields = make(map[string]Field, len(target.Fields))
	for id, field := range target.Fields {
		targetRecord.fields[id] = Field{Kind: field.Kind}
	}
	write, err := newCrossSpaceFieldWrite(tx, job, crossSpaceCommandRecord(source), targetRecord, mappings, patch)
	if err != nil {
		return nil, err
	}
	access := newCrossSpaceSyncAccess(tx, Principal{TenantID: job.TenantID}, job.TargetProjectID, true)
	return func(ctx context.Context) error { return write.apply(ctx, access) }, nil
}

func loadCrossSpaceWorkerPin(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, workflowID, nodeID string) (crossspacekit.SyncWorkflowProjection, error) {
	_, pin, err := recordWorkflowMigrationOrigin(ctx, tx, tenantID, projectID, recordID)
	if err != nil || pin == nil {
		return crossspacekit.SyncWorkflowProjection{}, err
	}
	workflow := crossSpaceFlowPinnedDefinition(pin, workflowID)
	result := crossspacekit.SyncWorkflowProjection{Present: true, Source: projectCrossSpaceFlowWorkflow(workflow, false),
		Target: projectCrossSpaceFlowWorkflow(workflow, true), PrerequisiteTarget: projectCrossSpaceFlowPrerequisiteTarget(workflow)}
	if pin.NodeFlow != nil && nodeID != "" {
		result.DeliverableNode = slices.ContainsFunc(pin.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
			return node.ID == nodeID && node.AutoCompleteOnDeliverables
		})
	}
	return result, nil
}

func prepareCrossSpaceNodeCompletion(_ context.Context, tx *sql.Tx, job crossSpaceSyncJob, rule CrossSpaceFlowTarget,
	target crossspacekit.SyncRecord, cause automationkit.Cause) (func(context.Context) (bool, error), error) {
	command, err := newCrossSpaceNodeCompletion(tx, job, rule, crossSpaceCommandRecord(target), cause)
	if err != nil {
		return nil, err
	}
	access := newCrossSpaceSyncAccess(tx, Principal{TenantID: job.TenantID}, job.TargetProjectID, true)
	return func(ctx context.Context) (bool, error) { return command.complete(ctx, access) }, nil
}

func prepareCrossSpaceStatusTransition(_ context.Context, tx *sql.Tx, job crossSpaceSyncJob, rule CrossSpaceFlowTarget,
	target crossspacekit.SyncRecord, cause automationkit.Cause) (func(context.Context) error, error) {
	command, err := newCrossSpaceStatusWrite(tx, job, rule, crossSpaceCommandRecord(target), cause)
	if err != nil {
		return nil, err
	}
	access := newCrossSpaceSyncAccess(tx, Principal{TenantID: job.TenantID}, job.TargetProjectID, true)
	return func(ctx context.Context) error { return command.apply(ctx, access) }, nil
}

func captureCrossSpaceWorkerNode(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	ref CrossSpaceNodeSyncNodeRef, roleID string, includeSchedule, target bool) (crossspacekit.WorkerNodeSnapshot, error) {
	captured, err := captureCrossSpaceNodeSyncSnapshot(ctx, tx, tenantID, projectID, recordID, ref, roleID, includeSchedule, target)
	result := crossspacekit.WorkerNodeSnapshot{NodeSyncSnapshot: nodeSnapshotForWorker(captured)}
	if err != nil || target {
		return result, err
	}
	result.PreviousMembersMatch = func(ctx context.Context, roles map[string][]string) (bool, error) {
		previous, _, err := resolveRecordNodeAssignees(ctx, tx, tenantID, projectID, recordID, roles, captured.sourceNode, captured.explicitMembers)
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

func nodeSnapshotForWorker(value crossSpaceNodeSyncSnapshot) crossspacekit.NodeSyncSnapshot {
	return crossspacekit.NodeSyncSnapshot{FlowRevision: value.FlowRevision, Phase: value.Phase, Attempt: value.Attempt,
		MemberDigest: value.MemberDigest, ScheduleDigest: value.ScheduleDigest, PlanRevision: value.PlanRevision,
		RecordRevision: value.RecordRevision, MemberIDs: value.MemberIDs, Schedule: (*crossspacekit.NodeSyncSchedule)(value.Schedule), Assignment: value.Assignment}
}

func nodeSnapshotForCommand(value crossspacekit.NodeSyncSnapshot) crossSpaceNodeSyncSnapshot {
	return crossSpaceNodeSyncSnapshot{FlowRevision: value.FlowRevision, Phase: value.Phase, Attempt: value.Attempt,
		MemberDigest: value.MemberDigest, ScheduleDigest: value.ScheduleDigest, PlanRevision: value.PlanRevision,
		RecordRevision: value.RecordRevision, MemberIDs: value.MemberIDs, Schedule: (*Schedule)(value.Schedule), Assignment: value.Assignment}
}

func writeCrossSpaceWorkerAssignments(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, rule CrossSpaceNodeSyncRule,
	source, target crossspacekit.NodeSyncSnapshot, membersChanged, scheduleChanged bool) (string, string, error) {
	access := newCrossSpaceSyncAccess(tx, Principal{TenantID: job.TenantID}, job.TargetProjectID, true)
	return writeCrossSpaceNodeSyncTarget(ctx, access, job, rule, nodeSnapshotForCommand(source), nodeSnapshotForCommand(target), membersChanged, scheduleChanged)
}

func currentCrossSpaceSyncSourceFields(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) ([]string, error) {
	return queryRows(ctx, tx, func(row scanner) (string, error) {
		var fieldID string
		err := row.Scan(&fieldID)
		return fieldID, err
	}, `SELECT requested.id FROM unnest($6::text[]) requested(id)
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
}

func crossSpaceWorkItemRecovered(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (bool, error) {
	var crossedRecovery bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r WHERE r.tenant_id=$1
		AND (((r.project_id,r.id)=($2,$3) AND r.recovered_revision>$4)
		OR ((r.project_id,r.id)=($5,$6) AND r.recovered_revision>$7)))`,
		job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceRevision, job.TargetProjectID, job.TargetRecordID, job.TargetRevision).
		Scan(&crossedRecovery)
	return crossedRecovery, err
}

func crossSpaceTargetWorkflowMigrated(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (bool, error) {
	var migrated bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM audit_events
		WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND resource_type='work_item'
		AND event_type='work_item.workflow_migrated' AND resource_revision>$4)`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, job.TargetRevision).Scan(&migrated)
	return migrated, err
}

func crossSpaceTargetStatusCurrent(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, transition CrossSpaceFlowTarget) (bool, error) {
	var unchanged bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)
		AND archived_at IS NULL AND deleted_at IS NULL AND status=$4 AND status_entered_revision <= $5)`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, transition.FromStatusID, job.TargetRevision).Scan(&unchanged)
	return unchanged, err
}
