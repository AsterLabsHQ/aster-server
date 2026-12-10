package store

import (
	"context"
	"strings"

	"ones.local/backend/internal/platform/validate"
)

// Only formula filters require advance evaluation of reachable work items.
// Native filters are evaluated by the page statement, and formula sorting is
// evaluated separately after tree membership has been established.
func (plan *recordTreePlan) prepareFormulaMatches(ctx context.Context, parentID string, parentLevel int, rootID string) error {
	queries := make(map[int]*recordQueryStatement)
	last := -1
	for level := range plan.layers {
		query := plan.sql(level, 0)
		if err := plan.compileMatches(ctx, query, level); err != nil {
			return err
		}
		if level == 0 {
			plan.directoryRevision = query.businessLineDirectoryRevision
		}
		if query.formulaPlan != nil {
			queries[level] = query
			if level >= parentLevel {
				last = level
			}
		}
	}
	if parentLevel > 0 && plan.repeatedRoot && plan.anchorID == "" && queries[0] != nil {
		if err := plan.computeFormulaMatches(ctx, queries[0], 0, []string{rootID}); err != nil {
			return err
		}
	}
	if last < 0 {
		return nil
	}
	level := max(parentLevel, 0)
	ids := []string{parentID}
	if parentID == "" {
		var err error
		ids, err = plan.formulaCandidateIDs(ctx, 0, nil)
		if err != nil {
			return err
		}
	}
	for ; level <= last; level++ {
		if query := queries[level]; query != nil {
			if err := plan.computeFormulaMatches(ctx, query, level, ids); err != nil {
				return err
			}
		}
		if level < last && len(ids) != 0 {
			var err error
			ids, err = plan.formulaCandidateIDs(ctx, level+1, ids)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (plan *recordTreePlan) formulaCandidateIDs(ctx context.Context, level int, parents []string) ([]string, error) {
	query := plan.sql(level, 0)
	source := plan.source(query, level, parents)
	ids, err := queryRows(ctx, plan.access.tx, scanFormulaQueryID, `SELECT r.id FROM `+source.from+` WHERE `+
		strings.Join(query.predicates, " AND ")+` LIMIT `+query.bind(maxFormulaQueryCandidates+1), query.args...)
	if err == nil && len(ids) > maxFormulaQueryCandidates {
		return nil, formulaQueryLimit()
	}
	return ids, err
}

func (plan *recordTreePlan) computeFormulaMatches(ctx context.Context, query *recordQueryStatement, level int, ids []string) error {
	if len(ids) == 0 {
		plan.formulaMatches[level] = []string{}
		return nil
	}
	query.predicates = append(query.predicates, "r.id = ANY("+query.bind(ids)+"::uuid[])")
	matches, err := query.formulaRecordIDs(ctx, plan.access, plan.layers[level].order)
	if err == nil {
		plan.formulaMatches[level] = validate.SliceOrEmpty(matches)
	}
	return err
}

func (plan *recordTreePlan) formulaSortedPicks(ctx context.Context, level int, parents []string) ([]recordTreePick, error) {
	picks, err := plan.picks(ctx, level, parents, maxFormulaQueryCandidates+1, recordQueryPosition{})
	if err != nil || len(picks) == 0 {
		return picks, err
	}
	if len(picks) > maxFormulaQueryCandidates {
		return nil, formulaQueryLimit()
	}
	ids := make([]string, 0, len(picks))
	byID := make(map[string]recordTreePick, len(picks))
	for _, pick := range picks {
		ids = append(ids, pick.id)
		byID[pick.id] = pick
	}
	layer := plan.layers[level]
	query := plan.sql(level, 0)
	if err := query.addFieldCriteria(ctx, plan.access, nil, layer.view.FormulaSort, []string{layer.definition.TypeID}); err != nil {
		return nil, err
	}
	query.predicates = append(query.predicates, "r.id = ANY("+query.bind(ids)+"::uuid[])")
	ids, err = query.formulaRecordIDs(ctx, plan.access, layer.order)
	if err != nil {
		return nil, err
	}
	byParent := make(map[string][]recordTreePick, max(len(parents), 1))
	for _, id := range ids {
		pick := byID[id]
		byParent[pick.parentID] = append(byParent[pick.parentID], pick)
	}
	if level == 0 {
		parents = []string{""}
	}
	picks = picks[:0]
	for _, parentID := range parents {
		siblings := byParent[parentID]
		fingerprint := treeFormulaMembership(siblings)
		for _, sibling := range siblings {
			sibling.titleKey = fingerprint
			picks = append(picks, sibling)
		}
	}
	return picks, nil
}
