package workitem

import (
	"context"
	"slices"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

func (s *Service) checkBatch(ctx context.Context, access recordAccess, plan recordBatchUpdatePlan) (recordAccess, error) {
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, plan.configRevision)
	if err != nil {
		return access, err
	}
	ids, err := access.batchSprintEndpoints(ctx, definition, plan)
	if err != nil {
		return access, err
	}
	access, err = access.loadRecordFacts(ctx, ids, authzsql.Active, factRequest{plan: &plan, transitions: s.planningHooks.ReadTransitionGates})
	if err != nil {
		return access, err
	}
	claims := plan.newAttachmentClaims()
	for i := range plan.items {
		row := &plan.items[i]
		if plan.operation == recordBatchUpdateOperation {
			if row.rejected = row.resolve(ctx, access, plan.configRevision); row.rejected != nil {
				continue
			}
		}
		before := access.facts.records[row.id]
		if row.sprintOnly() {
			row.proposed = before
			continue
		}
		row.update.deferRecordAudienceCheck = true
		update := row.update
		update.batchTransitionAttachmentClaims = claims
		row.proposed, row.rejected = s.updateRecordInTransaction(ctx, access, plan.configRevision, row.id, update, true)
	}
	for _, row := range plan.items {
		if _, _, err := rejectionReason(row.rejected); err != nil {
			return access, err
		}
	}
	if err := access.checkBatchAudience(ctx, plan); err != nil {
		return access, err
	}
	if err := s.checkBatchSprints(ctx, access, plan); err != nil {
		return access, err
	}
	return access, nil
}

// The project write lock stabilizes the link graph. Acquire every record in
// one order, then fence the original audience groups before reading revisions.
func (access *recordAccess) lockBatchRecords(ctx context.Context, ids []string) error {
	tenant, project := access.actor.TenantID(), access.projectID
	if _, err := access.tx.ExecContext(ctx, `SELECT id FROM records
		WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[]) ORDER BY id FOR NO KEY UPDATE`,
		tenant, project, ids); err != nil {
		return err
	}
	if access.admin || access.actor.IsApplication() {
		return nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT DISTINCT unnest(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`)
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, tenant, project, ids)
	groups, err := scanRows(rows, err, func(row scanner) (string, error) { var id string; err := row.Scan(&id); return id, err })
	if err != nil {
		return err
	}
	// Pin the grants used by every action and field in the same lock order
	// as row visibility. A membership granted concurrently cannot authorize
	// an edit unless its group was part of this lock set.
	active, err := activePermissionGroupIDs(ctx, access.tx, access.actor, project, "")
	if err != nil {
		return err
	}
	if err := access.lockRecordVisibilityGroups(ctx, append(groups, active...)); err != nil {
		return err
	}
	if len(active) > 0 {
		current, err := activePermissionGroupIDs(ctx, access.tx, access.actor, project, "")
		if err != nil {
			return err
		}
		active = slices.DeleteFunc(active, func(id string) bool { return !slices.Contains(current, id) })
	}
	// Never retain the directory used to discover the lock set. Only the
	// groups that survived the locked read can authorize this selection.
	locked := append(authzread.ProjectGroups{}, active...)
	access.groupAccess, access.groupsLocked = &locked, true
	return nil
}

func (access recordAccess) checkBatchAudience(ctx context.Context, plan recordBatchUpdatePlan) error {
	proposed := make([]workitembiz.Record, len(plan.items))
	for i, row := range plan.items {
		if row.rejected == nil {
			proposed[i] = row.proposed
		}
	}
	denied, err := access.deniedAudiences(ctx, proposed)
	if err != nil {
		return err
	}
	for i := range denied {
		plan.items[i].rejected = recordAudienceForbidden()
	}
	return nil
}
