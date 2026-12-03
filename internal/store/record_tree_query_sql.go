package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

type recordTreeEdge struct {
	table, parent, child string
}

func (layer recordTreeLayer) edge() recordTreeEdge {
	if layer.definition.Kind == projectHierarchyTreeLevelTask {
		return recordTreeEdge{table: "tasks", parent: "owner_id", child: "id"}
	}
	return recordTreeEdge{table: "record_links", parent: "source_id", child: "target_id"}
}

func (layer recordTreeLayer) edgePredicate(query *recordQueryStatement, alias string) string {
	if layer.definition.Kind == projectHierarchyTreeLevelTask {
		return "true"
	}
	return alias + `.hierarchy AND ` + alias + `.relation_id COLLATE "C" = ` + query.bind(layer.definition.RelationID)
}

func (plan *recordTreePlan) sql(level, offset int) *recordQueryStatement {
	query := newRecordQueryStatementAt(plan.access, offset)
	query.predicates = append(query.predicates, "r.type_id = "+query.bind(plan.layers[level].definition.TypeID))
	return query
}

// compileMatches adds only the criteria for one level. An unreadable field
// cannot make a work item match, but the item may still be retained as context.
func (plan *recordTreePlan) compileMatches(ctx context.Context, query *recordQueryStatement, level int) error {
	view := plan.layers[level].view
	view.FormulaSort = nil
	query.allowFormulaCriteria = true
	if plan.search != "" && plan.search != view.Search {
		query.addViewSearch(plan.search)
	}
	return query.addCriteria(ctx, plan.access, RecordQueryInput{}, view)
}

func (plan *recordTreePlan) matchesSQL(ctx context.Context, query *recordQueryStatement, level int) (string, error) {
	if matches, computed := plan.formulaMatches[level]; computed {
		return "r.id = ANY(" + query.bind(matches) + "::uuid[])", nil
	}
	view := plan.layers[level].view
	if plan.search == "" && view.Search == "" && view.StatusID == "" && view.AssigneeID == "" &&
		view.BusinessLineFilter == nil && view.Filter == nil {
		return "true", nil
	}
	base := len(query.predicates)
	if err := plan.compileMatches(ctx, query, level); err != nil {
		return "", err
	}
	match := strings.Join(query.predicates[base:], " AND ")
	query.predicates = query.predicates[:base]
	return match, nil
}

func (plan *recordTreePlan) keptSQL(ctx context.Context, query *recordQueryStatement, level int, matches string) (string, error) {
	if level+1 == len(plan.layers) || !plan.hideEmpty && matches == "true" {
		return matches, nil
	}
	layer := plan.layers[level+1]
	edge := layer.edge()
	predicate := layer.edgePredicate(query, "tree_edge")
	child := plan.sql(level+1, query.argOffset+len(query.args))
	childMatches := "true"
	if !plan.hideEmpty || level+2 == len(plan.layers) {
		var err error
		childMatches, err = plan.matchesSQL(ctx, child, level+1)
		if err != nil {
			return "", err
		}
	}
	childKept, err := plan.keptSQL(ctx, child, level+1, childMatches)
	if err != nil {
		return "", err
	}
	query.args = append(query.args, child.args...)
	kept := `EXISTS (SELECT 1 FROM ` + edge.table + ` tree_edge
		WHERE (tree_edge.tenant_id,tree_edge.project_id,tree_edge.` + edge.parent + `) = (r.tenant_id,r.project_id,r.id)
		AND ` + predicate + ` AND EXISTS (SELECT 1 FROM ` + recordTreeRecordSeek("tree_edge.tenant_id", "tree_edge.project_id", "tree_edge."+edge.child) +
		` WHERE (r.tenant_id,r.project_id,r.id)=(tree_edge.tenant_id,tree_edge.project_id,tree_edge.` + edge.child + `) AND ` +
		strings.Join(child.predicates, " AND ") + ` AND (` + childKept + `)))`
	if plan.hideEmpty {
		return kept, nil
	}
	return "(" + matches + " OR " + kept + ")", nil
}

// A repeated root type may be promoted only when it has no visible parent
// through an incoming edge used for that type at a lower configured level.
func (plan *recordTreePlan) scopeRoots(query *recordQueryStatement) {
	if plan.anchorID != "" {
		query.predicates = append(query.predicates, "r.id = "+query.bind(plan.anchorID)+"::uuid")
		return
	}
	type parentRule struct{ kind, relation, typeID string }
	seen := make(map[parentRule]bool)
	for level := 1; level < len(plan.layers); level++ {
		layer := plan.layers[level]
		if layer.definition.TypeID != plan.layers[0].definition.TypeID {
			continue
		}
		rule := parentRule{layer.definition.Kind, layer.definition.RelationID, plan.layers[level-1].definition.TypeID}
		if seen[rule] {
			continue
		}
		seen[rule] = true
		edge := layer.edge()
		predicate := layer.edgePredicate(query, "incoming")
		parent := plan.sql(level-1, query.argOffset+len(query.args))
		query.args = append(query.args, parent.args...)
		// A hierarchy child has at most one incoming edge, and a task ID is
		// unique. Seek that edge by key before checking relation and parent ACL.
		hierarchy := ""
		if layer.definition.Kind == projectHierarchyTreeLevelHierarchy {
			hierarchy = " AND candidate.hierarchy"
		}
		query.predicates = append(query.predicates, `NOT EXISTS (SELECT 1 FROM LATERAL (
			SELECT candidate.* FROM `+edge.table+` candidate
			WHERE (candidate.tenant_id,candidate.project_id,candidate.`+edge.child+`) >= (r.tenant_id,r.project_id,r.id)`+hierarchy+`
			ORDER BY candidate.tenant_id,candidate.project_id,candidate.`+edge.child+` LIMIT 1
		) incoming WHERE (incoming.tenant_id,incoming.project_id,incoming.`+edge.child+`)=(r.tenant_id,r.project_id,r.id)
			AND `+predicate+` AND EXISTS (SELECT 1 FROM `+recordTreeRecordSeek("incoming.tenant_id", "incoming.project_id", "incoming."+edge.parent)+`
			WHERE (r.tenant_id,r.project_id,r.id)=(incoming.tenant_id,incoming.project_id,incoming.`+edge.parent+`) AND `+
			strings.Join(parent.predicates, " AND ")+`))`)
	}
}

type recordTreeSource struct {
	from, parent, parentOrder string
}

// The compound ordering keeps PostgreSQL on the primary key even when fresh
// inserts make a scope scan appear cheap. Callers verify the exact key.
func recordTreeRecordSeek(tenant, project, id string) string {
	return `LATERAL (SELECT candidate.* FROM records candidate
		WHERE (candidate.tenant_id,candidate.project_id,candidate.id) >= (` + tenant + `,` + project + `,` + id + `)
		ORDER BY candidate.tenant_id,candidate.project_id,candidate.id LIMIT 1) r`
}

func (plan *recordTreePlan) source(query *recordQueryStatement, level int, parents []string) recordTreeSource {
	if level == 0 {
		plan.scopeRoots(query)
		return recordTreeSource{from: "records r", parent: "''::text"}
	}
	layer := plan.layers[level]
	edge := layer.edge()
	parentIDs := query.bind(parents) + "::uuid[]"
	parent := "edge." + edge.parent
	query.predicates = append(query.predicates, `(edge.tenant_id,edge.project_id)=(`+query.tenantParam+`,`+query.projectParam+`)`,
		parent+" = ANY("+parentIDs+")", layer.edgePredicate(query, "edge"))
	// The same read shape serves one parent or a whole returned level. Match
	// parent IDs in one scope, then seek each candidate by project primary key.
	return recordTreeSource{
		from: edge.table + ` edge JOIN ` + recordTreeRecordSeek("edge.tenant_id", "edge.project_id", "edge."+edge.child) +
			` ON (r.tenant_id,r.project_id,r.id)=(edge.tenant_id,edge.project_id,edge.` + edge.child + `)`,
		parent: parent, parentOrder: `array_position(` + parentIDs + `, ` + parent + `), `,
	}
}

func (plan *recordTreePlan) picks(ctx context.Context, level int, parents []string, limit int, position recordQueryPosition) ([]recordTreePick, error) {
	query := plan.sql(level, 0)
	source := plan.source(query, level, parents)
	matches, err := plan.matchesSQL(ctx, query, level)
	if err != nil {
		return nil, err
	}
	kept, err := plan.keptSQL(ctx, query, level, matches)
	if err != nil {
		return nil, err
	}
	query.predicates = append(query.predicates, "("+kept+")")
	if level == 0 && plan.repeatedRoot && plan.anchorID == "" {
		query.predicates = append(query.predicates, "("+matches+")")
	}
	order := plan.layers[level].order
	if position.ID != "" {
		key := query.bindPositionKey(position, order)
		query.predicates = append(query.predicates, "("+order.key+", r.id) "+order.comparison+" ("+key+", "+query.bind(position.ID)+"::uuid)")
	}
	bound := query.bind(limit)
	return queryRows(ctx, plan.access.tx, scanRecordTreePick, `SELECT r.id, `+source.parent+`, r.created_at, lower(r.title), COALESCE((`+matches+`), false)
		FROM `+source.from+` WHERE `+strings.Join(query.predicates, " AND ")+`
		ORDER BY `+source.parentOrder+order.key+" "+order.direction+`, r.id `+order.direction+` LIMIT `+bound, query.args...)
}

func scanRecordTreePick(row scanner) (recordTreePick, error) {
	var pick recordTreePick
	err := row.Scan(&pick.id, &pick.parentID, &pick.createdAt, &pick.titleKey, &pick.matches)
	pick.createdAt = pick.createdAt.UTC()
	return pick, err
}

type recordTreeSummary struct {
	parentID      string
	matched, kept int64
}

func (plan *recordTreePlan) summaries(ctx context.Context, level int, parents []string) ([]recordTreeSummary, error) {
	query := plan.sql(level, 0)
	source := plan.source(query, level, parents)
	matches, err := plan.matchesSQL(ctx, query, level)
	if err != nil {
		return nil, err
	}
	kept, err := plan.keptSQL(ctx, query, level, matches)
	if err != nil {
		return nil, err
	}
	return queryRows(ctx, plan.access.tx, func(row scanner) (recordTreeSummary, error) {
		var summary recordTreeSummary
		err := row.Scan(&summary.parentID, &summary.matched, &summary.kept)
		return summary, err
	}, `SELECT `+source.parent+`, count(*) FILTER (WHERE `+matches+`), count(*) FILTER (WHERE `+kept+`)
		FROM `+source.from+` WHERE `+strings.Join(query.predicates, " AND ")+` GROUP BY `+source.parent, query.args...)
}

func (plan *recordTreePlan) rootOf(ctx context.Context, id string, level int) (string, error) {
	if err := plan.requireScopedTreeRecord(ctx, id, level, false); err != nil {
		return "", err
	}
	for level > 0 {
		layer := plan.layers[level]
		edge := layer.edge()
		query := plan.sql(level-1, 0)
		predicate := layer.edgePredicate(query, "edge")
		child := query.bind(id)
		err := plan.access.tx.QueryRowContext(ctx, `SELECT r.id FROM `+edge.table+` edge JOIN records r
			ON (r.tenant_id,r.project_id,r.id)=(edge.tenant_id,edge.project_id,edge.`+edge.parent+`)
			WHERE edge.`+edge.child+`=`+child+`::uuid AND `+predicate+` AND `+
			strings.Join(query.predicates, " AND "), query.args...).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", invisibleRecord()
		}
		if err != nil {
			return "", err
		}
		level--
	}
	return id, plan.requireScopedTreeRecord(ctx, id, 0, false)
}

func (plan *recordTreePlan) requireExpandedParent(ctx context.Context, id string, level int, rootID string) error {
	if level > 0 && plan.repeatedRoot && plan.anchorID == "" {
		query := plan.sql(0, 0)
		matches, err := plan.matchesSQL(ctx, query, 0)
		if err != nil {
			return err
		}
		query.predicates = append(query.predicates, "("+matches+")")
		if err := plan.requireTreeRecordBySQL(ctx, rootID, query); err != nil {
			return err
		}
	}
	return plan.requireScopedTreeRecord(ctx, id, level, true)
}

func (plan *recordTreePlan) requireScopedTreeRecord(ctx context.Context, id string, level int, requireKept bool) error {
	query := plan.sql(level, 0)
	if level == 0 {
		plan.scopeRoots(query)
	}
	if requireKept {
		ownRequired := level == 0 && plan.repeatedRoot && plan.anchorID == ""
		matches := "true"
		if ownRequired || !plan.hideEmpty || level+1 == len(plan.layers) {
			var err error
			matches, err = plan.matchesSQL(ctx, query, level)
			if err != nil {
				return err
			}
		}
		kept, err := plan.keptSQL(ctx, query, level, matches)
		if err != nil {
			return err
		}
		query.predicates = append(query.predicates, "("+kept+")")
		if ownRequired {
			query.predicates = append(query.predicates, "("+matches+")")
		}
	}
	return plan.requireTreeRecordBySQL(ctx, id, query)
}

func (plan *recordTreePlan) requireTreeRecordBySQL(ctx context.Context, id string, query *recordQueryStatement) error {
	var visible bool
	query.predicates = append(query.predicates, "r.id = "+query.bind(id)+"::uuid")
	if err := plan.access.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM records r WHERE `+
		strings.Join(query.predicates, " AND ")+`)`, query.args...).Scan(&visible); err != nil {
		return err
	}
	if !visible {
		return invisibleRecord()
	}
	return nil
}
