package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"ones.local/backend/internal/crossspacekit"
)

const (
	crossSpaceRelationPending = crossspacekit.RelationPending
	crossSpaceRelationActive  = crossspacekit.RelationActive
	crossSpaceRelationRevoked = crossspacekit.RelationRevoked
)

type CrossSpaceRelationEndpoint = crossspacekit.CrossSpaceRelationEndpoint
type CrossSpaceRelation = crossspacekit.CrossSpaceRelation
type CreateCrossSpaceRelationInput = crossspacekit.CreateCrossSpaceRelationInput

const crossSpaceRelationColumns = `id, name, reverse_name,
	source_space_id, source_project_id, source_type_id, to_jsonb(source_workflow_ids),
	target_space_id, target_project_id, target_type_id, to_jsonb(target_workflow_ids),
	source_max, target_max, state, revision`

func scanCrossSpaceRelation(row scanner) (CrossSpaceRelation, error) {
	return crossspacekit.ScanRelation(row)
}

func loadCrossSpaceRelation(ctx context.Context, tx *sql.Tx, tenantID, relationID string, lock bool) (CrossSpaceRelation, error) {
	query := `SELECT ` + crossSpaceRelationColumns + ` FROM cross_space_relations WHERE tenant_id = $1 AND id = $2`
	if lock {
		query += ` FOR UPDATE`
	}
	relation, err := scanCrossSpaceRelation(tx.QueryRowContext(ctx, query, tenantID, relationID))
	if errors.Is(err, sql.ErrNoRows) {
		return CrossSpaceRelation{}, crossSpaceRelationNotFound()
	}
	return relation, err
}

func crossSpaceRelationNotFound() error {
	return missing("cross_space_relation_not_found", "跨空间关系不存在或无法访问")
}

func readCrossSpaceRelationEndpoint(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint, lockGroups bool) (int64, ProjectDefinition, ProjectWorkItemType, error) {
	space, err := spaceAccess(ctx, tx, actor, endpoint.SpaceID, false)
	if err != nil {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, actor.TenantID, endpoint)
	if err != nil {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	if space.Role != "admin" && len(kind.ReadGroupIDs) != 0 {
		allowed, err := matchesPermissionGroup(ctx, tx, actor, permissionGroupScope{spaceID: endpoint.SpaceID}, kind.ReadGroupIDs, lockGroups)
		if err != nil {
			return 0, ProjectDefinition{}, ProjectWorkItemType{}, err
		}
		if !allowed {
			return 0, ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
		}
	}
	if slices.ContainsFunc(endpoint.WorkflowIDs, func(id string) bool { return !slices.Contains(kind.WorkflowIDs, id) }) {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
	}
	if kind.Disabled {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, conflict(workItemTypeDisabledCode, "跨空间关系的一端工作项类型已停用，请启用并发布后重试")
	}
	return revision, definition, kind, nil
}

// Callers must authorize access separately. Synchronization only uses a remote
// snapshot to recheck data the endpoint administrator explicitly granted.
func readCrossSpaceEndpointDefinition(ctx context.Context, tx *sql.Tx, tenantID string, endpoint CrossSpaceRelationEndpoint) (int64, ProjectDefinition, ProjectWorkItemType, error) {
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT `+projectDefinitionRevisionSQL("project.tenant_id", "project.id", "project.current_config_revision")+`
		FROM active_projects project
		WHERE (project.tenant_id, project.space_id, project.id) = ($1, $2, $3)`,
		tenantID, endpoint.SpaceID, endpoint.ProjectID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
	}
	if err != nil {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	definition, err := loadProjectDefinition(ctx, tx, tenantID, endpoint.ProjectID, revision)
	if err != nil {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	index := slices.IndexFunc(definition.Types, func(kind ProjectWorkItemType) bool { return kind.ID == endpoint.TypeID })
	if index < 0 {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
	}
	return revision, definition, definition.Types[index], nil
}

func crossSpaceRelationDefinitionNotFound() error {
	return missing("cross_space_relation_definition_not_found", "已发布的工作项类型或流程不存在或无法访问")
}

func lockCrossSpaceDefinitionProjects(ctx context.Context, tx *sql.Tx, tenantID string, endpoints ...CrossSpaceRelationEndpoint) error {
	ids, spaces := make([]string, 0, len(endpoints)), make([]string, 0, len(endpoints))
	for _, endpoint := range endpoints {
		ids, spaces = append(ids, endpoint.ProjectID), append(spaces, endpoint.SpaceID)
	}
	locked, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT project.id FROM projects project JOIN unnest($2::text[], $3::text[]) endpoint(id, space_id)
		ON (project.id, project.space_id) = (endpoint.id, endpoint.space_id)
		WHERE project.tenant_id = $1 ORDER BY project.id COLLATE "C" FOR UPDATE OF project`, tenantID, ids, spaces)
	if err == nil && len(locked) != len(ids) {
		return crossSpaceRelationDefinitionNotFound()
	}
	return err
}

func requireCrossSpaceEndpointProjectAdmin(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint) error {
	_, err := requireConfigAdmin(ctx, tx, actor, endpoint.ProjectID, false)
	return err
}

func (s *Store) CrossSpaceRelations(ctx context.Context, actor Principal, spaceID string) ([]CrossSpaceRelation, error) {
	if s.crossSpaceConfiguration == nil {
		return nil, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.CrossSpaceRelations(ctx, crossSpaceActor(actor), spaceID)
}

func (s *Store) CreateCrossSpaceRelation(ctx context.Context, actor Principal, spaceID string, input CreateCrossSpaceRelationInput) (CrossSpaceRelation, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceRelation{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.CreateCrossSpaceRelation(ctx, crossSpaceActor(actor), spaceID, input)
}

func (s *Store) AcceptCrossSpaceRelation(ctx context.Context, actor Principal, spaceID, id string, expectedRevision int64) (CrossSpaceRelation, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceRelation{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.AcceptCrossSpaceRelation(ctx, crossSpaceActor(actor), spaceID, id, expectedRevision)
}

func (s *Store) RevokeCrossSpaceRelation(ctx context.Context, actor Principal, spaceID, id string, expectedRevision int64) (CrossSpaceRelation, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceRelation{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.RevokeCrossSpaceRelation(ctx, crossSpaceActor(actor), spaceID, id, expectedRevision)
}
