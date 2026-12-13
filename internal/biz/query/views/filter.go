package views

import "slices"

// Business line directory loading for saved tree view business line filters.
type BusinessLineDef struct {
	ID         string
	Name       string
	ParentID   string
	Position   int
	Active     bool
	RoutingKey string
}

type BusinessLineDirectory struct {
	Revision int64
	Items    []BusinessLineDef
}

func (filter *BusinessLineFilter) UsesDirectory() bool {
	return filter != nil && (len(filter.RoutingKeys) != 0 || filter.IncludeDescendants)
}

func (filter *BusinessLineFilter) MatchingLineIDs(directory BusinessLineDirectory) []string {
	if !filter.UsesDirectory() {
		return filter.LineIDs
	}
	selected := make(map[string]bool, len(directory.Items))
	ids := make([]string, 0)
	for _, line := range directory.Items {
		if slices.Contains(filter.LineIDs, line.ID) || slices.Contains(filter.RoutingKeys, line.RoutingKey) ||
			(filter.IncludeDescendants && selected[line.ParentID]) {
			selected[line.ID] = true
			ids = append(ids, line.ID)
		}
	}
	return ids
}
