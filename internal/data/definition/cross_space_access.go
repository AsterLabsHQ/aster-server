package definition

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

// CrossSpaceRelationAccess binds space and endpoint authority to the relation transaction.
func CrossSpaceRelationAccess() crossspacetx.RelationCollaborators {
	return crossspacetx.RelationCollaborators{
		LockTenantDirectory: lockCrossSpaceTenantDirectory,
		RequireSpaceAdmin: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, spaceID string) error {
			subject, err := crossSpaceDefinitionActor(actor)
			if err != nil {
				return err
			}
			_, err = requireSpaceAdmin(ctx, tx, subject, spaceID, false)
			return err
		},
		RequireSpaceAccess: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, spaceID string) error {
			_, err := crossSpaceCandidateSpace(ctx, tx, actor, spaceID)
			return err
		},
		RequireEndpointProjectAdmin: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, endpoint crossspacemodel.CrossSpaceRelationEndpoint) error {
			_, err := requireCrossSpaceConfigAdmin(ctx, tx, actor, endpoint.ProjectID, false)
			return err
		},
		RequireProposalTargetRead: requireCrossSpaceProposalTargetRead,
		ValidateEndpoint: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, endpoint crossspacemodel.CrossSpaceRelationEndpoint) error {
			_, _, _, err := readCrossSpaceRelationEndpoint(ctx, tx, actor, endpoint, true)
			return err
		},
		LockSpacePair:        lockCrossSpaceSpacePair,
		ShareActiveSpacePair: shareActiveCrossSpaceSpacePair,
	}
}

func crossSpaceDefinitionActor(actor crossspacemodel.Actor) (definitionbiz.Actor, error) {
	subject, bearer, err := actor.Credentials()
	return definitionbiz.Actor{Subject: subject, Bearer: bearer, RequestID: actor.RequestID}, err
}

func lockCrossSpaceTenantDirectory(ctx context.Context, tx *sql.Tx, tenantID string) error {
	return lockTenantDirectory(ctx, tx, tenantID, false)
}

func requireCrossSpaceConfigAdmin(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID string, write bool) (int64, error) {
	subject, err := crossSpaceDefinitionActor(actor)
	if err != nil {
		return 0, err
	}
	return requireConfigAdmin(ctx, tx, subject, projectID, write)
}

func crossSpaceCandidateSpace(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, spaceID string) (definitionbiz.Space, error) {
	subject, err := crossSpaceDefinitionActor(actor)
	if err != nil {
		return definitionbiz.Space{}, err
	}
	return spaceAccess(ctx, tx, subject, spaceID, false)
}

func requireCrossSpaceProposalTargetRead(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, endpoint crossspacemodel.CrossSpaceRelationEndpoint) error {
	subject, err := crossSpaceDefinitionActor(actor)
	if err != nil {
		return err
	}
	project, _, err := projectAccess(ctx, tx, subject, endpoint.ProjectID, false)
	if errs.HasCode(err, "project_not_found") || (err == nil && project.SpaceID != endpoint.SpaceID) {
		return crossSpaceRelationDefinitionNotFound()
	}
	return err
}

func lockCrossSpaceSpacePair(ctx context.Context, tx *sql.Tx, tenantID, sourceID, targetID string, activeOnly bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM spaces WHERE tenant_id = $1 AND id IN ($2, $3) AND (NOT $4::boolean OR deleted_at IS NULL)
		ORDER BY id COLLATE "C" FOR UPDATE`, tenantID, sourceID, targetID, activeOnly)
	return requireLockedCrossSpaceSpacePair(rows, err)
}

func shareActiveCrossSpaceSpacePair(ctx context.Context, tx *sql.Tx, tenantID, sourceID, targetID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM spaces WHERE tenant_id = $1 AND id IN ($2, $3) AND deleted_at IS NULL
		ORDER BY id COLLATE "C" FOR SHARE NOWAIT`, tenantID, sourceID, targetID)
	return requireLockedCrossSpaceSpacePair(rows, err)
}

func requireLockedCrossSpaceSpacePair(rows *sql.Rows, err error) error {
	ids, err := querySpaceRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return err
	}
	if len(ids) != 2 {
		return missing("space_not_found", "空间不存在或无法访问")
	}
	return nil
}

func readCrossSpaceRelationEndpoint(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, endpoint crossspacemodel.CrossSpaceRelationEndpoint,
	lockGroups bool,
) (int64, definitionbiz.ProjectDefinition, ProjectWorkItemType, error) {
	subject, err := crossSpaceDefinitionActor(actor)
	if err != nil {
		return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	space, err := spaceAccess(ctx, tx, subject, endpoint.SpaceID, false)
	if err != nil {
		return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, actor.TenantID, endpoint)
	if err != nil {
		return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	if space.Role != "admin" && len(kind.ReadGroupIDs) != 0 {
		allowed, err := authzread.MatchesPermissionGroup(ctx, tx, subject.Subject, "", endpoint.SpaceID, kind.ReadGroupIDs, lockGroups)
		if err != nil {
			return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, err
		}
		if !allowed {
			return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
		}
	}
	if slices.ContainsFunc(endpoint.WorkflowIDs, func(id string) bool { return !slices.Contains(kind.WorkflowIDs, id) }) {
		return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
	}
	if kind.Disabled {
		return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, conflict("work_item_type_disabled", "跨空间关系的一端工作项类型已停用，请启用并发布后重试")
	}
	return revision, definition, kind, nil
}

// The caller supplies authorization separately. Sync catalogs only read the
// definition covered by the endpoint administrator's grant.
func readCrossSpaceEndpointDefinition(ctx context.Context, tx *sql.Tx, tenantID string, endpoint crossspacemodel.CrossSpaceRelationEndpoint) (int64, definitionbiz.ProjectDefinition, ProjectWorkItemType, error) {
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((
		SELECT revision FROM project_config_revisions
		WHERE (tenant_id, project_id) = (project.tenant_id, project.id)
			AND revision <= project.current_config_revision AND `+projectDefinitionVersionSQL+`
		ORDER BY revision DESC LIMIT 1
	), 0) FROM active_projects project
	WHERE (project.tenant_id, project.space_id, project.id) = ($1, $2, $3)`,
		tenantID, endpoint.SpaceID, endpoint.ProjectID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
	}
	if err != nil {
		return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	definition, err := loadProjectDefinition(ctx, tx, tenantID, endpoint.ProjectID, revision)
	if err != nil {
		return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	index := slices.IndexFunc(definition.Types, func(kind ProjectWorkItemType) bool { return kind.ID == endpoint.TypeID })
	if index < 0 {
		return 0, definitionbiz.ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
	}
	return revision, definition, definition.Types[index], nil
}

func crossSpaceRelationDefinitionNotFound() error {
	return missing("cross_space_relation_definition_not_found", "已发布的工作项类型或流程不存在或无法访问")
}
