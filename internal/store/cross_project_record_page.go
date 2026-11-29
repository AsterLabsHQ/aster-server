package store

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
)

type crossProjectRecordCandidate struct {
	id          string
	createdAt   time.Time
	sourceIndex int
}

func crossProjectRecordCreatedPage(ctx context.Context, limit int, page CrossProjectRecordQueryPage, position crossProjectRecordCursor,
	sources []crossProjectRecordSource, scope, config, directory string,
) (CrossProjectRecordQueryPage, error) {
	candidates := make([]crossProjectRecordCandidate, 0, limit)
	for i, source := range sources {
		query, err := source.candidateQuery(ctx, position)
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		statement := "SELECT r.id, r.created_at FROM records r WHERE " + strings.Join(query.predicates, " AND ") +
			" ORDER BY r.created_at DESC, r.id DESC LIMIT " + query.bind(limit+1)
		rows, err := queryRows(ctx, source.plan.access.tx, func(row scanner) (crossProjectRecordCandidate, error) {
			candidate := crossProjectRecordCandidate{sourceIndex: i}
			err := row.Scan(&candidate.id, &candidate.createdAt)
			return candidate, err
		}, statement, query.args...)
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		candidates = append(candidates, rows...)
	}
	slices.SortFunc(candidates, func(a, b crossProjectRecordCandidate) int {
		return compareCrossProjectRecordCandidates(a, b, sources)
	})
	more := len(candidates) > limit
	candidates = candidates[:min(len(candidates), limit)]
	items, err := hydrateCrossProjectRecordCandidates(ctx, sources, candidates)
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	page.Items = items
	if more {
		last := candidates[len(candidates)-1]
		page.NextCursor, err = encodeCrossProjectRecordCursor(crossProjectRecordCursor{
			Version: 1, Scope: scope, Config: config, Directory: directory,
			ProjectID: sources[last.sourceIndex].project.ProjectID, RecordID: last.id, CreatedAt: last.createdAt.UTC(),
		})
	}
	return page, err
}

func (source crossProjectRecordSource) candidateQuery(ctx context.Context, position crossProjectRecordCursor) (recordQueryStatement, error) {
	query := *source.plan.query
	query.args, query.predicates = slices.Clone(query.args), slices.Clone(query.predicates)
	if position.RecordID != "" {
		query.predicates = append(query.predicates, query.crossProjectRecordPositionPredicate(source.project.ProjectID, position))
	}
	if query.formulaPlan == nil {
		return query, nil
	}
	// Formula candidate discovery binds a separate safety limit. Keep its
	// arguments separate so the page query binds only parameters it uses.
	formulaQuery := query
	formulaQuery.args = slices.Clone(query.args)
	ids, err := formulaQuery.formulaRecordIDs(ctx, source.plan.access, source.plan.order)
	if err != nil {
		return recordQueryStatement{}, err
	}
	if len(ids) == 0 {
		query.predicates = append(query.predicates, "false")
	} else {
		query.predicates = append(query.predicates, "r.id = ANY("+query.bind(ids)+"::uuid[])")
	}
	return query, nil
}

func compareCrossProjectRecordCandidates(a, b crossProjectRecordCandidate, sources []crossProjectRecordSource) int {
	if order := b.createdAt.Compare(a.createdAt); order != 0 {
		return order
	}
	if order := cmp.Compare(b.id, a.id); order != 0 {
		return order
	}
	return cmp.Compare(sources[b.sourceIndex].project.ProjectID, sources[a.sourceIndex].project.ProjectID)
}

func hydrateCrossProjectRecordCandidates(ctx context.Context, sources []crossProjectRecordSource,
	candidates []crossProjectRecordCandidate,
) ([]CrossProjectRecordQueryItem, error) {
	type sourcePage struct {
		ids     []string
		indexes []int
	}
	pages := make([]sourcePage, len(sources))
	for i, candidate := range candidates {
		packed := &pages[candidate.sourceIndex]
		packed.ids = append(packed.ids, candidate.id)
		packed.indexes = append(packed.indexes, i)
	}
	items := make([]CrossProjectRecordQueryItem, len(candidates))
	for i, source := range sources {
		packed := pages[i]
		if len(packed.ids) == 0 {
			continue
		}
		requested := recordQueryFields(source.input, source.plan.view)
		rows, err := readFormulaQueryRows(ctx, source.plan.access, packed.ids, requested, true)
		if err != nil {
			return nil, err
		}
		for j, index := range packed.indexes {
			item := rows[j].RecordQueryItem
			item.CanEdit = source.canEdit
			items[index] = CrossProjectRecordQueryItem{ProjectID: source.project.ProjectID, RecordQueryItem: item}
		}
	}
	return items, nil
}
