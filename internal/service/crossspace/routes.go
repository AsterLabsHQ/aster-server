package crossspace

import (
	workitempb "github.com/AsterLabsHQ/aster-proto/business/workitem/v1"
	sharedworkitempb "github.com/AsterLabsHQ/aster-proto/common/workitem/v1"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const (
	scopeWorkItemsRead  = "work_items:read"
	scopeWorkItemsWrite = "work_items:write"
)

func (h *Handler) SpaceRoutes() []Route {
	return []Route{
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPIListCrossSpaceRelations), h.crossSpaceRelations),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPICreateCrossSpaceRelation), h.createCrossSpaceRelation),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPIAcceptCrossSpaceRelation), h.acceptCrossSpaceRelation),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPIRevokeCrossSpaceRelation), h.revokeCrossSpaceRelation),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPIListCrossSpaceSync), h.listCrossSpaceSync),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPIListCrossSpaceSyncRuns), h.listCrossSpaceSyncRuns),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPIListCrossSpaceFlows), h.listCrossSpaceFlows),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPISetCrossSpaceFlowGrant), h.setCrossSpaceFlowGrant),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPISetCrossSpaceFlowRules), h.setCrossSpaceFlowRules),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPIListCrossSpaceNodeSync), h.listCrossSpaceNodeSync),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPISetCrossSpaceNodeSyncGrant), h.setCrossSpaceNodeSyncGrant),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPISetCrossSpaceNodeSyncRules), h.setCrossSpaceNodeSyncRules),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPISetCrossSpaceSyncGrant), h.setCrossSpaceSyncGrant),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPISetCrossSpaceSyncRule), h.setCrossSpaceSyncRule),
	}
}

func (h *Handler) FieldBindingRoutes() []Route {
	return []Route{
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPIGetProjectCrossSpaceFieldBindings), h.projectCrossSpaceFieldBindings),
		h.route(routeauth.HTTP(workitempb.OperationBusinessCrossSpaceAPIReplaceProjectCrossSpaceFieldBindings), h.replaceProjectCrossSpaceFieldBindings),
	}
}

func (h *Handler) FieldCandidateRoutes() []Route {
	return []Route{
		h.route(routeauth.HTTP(sharedworkitempb.OperationCrossSpaceAPIListCrossSpaceFieldCandidates), h.crossSpaceFieldCandidates, []string{scopeWorkItemsRead, scopeWorkItemsWrite}),
		h.route(routeauth.HTTP(sharedworkitempb.OperationCrossSpaceAPIPreviewCrossSpaceFieldCandidates), h.previewCrossSpaceFieldCandidates, []string{scopeWorkItemsRead, scopeWorkItemsWrite}),
	}
}

func (h *Handler) RecordRoutes() []Route {
	return []Route{
		h.route(routeauth.HTTP(sharedworkitempb.OperationCrossSpaceAPIListCrossSpaceRecordLinks), h.listCrossSpaceRecordLinks, []string{scopeWorkItemsRead}),
		h.route(routeauth.HTTP(sharedworkitempb.OperationCrossSpaceAPIListCrossSpaceRelatedViewCreateOptions), h.listCrossSpaceRelatedViewCreateOptions, []string{scopeWorkItemsRead, scopeWorkItemsWrite}),
		h.route(routeauth.HTTP(sharedworkitempb.OperationCrossSpaceAPICreateCrossSpaceRecordLink), h.createCrossSpaceRecordLink, []string{scopeWorkItemsWrite}),
		h.route(routeauth.HTTP(sharedworkitempb.OperationCrossSpaceAPIDeleteCrossSpaceRecordLink), h.deleteCrossSpaceRecordLink, []string{scopeWorkItemsWrite}),
		h.route(routeauth.HTTP(sharedworkitempb.OperationCrossSpaceAPIListCrossSpaceLinkCandidates), h.listCrossSpaceLinkCandidates, []string{scopeWorkItemsRead}),
	}
}
