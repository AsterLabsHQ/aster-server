package store

import (
	"context"

	"ones.local/backend/internal/authzsql"
)

func projectRecordPlanPublicRevisions(ctx context.Context, access recordAccess, rootID string, rows []RecordPlanRow) (WorkItemRevision, error) {
	records := make([]string, 0, len(rows))
	var targets []planActivityEndpoint
	for _, row := range rows {
		if row.Kind == "work_item" || row.Kind == "task" {
			records = append(records, row.RecordID)
		}
		if row.CanEditActivityDependencies || row.CanEditTaskDependencies {
			targets = append(targets, planActivityEndpoint{recordID: row.RecordID, nodeID: row.NodeID})
		}
	}
	workItems, err := access.loadWorkItemRevisions(ctx, records, authzsql.Active)
	if err != nil {
		return "", err
	}
	activityRevisions, err := access.loadPlanActivityRevisions(ctx, rootID, targets, workItems)
	if err != nil {
		return "", err
	}
	for i := range rows {
		row := &rows[i]
		if row.Kind == "work_item" || row.Kind == "task" {
			row.WorkItemRevision = workItems[row.RecordID]
			if !row.WorkItemRevision.Valid() {
				return "", invisibleRecord()
			}
		}
		row.ActivityRevision = activityRevisions[planActivityEndpoint{recordID: row.RecordID, nodeID: row.NodeID}]
	}
	revision := workItems[rootID]
	if !revision.Valid() {
		return "", invisibleRecord()
	}
	return revision, nil
}

// Plan mutations that consume a read-side proof also require an installation's
// work-item read scope. Project write admission has already locked the grant.
func (access recordAccess) requirePlanMutationReadScope(ctx context.Context) error {
	if !access.actor.IsApplication() {
		return nil
	}
	return appInstallationAccess(ctx, access.tx, access.actor, ApplicationScopeWorkItemsRead, false)
}
