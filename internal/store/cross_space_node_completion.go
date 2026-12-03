package store

import (
	"context"
	"database/sql"
	"slices"
)

type crossSpaceNodeCompletion struct {
	tx             *sql.Tx
	job            crossSpaceSyncJob
	workflowID     string
	node           recordNodeAttemptRef
	recordRevision int64
	cause          automationCause
}

// The caller holds the job, relation, and endpoint locks and has validated the
// checked rule, linked records, current workflow definitions, and origin event.
func newCrossSpaceNodeCompletion(tx *sql.Tx, job crossSpaceSyncJob, target CrossSpaceFlowTarget, record crossSpaceSyncRecord,
	cause automationCause,
) (crossSpaceNodeCompletion, error) {
	if tx == nil || job.ID == "" || job.TenantID == "" || job.RelationID == "" || job.EdgeID == "" ||
		job.WorkflowRuleID == "" || (job.SourceEventID == "" && job.TargetEventID == "") ||
		job.SourceProjectID == "" || job.SourceRecordID == "" || job.SourceProjectID == job.TargetProjectID ||
		job.GrantRevision < 1 || job.RuleRevision < 1 || job.SourceRevision < 1 || job.TargetRevision < 1 ||
		(job.Direction != CrossSpaceSyncSourceToTarget && job.Direction != CrossSpaceSyncTargetToSource) ||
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
		crossSpaceStatusSystemActor(access.actor, command.job.TenantID) && automationCauseFrom(ctx, access.tx, access.actor.TenantID) == command.cause &&
		access.projectID == command.job.TargetProjectID && access.writing && !access.admin && !access.projectEditor
}

type crossSpaceNodeCompletionAudit struct {
	command    crossSpaceNodeCompletion
	record     eventResource
	successors []string
	activated  map[recordNodeAttemptRef]automationCause
	from, to   string
	cause      automationCause
}

func (command crossSpaceNodeCompletion) completionAudit(before, after Record, state recordNodeState,
	mutation recordNodeMutation,
) (crossSpaceNodeCompletionAudit, error) {
	if before.ID != command.job.TargetRecordID || after.ID != before.ID || before.WorkflowID != command.workflowID ||
		after.WorkflowID != before.WorkflowID || before.Revision != command.recordRevision || after.Revision != before.Revision+1 ||
		mutation.openedFrom < 0 || mutation.openedFrom > len(state.Attempts) {
		return crossSpaceNodeCompletionAudit{}, crossSpaceSyncWriteDenied()
	}
	completed := slices.IndexFunc(state.Attempts[:mutation.openedFrom], func(attempt RecordNodeAttempt) bool {
		return attempt.NodeID == command.node.NodeID && attempt.Attempt == command.node.Attempt &&
			attempt.State == nodeCompleted && !attempt.ArchivedByWorkflowMigration
	})
	if completed < 0 {
		return crossSpaceNodeCompletionAudit{}, crossSpaceSyncWriteDenied()
	}
	audit := crossSpaceNodeCompletionAudit{
		command: command, record: recordResource(after), successors: slices.Clone(state.Attempts[completed].SelectedSuccessorIDs),
		activated: make(map[recordNodeAttemptRef]automationCause), from: before.Status, to: after.Status, cause: mutation.automationCause,
	}
	for _, attempt := range state.Attempts[mutation.openedFrom:] {
		if attempt.State == nodeActive {
			audit.activated[recordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt}] =
				mergeAutomationCause(audit.cause, attempt.automationCause)
		}
	}
	return audit, nil
}

func (audit crossSpaceNodeCompletionAudit) syncJobID() string { return audit.command.job.ID }

func (audit crossSpaceNodeCompletionAudit) matches(tx *sql.Tx, actor Principal, projectID, eventType string,
	resource eventResource, data any, changes []RecordHistoryChange, cause automationCause,
) bool {
	job := audit.command.job
	fields, ok := data.(map[string]any)
	if !ok || tx == nil || tx != audit.command.tx || job.ID == "" || !crossSpaceStatusSystemActor(actor, job.TenantID) ||
		projectID != job.TargetProjectID || resource != audit.record || resource.Type != "work_item" ||
		resource.ID != job.TargetRecordID || resource.Revision != audit.command.recordRevision+1 || len(changes) != 0 {
		return false
	}
	switch eventType {
	case "work_item.node_completed":
		successors, ok := fields["selectedSuccessorIds"].([]string)
		return ok && len(fields) == 4 && fields["workflowId"] == audit.command.workflowID && fields["nodeId"] == audit.command.node.NodeID &&
			fields["attempt"] == audit.command.node.Attempt && slices.Equal(successors, audit.successors) && cause == audit.cause
	case "work_item.node_activated":
		nodeID, _ := fields["nodeId"].(string)
		attempt, _ := fields["attempt"].(int)
		expectedCause, known := audit.activated[recordNodeAttemptRef{NodeID: nodeID, Attempt: attempt}]
		return known && len(fields) == 3 && fields["workflowId"] == audit.command.workflowID && cause == expectedCause
	case "work_item.status_changed":
		return len(fields) == 2 && audit.from != audit.to && fields["previousStatus"] == audit.from && fields["status"] == audit.to &&
			cause == audit.cause
	default:
		return false
	}
}

func (audit crossSpaceNodeCompletionAudit) appendEvents(ctx context.Context, actor Principal, attempts []RecordNodeAttempt,
	completion map[string]any,
) error {
	appendEvent := func(ctx context.Context, eventType string, data map[string]any) error {
		return appendProjectEventWithChanges(ctx, audit.command.tx, actor, audit.command.job.TargetProjectID, eventType,
			audit.record, data, nil, audit)
	}
	if err := appendEvent(ctx, "work_item.node_completed", completion); err != nil {
		return err
	}
	for _, attempt := range attempts {
		if attempt.State == nodeActive {
			cause := mergeAutomationCause(automationCauseFrom(ctx, audit.command.tx, actor.TenantID), attempt.automationCause)
			activationContext := withAutomationCause(ctx, audit.command.tx, actor.TenantID, cause)
			if err := appendEvent(activationContext, "work_item.node_activated", map[string]any{
				"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": audit.command.workflowID,
			}); err != nil {
				return err
			}
		}
	}
	if audit.from != audit.to {
		return appendEvent(ctx, "work_item.status_changed", map[string]any{"previousStatus": audit.from, "status": audit.to})
	}
	return nil
}
