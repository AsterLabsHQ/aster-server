package store

import (
	"context"
	"ones.local/backend/internal/crossspacekit"
)

const (
	CrossSpaceFlowStatusTransition = crossspacekit.CrossSpaceFlowStatusTransition
	CrossSpaceFlowNodeActivated    = crossspacekit.CrossSpaceFlowNodeActivated
	CrossSpaceFlowNodeCompleted    = crossspacekit.CrossSpaceFlowNodeCompleted
	CrossSpaceFlowPrerequisite     = crossspacekit.CrossSpaceFlowPrerequisite
)

type (
	CrossSpaceFlowItem       = crossspacekit.CrossSpaceFlowItem
	CrossSpaceFlowWorkflow   = crossspacekit.CrossSpaceFlowWorkflow
	CrossSpaceFlowSource     = crossspacekit.CrossSpaceFlowSource
	CrossSpaceFlowTarget     = crossspacekit.CrossSpaceFlowTarget
	CrossSpaceFlowRule       = crossspacekit.CrossSpaceFlowRule
	CrossSpaceFlowGrantInput = crossspacekit.CrossSpaceFlowGrantInput
	CrossSpaceFlowRulesInput = crossspacekit.CrossSpaceFlowRulesInput
	CrossSpaceFlowGrant      = crossspacekit.CrossSpaceFlowGrant
	CrossSpaceFlowRules      = crossspacekit.CrossSpaceFlowRules
	CrossSpaceFlowDirection  = crossspacekit.CrossSpaceFlowDirection
	CrossSpaceFlowTransition = crossspacekit.CrossSpaceFlowTransition
)

func (s *Store) ListCrossSpaceFlows(ctx context.Context, actor Principal, spaceID, relationID string) ([]CrossSpaceFlowDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return nil, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.ListCrossSpaceFlows(ctx, crossSpaceActor(actor), spaceID, relationID)
}

func (s *Store) SetCrossSpaceFlowGrant(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceFlowGrantInput) (CrossSpaceFlowDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceFlowDirection{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(actor), spaceID, relationID, direction, input)
}

func (s *Store) SetCrossSpaceFlowRules(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input CrossSpaceFlowRulesInput) (CrossSpaceFlowDirection, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceFlowDirection{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.SetCrossSpaceFlowRules(ctx, crossSpaceActor(actor), spaceID, relationID, direction, input)
}
