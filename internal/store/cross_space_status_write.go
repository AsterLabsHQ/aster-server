package store

import (
	"context"
	"database/sql"
	"time"
)

// A flow worker mints a status command after checking the current rule, edge,
// origin event, pinned workflows and target status history under its locks.
type crossSpaceStatusWrite struct {
	tx                       *sql.Tx
	job                      crossSpaceSyncJob
	workflowID, from, to     string
	configRevision, revision int64
	cause                    automationCause
}

func newCrossSpaceStatusWrite(tx *sql.Tx, job crossSpaceSyncJob, edge CrossSpaceFlowTarget,
	target crossSpaceSyncRecord, cause automationCause,
) (crossSpaceStatusWrite, error) {
	if tx == nil || job.ID == "" || job.TenantID == "" || job.RelationID == "" || job.EdgeID == "" ||
		job.WorkflowRuleID == "" || job.SourceEventID == "" || job.TargetEventID != "" ||
		job.SourceProjectID == "" || job.SourceRecordID == "" || job.SourceProjectID == job.TargetProjectID ||
		job.GrantRevision < 1 || job.RuleRevision < 1 || job.SourceRevision < 1 || job.TargetRevision < 1 ||
		(job.Direction != CrossSpaceSyncSourceToTarget && job.Direction != CrossSpaceSyncTargetToSource) ||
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

func crossSpaceStatusSystemActor(actor Principal, tenantID string) bool {
	return actor == (Principal{TenantID: tenantID})
}

func (write crossSpaceStatusWrite) apply(ctx context.Context, access recordAccess) error {
	update, err := normalizeRecordUpdate(access.actor, UpdateRecordInput{
		Status: &write.to, Revision: write.revision, ExpectedConfigRevision: &write.configRevision,
	})
	if err != nil {
		return err
	}
	_, err = applyRecordUpdate(ctx, access, write.configRevision, write.job.TargetRecordID, update, false, &write)
	return err
}

func (write crossSpaceStatusWrite) matches(ctx context.Context, access recordAccess, configRevision int64, recordID string, input recordUpdate, dryRun bool) bool {
	return write.tx != nil && write.tx == access.tx && write.job.ID != "" && write.job.TenantID != "" &&
		crossSpaceStatusSystemActor(access.actor, write.job.TenantID) && automationCauseFrom(ctx, access.tx, access.actor.TenantID) == write.cause &&
		access.writing && !access.admin && !access.projectEditor &&
		write.job.TargetProjectID == access.projectID && write.job.TargetRecordID == recordID &&
		configRevision == write.configRevision && input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision == write.configRevision &&
		input.Revision == write.revision && input.Status != nil && *input.Status == write.to &&
		!dryRun && !input.batch && !input.scheduleProvided && !input.deferRecordAudienceCheck &&
		input.Title == nil && input.Values == nil && input.TransitionValues == nil && input.BusinessLineID == nil &&
		input.Schedule == nil && input.AssigneeIDs == nil && input.RoleAssignments == nil && input.RoleAppearanceOverrides == nil &&
		input.roleAssignmentPatchID == "" && len(input.batchTransitionAttachmentClaims) == 0 && len(input.removedDeliverableLinks) == 0
}

func (write crossSpaceStatusWrite) audit(archivedAt *time.Time, archiveOnEnter bool, cause automationCause) crossSpaceStatusAudit {
	receipt := crossSpaceStatusAudit{
		tx: write.tx, tenantID: write.job.TenantID, projectID: write.job.TargetProjectID, jobID: write.job.ID,
		record: eventResource{Type: "work_item", ID: write.job.TargetRecordID, Revision: write.revision + 1},
		from:   write.from, to: write.to, cause: cause,
	}
	if archiveOnEnter && archivedAt != nil {
		receipt.archivedAt = *archivedAt
	}
	return receipt
}

type crossSpaceStatusAudit struct {
	tx                         *sql.Tx
	tenantID, projectID, jobID string
	record                     eventResource
	from, to                   string
	archivedAt                 time.Time
	cause                      automationCause
}

func (audit crossSpaceStatusAudit) syncJobID() string { return audit.jobID }

func (audit crossSpaceStatusAudit) matches(tx *sql.Tx, actor Principal, projectID, eventType string, resource eventResource,
	data any, changes []RecordHistoryChange, cause automationCause,
) bool {
	if tx == nil || audit.tx != tx || audit.jobID == "" || audit.tenantID == "" || !crossSpaceStatusSystemActor(actor, audit.tenantID) ||
		cause != audit.cause || audit.projectID != projectID || resource != audit.record || resource.Type != "work_item" || resource.ID == "" ||
		resource.Revision < 1 || len(changes) != 0 {
		return false
	}
	switch eventType {
	case "work_item.status_changed":
		edge, ok := data.(map[string]any)
		return ok && len(edge) == 2 && edge["previousStatus"] == audit.from && edge["status"] == audit.to
	case "work_item.archived":
		archive, ok := data.(map[string]time.Time)
		return ok && len(archive) == 1 && !audit.archivedAt.IsZero() && archive["archivedAt"].Equal(audit.archivedAt)
	default:
		return false
	}
}
