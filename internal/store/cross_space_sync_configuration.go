package store

import (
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
