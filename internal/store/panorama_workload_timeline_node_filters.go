package store

import (
	"cmp"
	"slices"

	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/viewskit"
)

type PanoramaWorkloadTimelineNodeFilter = viewskit.PanoramaWorkloadTimelineNodeFilter

func normalizePanoramaWorkloadTimelineNodeFilters(filters []PanoramaWorkloadTimelineNodeFilter) ([]PanoramaWorkloadTimelineNodeFilter, error) {
	if filters == nil {
		return nil, nil
	}
	invalidFilter := invalid("invalid_panorama_workload_node_filters", "请选择不同的视图来源，每个来源选择 1 至 100 个有效的节点标识")
	if len(filters) == 0 || len(filters) > MaxPanoramaSources {
		return nil, invalidFilter
	}
	seen := make(map[[2]string]bool, len(filters))
	result := slices.Clone(filters)
	for i := range result {
		entry := &result[i]
		key := [2]string{entry.ProjectID, entry.TypeID}
		if seen[key] || !configIdentifier.MatchString(entry.ProjectID) || !configIdentifier.MatchString(entry.TypeID) ||
			len(entry.NodeIDs) == 0 || !validate.ValidDefinitionIDs(entry.NodeIDs, 100) {
			return nil, invalidFilter
		}
		seen[key] = true
		entry.NodeIDs = slices.Sorted(slices.Values(entry.NodeIDs))
	}
	slices.SortFunc(result, func(a, b PanoramaWorkloadTimelineNodeFilter) int {
		return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.TypeID, b.TypeID))
	})
	return result, nil
}

func validatePanoramaWorkloadTimelineNodeFilterSources(filters []PanoramaWorkloadTimelineNodeFilter, sources []PanoramaViewSource) bool {
	for _, entry := range filters {
		if !slices.ContainsFunc(sources, func(source PanoramaViewSource) bool {
			return source.ProjectID == entry.ProjectID && source.TypeID == entry.TypeID
		}) {
			return false
		}
	}
	return true
}

func panoramaSelectedWorkloadNodes(nodes []ProjectWorkflowNode, nodeIDs []string) []ProjectWorkflowNode {
	if nodeIDs == nil {
		return nodes
	}
	return slices.DeleteFunc(slices.Clone(nodes), func(node ProjectWorkflowNode) bool {
		return !slices.Contains(nodeIDs, node.ID)
	})
}
