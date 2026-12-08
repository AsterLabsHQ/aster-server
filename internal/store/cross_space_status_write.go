package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/workitemkit"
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
	pipeline, err := recordPipelineFrom(ctx)
	if err != nil {
		return err
	}
	accessCtx, err := workItemAccessFromRecordAccess(access)
	if err != nil {
		return err
	}
	configRev := write.configRevision
	status := write.to
	_, err = pipeline.UpdateRecordTx(ctx, access.tx, workitemkit.UpdateRecordTxRequest{
		Access:         accessCtx,
		ConfigRevision: write.configRevision,
		RecordID:       write.job.TargetRecordID,
		Input: workitemkit.UpdateRecordTxInput{
			Status:                 &status,
			Revision:               write.revision,
			ExpectedConfigRevision: &configRev,
			CrossSpaceStatus: &workitemkit.CrossSpaceStatusWriteInput{
				Tx:             write.tx,
				JobID:          write.job.ID,
				TenantID:       write.job.TenantID,
				ProjectID:      write.job.TargetProjectID,
				RecordID:       write.job.TargetRecordID,
				WorkflowID:     write.workflowID,
				FromStatus:     write.from,
				ToStatus:       write.to,
				ConfigRevision: write.configRevision,
				Revision:       write.revision,
				Cause:          workitemkit.AutomationCause{ProjectID: write.cause.ProjectID, RunID: write.cause.RunID},
			},
		},
	})
	return err
}
