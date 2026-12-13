package crossspace

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

type sharedPathFamily struct {
	spaceID, projectID, typeID string
}

func sharedPathEndpointFamily(endpoint CrossSpaceRelationEndpoint) sharedPathFamily {
	return sharedPathFamily{endpoint.SpaceID, endpoint.ProjectID, endpoint.TypeID}
}

type crossSpaceSharedPathHop struct {
	id, name string
	from, to CrossSpaceRelationEndpoint
}

type sharedPathEndpointNames struct {
	space, kind string
}

type crossSpaceSharedPathCatalog struct {
	hops      map[sharedPathFamily][]crossSpaceSharedPathHop
	endpoints map[sharedPathFamily]sharedPathEndpointNames
	options   map[string][]CrossSpaceCandidateSharedPathOption
}

func loadCrossSpaceSharedPathCatalog(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	localRelations []crossspacebiz.CrossSpaceRelation) (*crossSpaceSharedPathCatalog, error) {
	peers := make(map[string]bool)
	for _, relation := range localRelations {
		if relation.Source.SpaceID == spaceID {
			peers[relation.Target.SpaceID] = true
		} else {
			peers[relation.Source.SpaceID] = true
		}
	}
	if len(peers) < 2 {
		return nil, nil
	}
	// The candidate and mediator are both in different counterpart spaces of local relations.
	rows, err := tx.QueryContext(ctx, `SELECT `+crossSpaceRelationColumns+`
		FROM cross_space_relations WHERE tenant_id = $1 AND state = 'active'
		AND source_space_id = ANY($2::text[]) AND target_space_id = ANY($2::text[]) ORDER BY name, id`,
		tenantID, slices.Collect(maps.Keys(peers)))
	if err != nil {
		return nil, err
	}
	peerRelations, err := platformdb.ScanRows(rows, scanCrossSpaceRelation)
	if err != nil || len(peerRelations) == 0 {
		return nil, err
	}
	catalog := &crossSpaceSharedPathCatalog{
		hops:      make(map[sharedPathFamily][]crossSpaceSharedPathHop),
		endpoints: make(map[sharedPathFamily]sharedPathEndpointNames),
		options:   make(map[string][]CrossSpaceCandidateSharedPathOption),
	}
	for _, relations := range [][]crossspacebiz.CrossSpaceRelation{localRelations, peerRelations} {
		for _, relation := range relations {
			source := sharedPathEndpointFamily(relation.Source)
			target := sharedPathEndpointFamily(relation.Target)
			catalog.hops[source] = append(catalog.hops[source], crossSpaceSharedPathHop{relation.ID, relation.Name, relation.Source, relation.Target})
			catalog.hops[target] = append(catalog.hops[target], crossSpaceSharedPathHop{relation.ID, relation.ReverseName, relation.Target, relation.Source})
		}
	}
	return catalog, nil
}

func (catalog *crossSpaceSharedPathCatalog) relationOptions(ctx context.Context, tx *sql.Tx, actor actor,
	spaceID string, relation crossspacebiz.CrossSpaceRelation, bindings crossspacetx.BindingCollaborators) ([]CrossSpaceCandidateSharedPathOption, error) {
	if catalog == nil {
		return nil, nil
	}
	if options, ok := catalog.options[relation.ID]; ok {
		return options, nil
	}
	source, target := relation.Source, relation.Target
	if target.SpaceID == spaceID {
		source, target = target, source
	}
	// Index the second hop by its mediator endpoint to avoid pairing unrelated families.
	targetHops := make(map[sharedPathFamily][]crossSpaceSharedPathHop)
	for _, hop := range catalog.hops[sharedPathEndpointFamily(target)] {
		if hop.id != relation.ID && hop.to.SpaceID != spaceID && sharedPathWorkflowsOverlap(target.WorkflowIDs, hop.from.WorkflowIDs) {
			family := sharedPathEndpointFamily(hop.to)
			targetHops[family] = append(targetHops[family], hop)
		}
	}
	var options []CrossSpaceCandidateSharedPathOption
	for _, first := range catalog.hops[sharedPathEndpointFamily(source)] {
		if first.id == relation.ID || !sharedPathWorkflowsOverlap(source.WorkflowIDs, first.from.WorkflowIDs) {
			continue
		}
		for _, second := range targetHops[sharedPathEndpointFamily(first.to)] {
			if first.id == second.id || !sharedPathWorkflowsOverlap(first.to.WorkflowIDs, second.to.WorkflowIDs) {
				continue
			}
			peerNames, err := catalog.endpointNames(ctx, tx, actor, target, bindings)
			if err != nil {
				return nil, err
			}
			if peerNames.kind == "" {
				catalog.options[relation.ID] = nil
				return nil, nil
			}
			viaNames, err := catalog.endpointNames(ctx, tx, actor, first.to, bindings)
			if err != nil {
				return nil, err
			}
			if viaNames.kind != "" {
				options = append(options, CrossSpaceCandidateSharedPathOption{
					CrossSpaceCandidateSharedPath: CrossSpaceCandidateSharedPath{SourceRelationID: first.id, TargetRelationID: second.id},
					SourceRelationName:            first.name, TargetRelationName: second.name,
					ViaSpaceID: first.to.SpaceID, ViaTypeID: first.to.TypeID, ViaSpaceName: viaNames.space, ViaTypeName: viaNames.kind,
				})
			}
		}
	}
	catalog.options[relation.ID] = options
	return options, nil
}

func (catalog *crossSpaceSharedPathCatalog) endpointNames(ctx context.Context, tx *sql.Tx, actor actor,
	endpoint CrossSpaceRelationEndpoint, bindings crossspacetx.BindingCollaborators) (sharedPathEndpointNames, error) {
	family := sharedPathEndpointFamily(endpoint)
	if names, ok := catalog.endpoints[family]; ok {
		return names, nil
	}
	endpoint.WorkflowIDs = nil
	kind, err := bindings.ReadPublicCandidateType(ctx, tx, actor, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) {
		catalog.endpoints[family] = sharedPathEndpointNames{}
		return sharedPathEndpointNames{}, nil
	}
	if err != nil {
		return sharedPathEndpointNames{}, err
	}
	space, err := bindings.ReadCandidateSpaceName(ctx, tx, actor, endpoint.SpaceID)
	if unavailableCrossSpaceCandidateDefinition(err) {
		catalog.endpoints[family] = sharedPathEndpointNames{}
		return sharedPathEndpointNames{}, nil
	}
	if err != nil {
		return sharedPathEndpointNames{}, err
	}
	names := sharedPathEndpointNames{space, kind.Name}
	catalog.endpoints[family] = names
	return names, nil
}

func sharedPathWorkflowsOverlap(a, b []string) bool {
	return len(a) == 0 || len(b) == 0 || slices.ContainsFunc(a, func(id string) bool { return slices.Contains(b, id) })
}

func unavailableCrossSpaceCandidateDefinition(err error) bool {
	var failure *errs.Error
	return errors.As(err, &failure) && (failure.Code == "space_not_found" || failure.Code == "project_not_found" ||
		failure.Code == "cross_space_relation_definition_not_found" || failure.Code == "work_item_type_disabled")
}
