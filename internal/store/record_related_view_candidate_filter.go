package store

import (
	"context"
	"slices"
	"strconv"
)

type relatedViewProspectiveCandidate struct {
	target RelatedViewAttachTarget
	patch  []byte
}

type relatedViewCandidateFilter struct {
	anchor   crossSpaceLinkReadAnchor
	view     configuredDetailLinkView
	sourceID string
	filter   *RecordQueryFilter
	sources  []detailRelatedSource
	stamp    string
}

func loadRelatedViewCandidateFilter(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView, sourceID string) (relatedViewCandidateFilter, error) {
	if !hasRelatedViewWriteFilter(view.definition) {
		return relatedViewCandidateFilter{}, nil
	}
	settings, err := readRecordRelatedViewSettings(ctx, anchor, view)
	if err != nil {
		return relatedViewCandidateFilter{}, err
	}
	filter := relatedViewCandidateFilter{anchor: anchor, view: view, sourceID: sourceID, stamp: strconv.FormatInt(settings.Revision, 10)}
	operations := effectiveRecordRelatedViewOperations(settings, view.definition)
	if operations == nil || operations.Filter == nil {
		return filter, nil
	}
	filter.filter = operations.Filter
	sources, graph, err := resolveDetailRelatedSources(ctx, anchor, view)
	if err != nil {
		return relatedViewCandidateFilter{}, err
	}
	filter.sources = sources
	filter.stamp += "\x00" + graph
	return filter, nil
}

func (filter relatedViewCandidateFilter) active() bool {
	return filter.filter != nil
}

func (filter relatedViewCandidateFilter) cursorScope(base string) string {
	if filter.stamp == "" {
		return base
	}
	return recordQueryChecksum([]byte(base + "\x00shared-filter\x00" + filter.stamp))
}

func (filter relatedViewCandidateFilter) match(ctx context.Context, items []relatedViewProspectiveCandidate) (map[RelatedViewAttachTarget]bool, error) {
	matched := make(map[RelatedViewAttachTarget]bool, len(items))
	if len(items) == 0 {
		return matched, nil
	}
	if !filter.active() {
		for _, item := range items {
			matched[item.target] = true
		}
		return matched, nil
	}
	index := slices.IndexFunc(filter.sources, func(source detailRelatedSource) bool { return source.id == filter.sourceID })
	if index == -1 {
		return matched, nil
	}
	query := newRelatedViewSQL(filter.anchor)
	query.projectProspectiveRecords(items)
	query.projectProspectiveLinks(filter.sources[index])
	candidates, err := query.candidates(filter.sources, nil)
	if err != nil {
		return nil, err
	}
	statement, err := query.matchedRelatedViewRows(candidates, filter.view.definition.Columns, filter.filter)
	if err != nil {
		return nil, err
	}
	rows, err := queryRows(ctx, filter.anchor.access.tx, func(row scanner) (RelatedViewAttachTarget, error) {
		var key RelatedViewAttachTarget
		err := row.Scan(&key.ProjectID, &key.RecordID)
		return key, err
	}, statement, query.args...)
	if err != nil {
		return nil, err
	}
	for _, key := range rows {
		matched[key] = true
	}
	return matched, nil
}

func (query *relatedViewSQL) projectProspectiveRecords(items []relatedViewProspectiveCandidate) {
	projects := make([]string, len(items))
	records := make([]string, len(items))
	patches := make([]string, len(items))
	for i, item := range items {
		projects[i], records[i], patches[i] = item.target.ProjectID, item.target.RecordID, string(item.patch)
	}
	query.peerTable = "prospective_records"
	query.cte += `, candidate_window AS (
		SELECT * FROM unnest(` + query.bind(projects) + `::text[],` + query.bind(records) + `::uuid[],` + query.bind(patches) + `::text[])
		AS wanted(project_id,id,patch)
	), prospective_records AS MATERIALIZED (
		SELECT (CASE WHEN wanted.patch = '' THEN r ELSE jsonb_populate_record(r,
			jsonb_build_object('attributes', ` + relatedViewProspectiveAttributesSQL("r.attributes", "wanted.patch::jsonb") + `)) END).*
		FROM candidate_window wanted
		JOIN records r ON (r.tenant_id,r.project_id,r.id) = ($1,wanted.project_id,wanted.id)
	)`
}

func (query *relatedViewSQL) projectProspectiveLinks(source detailRelatedSource) {
	anchor := query.anchor
	anchorProject := query.bind(anchor.ProjectID) + "::text"
	anchorType := query.bind(anchor.TypeID) + "::text"
	anchorID := query.bind(anchor.ID) + "::uuid"
	if source.cross != nil {
		relation := query.bind(source.cross.selection.relationID) + "::text"
		from, to := anchorProject+","+anchorType+","+anchorID, "r.project_id,r.type_id,r.id"
		if source.cross.selection.direction == recordLinkInbound {
			from, to = to, from
		}
		query.crossLinkTable = "prospective_cross_links"
		query.cte += `, prospective_cross_links AS NOT MATERIALIZED (
			SELECT tenant_id, relation_id, source_project_id, source_type_id, source_record_id, target_project_id, target_type_id, target_record_id
			FROM cross_space_record_links WHERE tenant_id = $1
			AND ((source_project_id,source_record_id) = (` + anchorProject + `,` + anchorID + `)
				OR (target_project_id,target_record_id) = (` + anchorProject + `,` + anchorID + `))
			UNION ALL SELECT r.tenant_id, ` + relation + `, ` + from + `, ` + to + ` FROM prospective_records r
		)`
		return
	}
	relation := query.bind(source.local.source.RelationID) + "::text"
	from, to := anchorType+","+anchorID, "r.type_id,r.id"
	if source.local.source.Direction == recordLinkInbound {
		from, to = to, from
	}
	query.localLinkTable = "prospective_local_links"
	query.cte += `, prospective_local_links AS NOT MATERIALIZED (
		SELECT tenant_id, project_id, relation_id, source_type_id, source_id, target_type_id, target_id
		FROM record_links WHERE (tenant_id,project_id) = ($1,` + anchorProject + `)
		AND (source_id = ` + anchorID + ` OR target_id = ` + anchorID + `)
		UNION ALL SELECT r.tenant_id, r.project_id, ` + relation + `, ` + from + `, ` + to + `
		FROM prospective_records r WHERE r.project_id = ` + anchorProject + `
	)`
}
