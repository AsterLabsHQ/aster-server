package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

// The field worker constructs this command only after checking the locked job,
// current rule and grant, endpoints, edge, and the mapped source and target values.
type crossSpaceFieldWrite struct {
	tx             *sql.Tx
	job            crossSpaceSyncJob
	configRevision int64
	recordRevision int64
	values         map[string]json.RawMessage
}

func newCrossSpaceFieldWrite(tx *sql.Tx, job crossSpaceSyncJob, source, target crossSpaceSyncRecord,
	mappings []CrossSpaceSyncFieldMapping, values map[string]json.RawMessage,
) (crossSpaceFieldWrite, error) {
	if tx == nil || job.ID == "" || job.TenantID == "" || job.EdgeID == "" || job.RelationID == "" || job.SourceEventID == "" ||
		job.SourceProjectID == "" || job.TargetProjectID == "" || job.SourceProjectID == job.TargetProjectID ||
		job.SourceRecordID == "" || job.TargetRecordID == "" || job.GrantRevision < 1 || job.RuleRevision < 1 ||
		(job.Direction != CrossSpaceSyncSourceToTarget && job.Direction != CrossSpaceSyncTargetToSource) ||
		job.WorkflowRuleID != "" || job.NodeSync != nil || job.TargetNodeID != "" || job.TargetNodeAttempt != 0 ||
		(source.link.ProjectID != job.SourceProjectID || source.link.ID != job.SourceRecordID) ||
		(target.link.ProjectID != job.TargetProjectID || target.link.ID != job.TargetRecordID) ||
		job.SourceRevision < 1 || source.link.Revision < job.SourceRevision ||
		job.TargetRevision < 1 || target.link.Revision < job.TargetRevision || target.projectRevision < 1 || len(values) == 0 {
		return crossSpaceFieldWrite{}, crossSpaceSyncWriteDenied()
	}
	owned := make(map[string]json.RawMessage, len(values))
	for fieldID, value := range values {
		if !crossSpaceSyncFieldKind(target.fields[fieldID].Kind) || !json.Valid(value) ||
			!slices.ContainsFunc(mappings, func(mapping CrossSpaceSyncFieldMapping) bool {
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

func crossSpaceSyncWriteDenied() error {
	return &Error{Code: "cross_space_sync_update_forbidden", Message: "跨空间联动操作超出本次任务授权范围", Status: 403}
}

func (write crossSpaceFieldWrite) matches(access recordAccess) bool {
	return write.tx != nil && write.tx == access.tx && write.job.ID != "" &&
		access.actor == (Principal{TenantID: write.job.TenantID}) && write.job.TargetProjectID == access.projectID &&
		access.writing && !access.admin && !access.projectEditor
}

func (write crossSpaceFieldWrite) apply(ctx context.Context, access recordAccess) error {
	if !write.matches(access) {
		return crossSpaceSyncWriteDenied()
	}
	tx, actor, projectID, recordID := write.tx, access.actor, access.projectID, write.job.TargetRecordID
	if err := access.requireVisible(ctx, recordID); err != nil {
		return err
	}
	before, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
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
	if err := access.checkFieldWrites(ctx, before, write.values); err != nil {
		return err
	}
	result := before
	result.Values, _, err = prepareRecordValues(ctx, tx, actor.TenantID, projectID, write.configRevision,
		access.memberID(), before, UpdateRecordInput{Values: write.values}, nil, nil)
	if err != nil {
		return err
	}
	changed := changedRecordFields(before.Values, result.Values)
	if len(changed) == 0 {
		return nil
	}
	for _, id := range changed {
		if _, ok := write.values[id]; !ok {
			return crossSpaceSyncWriteDenied()
		}
	}
	if err := requireDeliverableFieldPublication(ctx, access, write.configRevision, before, changed); err != nil {
		return err
	}
	var plannedRefills map[string][]string
	if before.HasNodeFlow {
		plannedRefills, err = planRecordNodeAssigneeRefills(ctx, access, before, result, "", "")
		if err != nil {
			return err
		}
	}
	attributes, err := json.Marshal(result.Values)
	if err != nil {
		return invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	err = tx.QueryRowContext(ctx, `UPDATE records SET attributes=$4, revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$5) AND archived_at IS NULL AND deleted_at IS NULL
		RETURNING revision`, actor.TenantID, projectID, recordID, string(attributes), before.Revision).Scan(&result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return err
	}
	if err := syncRecordSearchText(ctx, tx, actor.TenantID, projectID, result, false, changed); err != nil {
		return err
	}
	if err := claimRecordAttachments(ctx, tx, actor, projectID, result, changed); err != nil {
		return err
	}
	audit := crossSpaceFieldAudit{
		tx: tx, tenantID: actor.TenantID, projectID: projectID, jobID: write.job.ID,
		record: recordResource(result), changed: changed, changes: recordContentChanges(before, result, changed),
	}
	if err := audit.append(ctx, "work_item.updated", map[string]any{"titleChanged": false, "fieldIds": changed}, audit.changes); err != nil {
		return err
	}
	if len(plannedRefills) != 0 {
		refills, err := initializeRecordNodeAssignees(ctx, tx, actor.TenantID, projectID, recordID, plannedRefills)
		if err != nil {
			return err
		}
		for _, nodeID := range slices.Sorted(maps.Keys(refills)) {
			members := refills[nodeID]
			audit.refill = &crossSpaceAssigneeRefill{nodeID: nodeID, workflowID: result.WorkflowID, revision: result.Revision, memberIDs: members}
			if err := audit.append(ctx, recordNodeAssigneesChangedEvent, recordNodeAssigneesChangedData(result.WorkflowID, nodeID, nil, members), nil); err != nil {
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
	record                     eventResource
	changed                    []string
	changes                    []RecordHistoryChange
	refill                     *crossSpaceAssigneeRefill
}

func (audit crossSpaceFieldAudit) syncJobID() string { return audit.jobID }

func (audit crossSpaceFieldAudit) append(ctx context.Context, eventType string, data any, changes []RecordHistoryChange) error {
	return appendProjectEventWithChanges(ctx, audit.tx, Principal{TenantID: audit.tenantID},
		audit.projectID, eventType, audit.record, data, changes, &audit)
}

func (audit crossSpaceFieldAudit) matches(tx *sql.Tx, principal Principal, projectID, eventType string,
	resource eventResource, data any, changes []RecordHistoryChange, cause automationCause,
) bool {
	if tx == nil || audit.tx != tx || audit.jobID == "" || audit.tenantID == "" ||
		principal != (Principal{TenantID: audit.tenantID}) || cause != (automationCause{}) || audit.projectID != projectID ||
		resource != audit.record || resource.Type != "work_item" || resource.ID == "" || resource.Revision < 1 {
		return false
	}
	if audit.refill != nil {
		return eventType == recordNodeAssigneesChangedEvent && audit.refill.matches(resource, data, changes)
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
