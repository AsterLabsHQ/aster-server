package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/workitemkit"
)

type nodeIntentCoordinate struct {
	tenantID, projectID, id, memberID string
}

type nodeIntentJob struct {
	nodeIntentCoordinate
	operation           string
	projectRevision     int64
	memberFence         []byte
	itemCount, failures int
	expired             bool
}

type nodeIntentItem struct {
	recordID, nodeID string
	attempt          int
	fence            []byte
	input            RecordNodeActionInput
}

// claimNodeIntentAuthority never borrows a worker/admin Principal. The
// workitem domain worker claimed a row naming a pending member command;
// current same-transaction member authority and its exact durable admission
// fences are still required before Execute replays the member's actions.
func (s *Store) claimNodeIntentAuthority(ctx context.Context, tx *sql.Tx, claim workitemkit.NodeIntentClaim) (workitemkit.NodeIntentAuthority, error) {
	ctx = s.withNotificationWriter(ctx)
	actor := Principal{TenantID: claim.TenantID, MemberID: claim.MemberID, RequestID: claim.ID}
	access, revision, err := loadNodeActionMemberAccess(ctx, tx, actor, claim.ProjectID)
	if err != nil {
		return workitemkit.NodeIntentAuthority{}, err
	}
	memberFence, err := access.nodeIntentMemberFence(ctx)
	if err != nil {
		return workitemkit.NodeIntentAuthority{}, err
	}
	return workitemkit.NodeIntentAuthority{
		ProjectRevision: revision,
		MemberFence:     memberFence,
		Execute: func(ctx context.Context, job workitemkit.NodeIntentJob) error {
			return executeClaimedNodeIntent(s.withNotificationWriter(ctx), access, nodeIntentJob{
				nodeIntentCoordinate: nodeIntentCoordinate{tenantID: job.TenantID, projectID: job.ProjectID, id: job.ID, memberID: job.MemberID},
				operation:            job.Operation,
				projectRevision:      job.ProjectRevision,
				memberFence:          job.MemberFence,
				itemCount:            job.ItemCount,
				failures:             job.Failures,
				expired:              job.Expired,
			})
		},
	}, nil
}

func executeClaimedNodeIntent(ctx context.Context, access recordAccess, job nodeIntentJob) error {
	if access.tx == nil || access.actor.TenantID != job.tenantID || access.actor.MemberID != job.memberID || access.projectID != job.projectID {
		return errors.New("node intent does not match its transaction authority")
	}
	items, err := queryRows(ctx, access.tx, func(row scanner) (nodeIntentItem, error) {
		var item nodeIntentItem
		var raw []byte
		if err := row.Scan(&item.recordID, &item.nodeID, &item.attempt, &item.fence, &raw); err != nil {
			return nodeIntentItem{}, err
		}
		err := json.Unmarshal(raw, &item.input)
		return item, err
	}, `SELECT record_id::text,node_id,attempt,authorization_fence,input FROM record_node_intent_items
        WHERE (tenant_id,project_id,intent_id)=($1,$2,$3) ORDER BY record_id`, job.tenantID, job.projectID, job.id)
	if err != nil {
		return err
	}
	if len(items) != job.itemCount || len(items) == 0 {
		return errors.New("node intent has incomplete item scope")
	}
	attachments := make(map[string]string)
	// Preview all items against the project's initial state. No gate may
	// observe writes from another item during this validation.
	for _, item := range items {
		prepared, err := prepareNodeIntentItem(ctx, access, job, item)
		if err != nil {
			return err
		}
		if err := prepared.access.previewPreparedRecordNodeAction(ctx, prepared.action, attachments); err != nil {
			return err
		}
	}
	// Replay native mutation on fresh facts under the same project lock;
	// reconciliation may have advanced a later work item's private row CAS.
	for _, item := range items {
		prepared, err := prepareNodeIntentItem(ctx, access, job, item)
		if err != nil {
			return err
		}
		if _, err := prepared.action.apply(ctx, prepared.access); err != nil {
			return err
		}
		for _, consent := range prepared.consumed {
			if err := persistNodeIntentOutcome(ctx, access.tx, consent, "applied", "", false); err != nil {
				return err
			}
		}
	}
	return nil
}

func nodeIntentDomainError(err error) bool {
	var problem *Error
	return errors.As(err, &problem) && (problem.Status >= 400 && problem.Status < 500)
}

func persistNodeIntentOutcome(ctx context.Context, tx *sql.Tx, job nodeIntentJob, state, diagnostic string,
	technical bool,
) error {
	intentWriter, err := recordNodeIntentWriterFrom(ctx)
	if err != nil {
		return err
	}
	failures := 0
	delay := 30
	if technical {
		failures = job.failures + 1
		delay = min(120, 1<<min(failures, 7))
	}
	return intentWriter.PersistNodeIntentOutcomeTx(ctx, tx, workitemkit.NodeIntentOutcome{
		TenantID: job.tenantID, ProjectID: job.projectID, ID: job.id,
		State: state, Diagnostic: diagnostic, Failures: failures, DelaySeconds: delay,
	})
}
