package crossspace

import "net/http"

const (
	scopeWorkItemsRead  = "work_items:read"
	scopeWorkItemsWrite = "work_items:write"
)

func (h *Handler) SpaceRoutes() []Route {
	return []Route{
		h.route(http.MethodGet, "/open/v1/spaces/{spaceId}/cross-space-relations", h.crossSpaceRelations),
		h.route(http.MethodPost, "/open/v1/spaces/{spaceId}/cross-space-relations", h.createCrossSpaceRelation),
		h.route(http.MethodPost, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}:accept", h.acceptCrossSpaceRelation),
		h.route(http.MethodPost, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}:revoke", h.revokeCrossSpaceRelation),
		h.route(http.MethodGet, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync", h.listCrossSpaceSync),
		h.route(http.MethodGet, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/runs", h.listCrossSpaceSyncRuns),
		h.route(http.MethodGet, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/flows", h.listCrossSpaceFlows),
		h.route(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/flow-grant", h.setCrossSpaceFlowGrant),
		h.route(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/flow-rules", h.setCrossSpaceFlowRules),
		h.route(http.MethodGet, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/nodes", h.listCrossSpaceNodeSync),
		h.route(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/node-grant", h.setCrossSpaceNodeSyncGrant),
		h.route(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/node-rules", h.setCrossSpaceNodeSyncRules),
		h.route(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/grant", h.setCrossSpaceSyncGrant),
		h.route(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/rule", h.setCrossSpaceSyncRule),
	}
}

func (h *Handler) FieldBindingRoutes() []Route {
	return []Route{
		h.route(http.MethodGet, "/open/v1/projects/{projectId}/cross-space-field-bindings", h.projectCrossSpaceFieldBindings),
		h.route(http.MethodPut, "/open/v1/projects/{projectId}/cross-space-field-bindings", h.replaceProjectCrossSpaceFieldBindings),
	}
}

func (h *Handler) FieldCandidateRoutes() []Route {
	return []Route{
		h.route(http.MethodGet, "/open/v1/projects/{projectId}/record-types/{typeId}/cross-space-fields/{fieldId}/candidates", h.crossSpaceFieldCandidates, []string{scopeWorkItemsRead, scopeWorkItemsWrite}),
		h.route(http.MethodPost, "/open/v1/projects/{projectId}/record-types/{typeId}/cross-space-fields/{fieldId}/candidates", h.previewCrossSpaceFieldCandidates, []string{scopeWorkItemsRead, scopeWorkItemsWrite}),
	}
}

func (h *Handler) RecordRoutes() []Route {
	return []Route{
		h.route(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/cross-space-links", h.listCrossSpaceRecordLinks, []string{scopeWorkItemsRead}),
		h.route(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/cross-space-related-view-create-options", h.listCrossSpaceRelatedViewCreateOptions, []string{scopeWorkItemsRead, scopeWorkItemsWrite}),
		h.route(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/cross-space-links", h.createCrossSpaceRecordLink, []string{scopeWorkItemsWrite}),
		h.route(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}/cross-space-links/{linkId}", h.deleteCrossSpaceRecordLink, []string{scopeWorkItemsWrite}),
		h.route(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/cross-space-link-candidates", h.listCrossSpaceLinkCandidates, []string{scopeWorkItemsRead}),
	}
}
