package store

import (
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
