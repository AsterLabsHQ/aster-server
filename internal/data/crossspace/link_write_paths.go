package crossspace

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

type crossSpacePathCheck struct {
	relationID     string
	source, target linkRecord
	freshProjectID string
	overCapacity   bool
}

func (check crossSpacePathCheck) hasScope(ctx context.Context, tx *sql.Tx, tenantID string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM project_cross_space_field_bindings binding
		WHERE binding.tenant_id = $1 AND binding.relation_id = $2 AND binding.candidate_scope ? 'sharedPath'
		AND ((binding.project_id, binding.type_id) = ($3, $4) OR (binding.project_id, binding.type_id) = ($5, $6))
	)`, tenantID, check.relationID, check.source.ProjectID, check.source.TypeID, check.target.ProjectID, check.target.TypeID).Scan(&exists)
	return exists, err
}

// requireCrossSpacePath checks the current two-hop witness after acquiring the two project locks.
func (s *Service) requireCrossSpacePath(ctx context.Context, tx *sql.Tx, actor actor, check crossSpacePathCheck) error {
	canRead := true
	identity, member := actor.MemberID, actor.MemberID
	if actor.IsApplication() {
		identity, member = actor.InstallationID, ""
		if err := s.collaborators.LinkWrite.RequireWorkItemReadScope(ctx, tx, actor); err != nil {
			var domain *errs.Error
			if !errors.As(err, &domain) || domain.Code != "insufficient_scope" {
				return err
			}
			canRead = false
		}
	}
	// Project and endpoint selections are fixed per binding side. Keep them
	// as typed columns so all cases share the same static path witness query.
	const candidatePaths = `, scoped_bindings AS (
		SELECT binding.candidate_scope,
			CASE WHEN binding.project_id = $4 THEN $4 ELSE $9 END AS source_project,
			CASE WHEN binding.project_id = $4 THEN $5::uuid ELSE $10::uuid END AS source_record,
			CASE WHEN binding.project_id = $4 THEN $6::text ELSE $11::text END AS source_space,
			CASE WHEN binding.project_id = $4 THEN $7 ELSE $12 END AS source_type,
			CASE WHEN binding.project_id = $4 THEN $8::text ELSE $13::text END AS source_workflow,
			CASE WHEN binding.project_id = $4 THEN $9 ELSE $4 END AS target_project,
			CASE WHEN binding.project_id = $4 THEN $10::uuid ELSE $5::uuid END AS target_record,
			CASE WHEN binding.project_id = $4 THEN $11::text ELSE $6::text END AS target_space,
			CASE WHEN binding.project_id = $4 THEN $12 ELSE $7 END AS target_type,
			CASE WHEN binding.project_id = $4 THEN $13::text ELSE $8::text END AS target_workflow,
			binding.candidate_scope->'sharedPath'->>'sourceRelationId' AS source_hop,
			binding.candidate_scope->'sharedPath'->>'targetRelationId' AS target_hop
		FROM project_cross_space_field_bindings binding
		WHERE binding.tenant_id = $1 AND binding.relation_id = $3 AND binding.candidate_scope ? 'sharedPath'
		AND ((binding.project_id, binding.type_id) = ($4, $7) OR (binding.project_id, binding.type_id) = ($9, $12))
	) SELECT NOT EXISTS (
		SELECT 1 FROM scoped_bindings binding
		WHERE NOT ($15::boolean AND $3 <> binding.source_hop AND $3 <> binding.target_hop AND binding.source_hop <> binding.target_hop
			AND EXISTS (
				SELECT 1 FROM cross_space_candidate_path_mediators(
					$1, binding.source_hop, binding.source_project, binding.source_record, binding.source_space,
					binding.source_type, binding.source_workflow, NULL::jsonb, $14 = binding.source_project
				) source_hop
				JOIN LATERAL cross_space_candidate_path_mediators(
					$1, binding.target_hop, binding.target_project, binding.target_record, binding.target_space,
					binding.target_type, binding.target_workflow, NULL::jsonb, $14 = binding.target_project
				) target_hop USING (mediator_project_id, mediator_record_id)
				JOIN accessible_projects mediator_grant ON mediator_grant.id = source_hop.mediator_project_id
				JOIN records mediator ON (mediator.tenant_id, mediator.project_id, mediator.id) =
					($1, source_hop.mediator_project_id, source_hop.mediator_record_id)
				WHERE `
	visibility := authzsql.RowVisible(authzsql.Table("mediator"), authzsql.Ref("$16"), authzsql.Ref("mediator_grant.admin"), authzsql.NotDeleted)
	args := []any{
		actor.TenantID, identity, check.relationID,
		check.source.ProjectID, sql.NullString{String: check.source.ID, Valid: check.source.ID != ""}, check.source.SpaceID,
		check.source.TypeID, check.source.FlowKey, check.target.ProjectID, sql.NullString{String: check.target.ID, Valid: check.target.ID != ""},
		check.target.SpaceID, check.target.TypeID, check.target.FlowKey, check.freshProjectID, canRead, member,
	}
	var row *sql.Row
	if actor.IsApplication() {
		row = tx.QueryRowContext(ctx, `WITH `+crossSpaceApplicationProjectsSQL+candidatePaths+visibility+`)))`, args...)
	} else {
		row = tx.QueryRowContext(ctx, `WITH `+crossSpaceMemberProjectsSQL+candidatePaths+visibility+`)))`, args...)
	}
	var allowed bool
	if err := row.Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return crossSpaceLinkUnavailable()
	}
	return nil
}
