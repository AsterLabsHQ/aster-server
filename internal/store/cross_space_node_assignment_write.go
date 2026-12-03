package store

import (
	"context"
	"database/sql"
	"slices"
)

type crossSpaceNodeAssignmentWrite struct {
	tx                    *sql.Tx
	job                   crossSpaceSyncJob
	nodeID, workflowID    string
	roleID, phase         string
	attempt               int
	initialRecordRevision int64
	planRevision          int64
	before, members       []string
	membersChanged        bool
	schedule              *Schedule
}

// The caller has checked both current pinned snapshots and the origin event
// under the project, relation and job locks.
func newCrossSpaceNodeAssignmentWrite(access recordAccess, job crossSpaceSyncJob, rule CrossSpaceNodeSyncRule,
	source, target crossSpaceNodeSyncSnapshot, record Record, membersChanged, scheduleChanged bool,
) (crossSpaceNodeAssignmentWrite, error) {
	if access.tx == nil || job.NodeSync == nil || job.ID == "" || job.TenantID == "" || job.RelationID == "" || job.EdgeID == "" ||
		job.WorkflowRuleID == "" || job.WorkflowRuleID != rule.ID || job.SourceEventID == "" || job.TargetEventID != "" ||
		job.SourceProjectID == "" || job.SourceRecordID == "" || job.SourceProjectID == job.TargetProjectID ||
		job.TargetProjectID == "" || job.TargetRecordID == "" || job.GrantRevision < 1 || job.RuleRevision < 1 ||
		(job.Direction != CrossSpaceSyncSourceToTarget && job.Direction != CrossSpaceSyncTargetToSource) ||
		job.SourceRevision < 1 || source.RecordRevision < job.SourceRevision || job.TargetRevision < 1 ||
		target.RecordRevision < job.TargetRevision || target.RecordRevision != record.Revision ||
		target.FlowRevision < 1 || target.FlowRevision != job.NodeSync.Target.FlowRevision ||
		target.Phase != job.NodeSync.Target.Phase || target.Attempt != job.NodeSync.Target.Attempt ||
		job.TargetNodeID != "" || job.TargetNodeAttempt != 0 || len(job.FieldIDs) != 0 ||
		rule.Target.NodeID == "" || rule.Target.WorkflowID == "" || (!membersChanged && !scheduleChanged) ||
		membersChanged != !slices.Equal(source.MemberIDs, target.MemberIDs) ||
		(scheduleChanged && (rule.Mode != CrossSpaceNodeSyncAssigneesAndSchedule || source.Schedule.equal(target.Schedule))) {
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

func (command crossSpaceNodeAssignmentWrite) matches(access recordAccess, record Record, revision int64) bool {
	return command.tx != nil && command.tx == access.tx && command.job.ID != "" && command.job.TenantID != "" &&
		access.actor == (Principal{TenantID: command.job.TenantID}) && access.writing && !access.admin && !access.projectEditor &&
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

// The audit receipt records side effects of the exact scoped assignment or
// schedule write. Each emitter adds only revocations or refills it persisted.
type crossSpaceNodeAssignmentAudit struct {
	command        crossSpaceNodeAssignmentWrite
	recordRevision int64
	revoked        []recordNodeAttemptRef
	refill         *crossSpaceAssigneeRefill
}

func (audit crossSpaceNodeAssignmentAudit) syncJobID() string { return audit.command.job.ID }

func (audit crossSpaceNodeAssignmentAudit) append(ctx context.Context, actor Principal, eventType string, resource eventResource, data any) error {
	return appendProjectEventWithChanges(ctx, audit.command.tx, actor, audit.command.job.TargetProjectID, eventType, resource, data, nil, audit)
}

func (audit crossSpaceNodeAssignmentAudit) matches(tx *sql.Tx, actor Principal, projectID, eventType string,
	resource eventResource, data any, changes []RecordHistoryChange, cause automationCause,
) bool {
	command := audit.command
	job := command.job
	if tx == nil || tx != command.tx || job.ID == "" || job.TenantID == "" || actor != (Principal{TenantID: job.TenantID}) ||
		cause != (automationCause{}) || projectID != job.TargetProjectID || resource.ID != job.TargetRecordID || resource.ID == "" || len(changes) != 0 {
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
	case recordNodeAssigneesChangedEvent:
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
