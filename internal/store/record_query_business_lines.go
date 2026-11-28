package store

import (
	"context"
	"slices"
)

const maxBusinessLineFilterSelectors = 40

type BusinessLineFilter struct {
	LineIDs            []string `json:"lineIds,omitempty"`
	RoutingKeys        []string `json:"routingKeys,omitempty"`
	IncludeDescendants bool     `json:"includeDescendants,omitempty"`
	IncludeUnassigned  bool     `json:"includeUnassigned,omitempty"`
}

func normalizeBusinessLineFilter(input *BusinessLineFilter) (*BusinessLineFilter, error) {
	if input == nil {
		return nil, nil
	}
	lineIDs, err := normalizeRecordQueryIDs(input.LineIDs, maxBusinessLineFilterSelectors)
	if err != nil {
		return nil, invalid("invalid_business_line_filter", "请选择至多 40 条有效的业务线")
	}
	keys, err := normalizeRecordQueryIDs(input.RoutingKeys, maxBusinessLineFilterSelectors)
	if err != nil {
		return nil, invalid("invalid_business_line_filter", "请选择至多 40 个有效的路由键")
	}
	hasSelectors := len(lineIDs) != 0 || len(keys) != 0
	if len(lineIDs) != 0 && len(keys) != 0 || !hasSelectors && (!input.IncludeUnassigned || input.IncludeDescendants) {
		return nil, invalid("invalid_business_line_filter", "业务线条件须使用业务线或路由键，或仅选择未分配")
	}
	return &BusinessLineFilter{
		LineIDs: lineIDs, RoutingKeys: keys, IncludeDescendants: input.IncludeDescendants, IncludeUnassigned: input.IncludeUnassigned,
	}, nil
}

func (filter *BusinessLineFilter) usesDirectory() bool {
	return filter != nil && (len(filter.RoutingKeys) != 0 || filter.IncludeDescendants)
}

func (filter *BusinessLineFilter) matchingLineIDs(directory BusinessLineDirectory) []string {
	if !filter.usesDirectory() {
		return filter.LineIDs
	}
	selected := make(map[string]bool, len(directory.Items))
	ids := make([]string, 0)
	// Directory traversal orders each parent before its descendants, including
	// archived lines that may still be assigned to historical work items.
	for _, line := range directory.Items {
		if slices.Contains(filter.LineIDs, line.ID) || slices.Contains(filter.RoutingKeys, line.RoutingKey) ||
			(filter.IncludeDescendants && selected[line.ParentID]) {
			selected[line.ID] = true
			ids = append(ids, line.ID)
		}
	}
	return ids
}

func (query *recordQueryStatement) addBusinessLineCriteria(ctx context.Context, access recordAccess, adHoc, saved *BusinessLineFilter) error {
	var directory BusinessLineDirectory
	if adHoc.usesDirectory() || saved.usesDirectory() {
		var spaceID string
		if err := access.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`,
			access.actor.TenantID, access.projectID).Scan(&spaceID); err != nil {
			return err
		}
		var err error
		directory, err = readBusinessLineDirectory(ctx, access.tx, access.actor.TenantID, spaceID, false)
		if err != nil {
			return err
		}
		query.businessLineDirectoryRevision = &directory.Revision
	}
	for _, filter := range []*BusinessLineFilter{adHoc, saved} {
		if filter == nil {
			continue
		}
		ids := filter.matchingLineIDs(directory)
		switch {
		case len(ids) == 0 && filter.IncludeUnassigned:
			query.predicates = append(query.predicates, "r.business_line_id IS NULL")
		case len(ids) == 0:
			query.predicates = append(query.predicates, "false")
		case filter.IncludeUnassigned:
			query.predicates = append(query.predicates, "(r.business_line_id IS NULL OR r.business_line_id = ANY("+query.bind(ids)+"::text[]))")
		default:
			query.predicates = append(query.predicates, "r.business_line_id = ANY("+query.bind(ids)+"::text[])")
		}
	}
	return nil
}
