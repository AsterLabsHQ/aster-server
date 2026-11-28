package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// All expressions are fixed SQL fragments chosen by the query, not caller data.
type crossSpacePathEndpointSQL struct {
	project, record, space, kind, template, definitionProject, workflow, draft, fresh string
}

func crossSpaceDraftPathLinks(ctx context.Context, access recordAccess, anchor crossSpaceLinkRecord, kind SpaceType,
	bindings map[string]string, queriedRelation string, values map[string][]CrossSpaceFieldValue) ([]byte, error) {
	if len(values) == 0 {
		return nil, nil
	}
	witnesses := make(map[string][]CrossSpaceFieldValue)
	for _, field := range kind.CrossSpaceFields {
		inputs := values[field.ID]
		relationID := bindings[field.ID]
		if len(inputs) == 0 || relationID == "" || relationID == queriedRelation || !field.applies("create", anchor.flowKey) {
			continue
		}
		relation, err := loadCrossSpaceRelation(ctx, access.tx, access.actor.TenantID, relationID, false)
		if err != nil {
			if isCrossSpaceDraftPathDenial(err) {
				continue
			}
			return nil, err
		}
		ownerEndpoint, peerEndpoint, ownerMax, peerMax, outbound := relation.Source, relation.Target, relation.SourceMax, relation.TargetMax, true
		if anchor.matches(relation.Target) {
			ownerEndpoint, peerEndpoint, ownerMax, peerMax, outbound = relation.Target, relation.Source, relation.TargetMax, relation.SourceMax, false
		}
		if relation.State != crossSpaceRelationActive || !anchor.matches(ownerEndpoint) || (ownerMax != nil && len(inputs) > *ownerMax) {
			continue
		}
		for _, input := range inputs {
			err := checkCrossSpaceDraftPathWitness(ctx, access, anchor, peerEndpoint, relationID, peerMax, outbound, input)
			if isCrossSpaceDraftPathDenial(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			witnesses[relationID] = append(witnesses[relationID], input)
		}
	}
	return json.Marshal(witnesses)
}

func isCrossSpaceDraftPathDenial(err error) bool {
	var domain *Error
	return errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404)
}

func checkCrossSpaceDraftPathWitness(ctx context.Context, access recordAccess, anchor crossSpaceLinkRecord, peerEndpoint CrossSpaceRelationEndpoint,
	relationID string, peerMax *int, outbound bool, input CrossSpaceFieldValue) error {
	actor, tx := access.actor, access.tx
	revision, editor, err := authorizeRecordForm(ctx, tx, actor, input.ProjectID, true)
	if err != nil {
		return err
	}
	if !editor || revision == 0 {
		return crossSpaceLinkUnavailable()
	}
	peer, err := readCrossSpaceLinkAnchor(ctx, tx, actor, input.ProjectID, input.RecordID)
	if err != nil {
		return err
	}
	if peer.typeDisabled || !peer.matches(peerEndpoint) {
		return crossSpaceLinkUnavailable()
	}
	peerAccess, err := loadRecordAccess(ctx, tx, actor, input.ProjectID)
	if err != nil {
		return err
	}
	policy, err := peerAccess.loadRecordActionAccess(ctx, peer.ID)
	if err != nil {
		return err
	}
	if policy.policy.Update != nil {
		record, err := findRecord(ctx, tx, actor.TenantID, peer.ProjectID, peer.ID)
		if err != nil {
			return err
		}
		if err := policy.require(ctx, peerAccess, record, policy.policy.Update, false); err != nil {
			return err
		}
	}
	if peerMax != nil {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM cross_space_record_links
			WHERE tenant_id = $1 AND relation_id = $2 AND (
				($5::boolean AND (target_project_id, target_record_id) = ($3, $4)) OR
				(NOT $5::boolean AND (source_project_id, source_record_id) = ($3, $4)))`,
			actor.TenantID, relationID, peer.ProjectID, peer.ID, outbound).Scan(&count); err != nil {
			return err
		}
		if count >= *peerMax {
			return crossSpaceLinkUnavailable()
		}
	}
	return requireCrossSpaceCandidateScopes(ctx, tx, actor.TenantID, relationID, anchor, peer, true)
}

func (endpoint crossSpacePathEndpointSQL) mediators(tenant, relation string) string {
	return fmt.Sprintf(`cross_space_candidate_path_mediators(%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)`,
		tenant, relation, endpoint.project, endpoint.record, endpoint.space, endpoint.kind,
		endpoint.template, endpoint.definitionProject, endpoint.workflow, endpoint.draft, endpoint.fresh)
}

func crossSpaceSharedPathSQL(scope, relation, tenant, member, canRead string, source, target crossSpacePathEndpointSQL) string {
	path := scope + "->'sharedPath'"
	sourceHop := "(" + path + "->>'sourceRelationId')"
	targetHop := "(" + path + "->>'targetRelationId')"
	return fmt.Sprintf(`(NOT COALESCE(%[1]s ? 'sharedPath', false) OR (
		(%[2]s) AND %[3]s <> %[4]s AND %[3]s <> %[5]s AND %[4]s <> %[5]s
		AND EXISTS (
			SELECT 1 FROM %[6]s source_hop
			JOIN LATERAL %[7]s target_hop USING (mediator_project_id, mediator_record_id)
			JOIN accessible_projects mediator_grant ON mediator_grant.id = source_hop.mediator_project_id
			JOIN records mediator ON (mediator.tenant_id, mediator.project_id, mediator.id) =
				(%[8]s, source_hop.mediator_project_id, source_hop.mediator_record_id)
			WHERE %[9]s
		)
	))`, scope, canRead, relation, sourceHop, targetHop, source.mediators(tenant, sourceHop), target.mediators(tenant, targetHop), tenant,
		recordVisibilitySQL("mediator", member, "mediator_grant.admin"))
}

type crossSpacePathCheck struct {
	relationID     string
	source, target crossSpaceLinkRecord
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

func (check crossSpacePathCheck) require(ctx context.Context, tx *sql.Tx, actor Principal) error {
	canRead := true
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "insufficient_scope" {
				return err
			}
			canRead = false
		}
	}
	projects, identity, member := crossSpaceAccessibleProjects(actor)
	source := crossSpacePathEndpointSQL{
		project: "$4", record: "$5", space: "$6", kind: "$7", template: "$8", definitionProject: "$18",
		workflow: "$9", draft: "NULL::jsonb", fresh: "$16 = $4",
	}
	target := crossSpacePathEndpointSQL{
		project: "$10", record: "$11", space: "$12", kind: "$13", template: "$14", definitionProject: "$19",
		workflow: "$15", draft: "NULL::jsonb", fresh: "$16 = $10",
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `WITH `+projects+` SELECT NOT EXISTS (
		SELECT 1 FROM project_cross_space_field_bindings binding
		WHERE binding.tenant_id = $1 AND binding.relation_id = $3 AND binding.candidate_scope ? 'sharedPath'
		AND ((binding.project_id, binding.type_id) = ($4, $7) OR (binding.project_id, binding.type_id) = ($10, $13))
		AND NOT CASE WHEN binding.project_id = $4 THEN `+
		crossSpaceSharedPathSQL("binding.candidate_scope", "$3", "$1", member, "$17::boolean", source, target)+` ELSE `+
		crossSpaceSharedPathSQL("binding.candidate_scope", "$3", "$1", member, "$17::boolean", target, source)+` END)`,
		actor.TenantID, identity, check.relationID, check.source.ProjectID, sql.NullString{String: check.source.ID, Valid: check.source.ID != ""}, check.source.SpaceID,
		check.source.TypeID, check.source.templateID, check.source.flowKey, check.target.ProjectID, sql.NullString{String: check.target.ID, Valid: check.target.ID != ""},
		check.target.SpaceID, check.target.TypeID, check.target.templateID, check.target.flowKey, check.freshProjectID, canRead,
		check.source.definitionProjectID, check.target.definitionProjectID).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return crossSpaceLinkUnavailable()
	}
	return nil
}
