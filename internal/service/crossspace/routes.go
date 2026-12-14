package crossspace

import routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"

const (
	scopeWorkItemsRead  = "work_items:read"
	scopeWorkItemsWrite = "work_items:write"
)

func (h *Handler) SpaceRoutes() []Route {
	return []Route{
		h.route(routeauth.ListCrossSpaceRelationsMethod, routeauth.ListCrossSpaceRelationsPath, h.crossSpaceRelations),
		h.route(routeauth.CreateCrossSpaceRelationMethod, routeauth.CreateCrossSpaceRelationPath, h.createCrossSpaceRelation),
		h.route(routeauth.AcceptCrossSpaceRelationMethod, routeauth.AcceptCrossSpaceRelationPath, h.acceptCrossSpaceRelation),
		h.route(routeauth.RevokeCrossSpaceRelationMethod, routeauth.RevokeCrossSpaceRelationPath, h.revokeCrossSpaceRelation),
		h.route(routeauth.ListCrossSpaceSyncMethod, routeauth.ListCrossSpaceSyncPath, h.listCrossSpaceSync),
		h.route(routeauth.ListCrossSpaceSyncRunsMethod, routeauth.ListCrossSpaceSyncRunsPath, h.listCrossSpaceSyncRuns),
		h.route(routeauth.ListCrossSpaceFlowsMethod, routeauth.ListCrossSpaceFlowsPath, h.listCrossSpaceFlows),
		h.route(routeauth.SetCrossSpaceFlowGrantMethod, routeauth.SetCrossSpaceFlowGrantPath, h.setCrossSpaceFlowGrant),
		h.route(routeauth.SetCrossSpaceFlowRulesMethod, routeauth.SetCrossSpaceFlowRulesPath, h.setCrossSpaceFlowRules),
		h.route(routeauth.ListCrossSpaceNodeSyncMethod, routeauth.ListCrossSpaceNodeSyncPath, h.listCrossSpaceNodeSync),
		h.route(routeauth.SetCrossSpaceNodeSyncGrantMethod, routeauth.SetCrossSpaceNodeSyncGrantPath, h.setCrossSpaceNodeSyncGrant),
		h.route(routeauth.SetCrossSpaceNodeSyncRulesMethod, routeauth.SetCrossSpaceNodeSyncRulesPath, h.setCrossSpaceNodeSyncRules),
		h.route(routeauth.SetCrossSpaceSyncGrantMethod, routeauth.SetCrossSpaceSyncGrantPath, h.setCrossSpaceSyncGrant),
		h.route(routeauth.SetCrossSpaceSyncRuleMethod, routeauth.SetCrossSpaceSyncRulePath, h.setCrossSpaceSyncRule),
	}
}

func (h *Handler) FieldBindingRoutes() []Route {
	return []Route{
		h.route(routeauth.GetProjectCrossSpaceFieldBindingsMethod, routeauth.GetProjectCrossSpaceFieldBindingsPath, h.projectCrossSpaceFieldBindings),
		h.route(routeauth.ReplaceProjectCrossSpaceFieldBindingsMethod, routeauth.ReplaceProjectCrossSpaceFieldBindingsPath, h.replaceProjectCrossSpaceFieldBindings),
	}
}

func (h *Handler) FieldCandidateRoutes() []Route {
	return []Route{
		h.route(routeauth.ListCrossSpaceFieldCandidatesMethod, routeauth.ListCrossSpaceFieldCandidatesPath, h.crossSpaceFieldCandidates, []string{scopeWorkItemsRead, scopeWorkItemsWrite}),
		h.route(routeauth.PreviewCrossSpaceFieldCandidatesMethod, routeauth.PreviewCrossSpaceFieldCandidatesPath, h.previewCrossSpaceFieldCandidates, []string{scopeWorkItemsRead, scopeWorkItemsWrite}),
	}
}

func (h *Handler) RecordRoutes() []Route {
	return []Route{
		h.route(routeauth.ListCrossSpaceRecordLinksMethod, routeauth.ListCrossSpaceRecordLinksPath, h.listCrossSpaceRecordLinks, []string{scopeWorkItemsRead}),
		h.route(routeauth.ListCrossSpaceRelatedViewCreateOptionsMethod, routeauth.ListCrossSpaceRelatedViewCreateOptionsPath, h.listCrossSpaceRelatedViewCreateOptions, []string{scopeWorkItemsRead, scopeWorkItemsWrite}),
		h.route(routeauth.CreateCrossSpaceRecordLinkMethod, routeauth.CreateCrossSpaceRecordLinkPath, h.createCrossSpaceRecordLink, []string{scopeWorkItemsWrite}),
		h.route(routeauth.DeleteCrossSpaceRecordLinkMethod, routeauth.DeleteCrossSpaceRecordLinkPath, h.deleteCrossSpaceRecordLink, []string{scopeWorkItemsWrite}),
		h.route(routeauth.ListCrossSpaceLinkCandidatesMethod, routeauth.ListCrossSpaceLinkCandidatesPath, h.listCrossSpaceLinkCandidates, []string{scopeWorkItemsRead}),
	}
}
