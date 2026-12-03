package store

import "context"

func (access recordAccess) requireCompleteRecordLifecycleTopology(ctx context.Context) error {
	denied := recordLifecycleTopologyAuthorityRequired()
	if !access.admin || access.actor.IsApplication() {
		return denied
	}
	// Public writers take the tenant directory guard before acquiring the
	// project and its direct administrator grant. Lock the exact tenant grant
	// for the rest of the same transaction when the operation needs it.
	return requireCompleteProjectTenantAdmin(ctx, access.tx, access.actor, access.writing, denied)
}

func (access recordAccess) requireRecordLifecycleTopology(ctx context.Context, record Record, action string) error {
	if action == "restore" || action == recordRecoverAction {
		// Non-task types cannot carry task ownership or predecessor links.
		// Definition publication preserves that classification even while a
		// work item of the type only survives as a tombstone.
		var task bool
		err := access.tx.QueryRowContext(ctx, `SELECT is_task FROM entity_types
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, access.actor.TenantID, access.projectID, record.TypeID).Scan(&task)
		if err != nil || !task {
			return err
		}
	}
	return access.requireCompleteRecordLifecycleTopology(ctx)
}
