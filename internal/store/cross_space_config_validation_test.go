package store

import "ones.local/backend/internal/crossspacekit"

func normalizeCrossSpaceFlowRules(input, previous []CrossSpaceFlowRule) ([]CrossSpaceFlowRule, error) {
	return crossspacekit.NormalizeCrossSpaceFlowRules(input, previous)
}
func crossSpaceFlowGrantCurrent(grant CrossSpaceFlowGrant, catalog crossSpaceFlowCatalog) bool {
	return crossspacekit.CrossSpaceFlowGrantCurrent(grant, catalog.value())
}
func crossSpaceFlowRuleTargetAllowed(rule CrossSpaceFlowRule, catalog crossSpaceFlowCatalog) bool {
	return crossspacekit.CrossSpaceFlowRuleTargetAllowed(rule, catalog.value())
}
func crossSpaceNodeSyncRuleTarget(rule CrossSpaceNodeSyncRule, grant CrossSpaceNodeSyncGrant, catalog crossSpaceNodeSyncCatalog) (crossSpaceNodeSyncAssignment, bool) {
	return crossspacekit.CrossSpaceNodeSyncRuleTarget(rule, grant, catalog.value())
}

func crossSpaceFlowTargetAllowed(target CrossSpaceFlowTarget, workflows []CrossSpaceFlowWorkflow) bool {
	return crossspacekit.CrossSpaceFlowTargetAllowed(target, workflows)
}
