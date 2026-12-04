package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"ones.local/backend/internal/authzsql"
)

// Only the current deletion instance enters this actor-bound token. Field
// and plan edits cannot mark a receipt stale or reveal an earlier instance.
func (access recordAccess) workItemRecycleRevision(recordID string, stamp string) WorkItemRevision {
	input := strings.Join([]string{
		"work-item-recover-v1", access.actor.TenantID, access.projectID, recordID, access.memberID(),
		stamp,
	}, "\x00")
	digest := sha256.Sum256([]byte(input))
	return WorkItemRevision(hex.EncodeToString(digest[:]))
}

// IDs come from the authorized recover target or the checked delete batch.
func (access recordAccess) workItemRecycleBatchRevisions(ctx context.Context, ids []string) ([]WorkItemBatchItem, error) {
	items, err := queryRows(ctx, access.tx, func(row scanner) (WorkItemBatchItem, error) {
		var id string
		var stamp string
		if err := row.Scan(&id, &stamp); err != nil {
			return WorkItemBatchItem{}, err
		}
		return WorkItemBatchItem{ID: id, Revision: access.workItemRecycleRevision(id, stamp)}, nil
	}, `SELECT r.id,r.record_recycle_stamp::text FROM unnest($3::uuid[]) WITH ORDINALITY AS selected(id,position)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,selected.id)
		WHERE `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted)+` ORDER BY selected.position`,
		access.actor.TenantID, access.projectID, ids)
	if err == nil && len(items) != len(ids) {
		return nil, invisibleRecord()
	}
	return items, err
}

// Changes were authorized against the original graph. A completed action can
// contract that graph, so keep an input ID while withholding its unavailable
// post-command revision. Replay still requires current authority for all rows.
func (access recordAccess) lifecycleResultRevisions(ctx context.Context, ids []string) ([]WorkItemBatchItem, error) {
	revisions, err := access.loadWorkItemRevisions(ctx, ids, authzsql.NotDeleted)
	if err != nil {
		return nil, err
	}
	items := make([]WorkItemBatchItem, 0, len(ids))
	for _, id := range ids {
		items = append(items, WorkItemBatchItem{ID: id, Revision: revisions[id]})
	}
	return items, nil
}

func (access recordAccess) requireLifecycleRevision(ctx context.Context, recordID, action string, expected WorkItemRevision) error {
	var revision WorkItemRevision
	if action == recordRecoverAction {
		items, err := access.workItemRecycleBatchRevisions(ctx, []string{recordID})
		if err != nil {
			return err
		}
		revision = items[0].Revision
	} else {
		current, err := access.workItemRevision(ctx, recordID, authzsql.NotDeleted)
		if err != nil {
			return err
		}
		revision = current
	}
	if revision != expected {
		return staleRecordRecycleRevision()
	}
	return nil
}
