package store

import (
	"context"
	"ones.local/backend/internal/crossspacekit"
)

const (
	CrossSpaceSyncSourceToTarget = crossspacekit.CrossSpaceSyncSourceToTarget
	CrossSpaceSyncTargetToSource = crossspacekit.CrossSpaceSyncTargetToSource
)

type (
	CrossSpaceSyncField        = crossspacekit.CrossSpaceSyncField
	CrossSpaceSyncWorkflow     = crossspacekit.CrossSpaceSyncWorkflow
	CrossSpaceSyncFieldMapping = crossspacekit.CrossSpaceSyncFieldMapping
	CrossSpaceSyncGrantInput   = crossspacekit.CrossSpaceSyncGrantInput
	CrossSpaceSyncRuleInput    = crossspacekit.CrossSpaceSyncRuleInput
	CrossSpaceSyncGrant        = crossspacekit.CrossSpaceSyncGrant
	CrossSpaceSyncRule         = crossspacekit.CrossSpaceSyncRule
	CrossSpaceSyncDirection    = crossspacekit.CrossSpaceSyncDirection
	CrossSpaceSyncOption       = crossspacekit.CrossSpaceSyncOption
)

func (s *Store) ListCrossSpaceSync(ctx context.Context, actor Principal, spaceID, relationID string) ([]CrossSpaceSyncDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return nil, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.ListCrossSpaceSync(ctx, crossSpaceActor(actor), spaceID, relationID)
}

func (s *Store) SetCrossSpaceSyncGrant(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceSyncGrantInput) (CrossSpaceSyncDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceSyncDirection{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(actor), spaceID, relationID, direction, input)
}

func (s *Store) SetCrossSpaceSyncRule(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceSyncRuleInput) (CrossSpaceSyncDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceSyncDirection{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.SetCrossSpaceSyncRule(ctx, crossSpaceActor(actor), spaceID, relationID, direction, input)
}
