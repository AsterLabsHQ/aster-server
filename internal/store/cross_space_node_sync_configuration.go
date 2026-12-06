package store

import (
	"context"
	"ones.local/backend/internal/crossspacekit"
)

const (
	CrossSpaceNodeSyncAssignees            = crossspacekit.CrossSpaceNodeSyncAssignees
	CrossSpaceNodeSyncAssigneesAndSchedule = crossspacekit.CrossSpaceNodeSyncAssigneesAndSchedule
)

type (
	CrossSpaceNodeSyncNodeRef        = crossspacekit.CrossSpaceNodeSyncNodeRef
	CrossSpaceNodeSyncGrantNode      = crossspacekit.CrossSpaceNodeSyncGrantNode
	CrossSpaceNodeSyncRule           = crossspacekit.CrossSpaceNodeSyncRule
	CrossSpaceNodeSyncGrantInput     = crossspacekit.CrossSpaceNodeSyncGrantInput
	CrossSpaceNodeSyncRulesInput     = crossspacekit.CrossSpaceNodeSyncRulesInput
	CrossSpaceNodeSyncCatalogRole    = crossspacekit.CrossSpaceNodeSyncCatalogRole
	CrossSpaceNodeSyncCatalogNode    = crossspacekit.CrossSpaceNodeSyncCatalogNode
	CrossSpaceNodeSyncGrant          = crossspacekit.CrossSpaceNodeSyncGrant
	crossSpaceNodeSyncGrantScope     = crossspacekit.CrossSpaceNodeSyncGrantScope
	crossSpaceNodeSyncAssignment     = crossspacekit.CrossSpaceNodeSyncAssignment
	crossSpaceNodeSyncAssignmentRole = crossspacekit.CrossSpaceNodeSyncAssignmentRole
	CrossSpaceNodeSyncRules          = crossspacekit.CrossSpaceNodeSyncRules
	CrossSpaceNodeSyncDirection      = crossspacekit.CrossSpaceNodeSyncDirection
)

func (s *Store) ListCrossSpaceNodeSync(ctx context.Context, actor Principal, spaceID, relationID string) ([]CrossSpaceNodeSyncDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return nil, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.ListCrossSpaceNodeSync(ctx, crossSpaceActor(actor), spaceID, relationID)
}

func (s *Store) SetCrossSpaceNodeSyncGrant(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceNodeSyncGrantInput) (CrossSpaceNodeSyncDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceNodeSyncDirection{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(actor), spaceID, relationID, direction, input)
}

func (s *Store) SetCrossSpaceNodeSyncRules(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceNodeSyncRulesInput) (CrossSpaceNodeSyncDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceNodeSyncDirection{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(actor), spaceID, relationID, direction, input)
}
