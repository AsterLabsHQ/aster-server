package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/crossspacekit"
)

func crossSpaceRelationCollaborators() crossspacekit.RelationCollaborators {
	return crossspacekit.RelationCollaborators{
		LockTenantDirectory: func(ctx context.Context, tx *sql.Tx, tenantID string) error {
			return lockTenantDirectory(ctx, tx, tenantID, false)
		},
		RequireSpaceAdmin: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, spaceID string) error {
			_, err := requireSpaceAdmin(ctx, tx, crossSpacePrincipal(actor), spaceID, false)
			return err
		},
		RequireSpaceAccess: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, spaceID string) error {
			_, err := spaceAccess(ctx, tx, crossSpacePrincipal(actor), spaceID, false)
			return err
		},
		RequireEndpointProjectAdmin: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, endpoint CrossSpaceRelationEndpoint) error {
			return requireCrossSpaceEndpointProjectAdmin(ctx, tx, crossSpacePrincipal(actor), endpoint)
		},
		RequireProposalTargetRead: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, endpoint CrossSpaceRelationEndpoint) error {
			return requireCrossSpaceProposalTargetRead(ctx, tx, crossSpacePrincipal(actor), endpoint)
		},
		ValidateEndpoint: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, endpoint CrossSpaceRelationEndpoint) error {
			return validateCrossSpaceRelationEndpoint(ctx, tx, crossSpacePrincipal(actor), endpoint)
		},
		LockSpacePair: lockSpacePair,
		AppendEvent: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details map[string]any) error {
			return appendEvent(ctx, tx, crossSpacePrincipal(actor), projectID, eventType, eventResource{
				Type: resourceType, ID: resourceID, Revision: revision,
			}, details)
		},
	}
}

func validateCrossSpaceRelationEndpoint(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint) error {
	_, _, _, err := readCrossSpaceRelationEndpoint(ctx, tx, actor, endpoint, true)
	return err
}

func requireCrossSpaceProposalTargetRead(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint) error {
	project, _, err := projectAccess(ctx, tx, actor, endpoint.ProjectID, false)
	var domain *Error
	if (errors.As(err, &domain) && domain.Code == "project_not_found") || (err == nil && project.SpaceID != endpoint.SpaceID) {
		return crossSpaceRelationDefinitionNotFound()
	}
	return err
}
