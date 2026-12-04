package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"ones.local/backend/internal/authzsql"
)

const maxRecordTreeRows = 2000

type RecordTreeQuery struct {
	Limit       int    `json:"limit,omitempty"`
	Cursor      string `json:"cursor,omitempty"`
	ParentID    string `json:"parentId,omitempty"`
	ParentLevel int    `json:"parentLevel,omitempty"`
	ExpandDepth int    `json:"expandDepth,omitempty"`
	Search      string `json:"search,omitempty"`
}

type RecordTreePage struct {
	Rows           []RecordTreeRow         `json:"rows"`
	NextCursor     string                  `json:"nextCursor,omitempty"`
	Truncated      bool                    `json:"truncated"`
	ConfigRevision int64                   `json:"configRevision"`
	ViewRevision   ProjectViewReadRevision `json:"viewRevision,omitempty"`
}

type RecordTreeRow struct {
	Record      RecordQueryItem `json:"record"`
	ProjectID   string          `json:"projectId"`
	Level       int             `json:"level"`
	ParentID    string          `json:"parentId,omitempty"`
	ChildCount  int64           `json:"childCount"`
	HasChildren bool            `json:"hasChildren"`
	Context     bool            `json:"context"`
	ChildCursor string          `json:"childCursor,omitempty"`
}

func (s *Store) QueryProjectViewTree(ctx context.Context, actor Principal, projectID, viewID string, input RecordTreeQuery) (RecordTreePage, error) {
	if !configIdentifier.MatchString(viewID) {
		return RecordTreePage{}, invalid("invalid_view_id", "请选择有效的视图")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordTreePage{}, err
	}
	defer tx.Rollback()
	access, configRevision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "project_view.query_tree")
	if err != nil {
		return RecordTreePage{}, err
	}
	view, err := findProjectTreeView(ctx, access, viewID)
	if err != nil {
		return RecordTreePage{}, err
	}
	if view.Tree == nil || view.Mode != "tree" {
		return RecordTreePage{}, invalid("invalid_tree_view", "请选择树形视图")
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, projectID, configRevision)
	if err != nil {
		return RecordTreePage{}, err
	}
	tree, err := resolveProjectTreeView(&definition, view)
	if err != nil {
		return RecordTreePage{}, err
	}
	viewRevision, err := projectViewReadRevision(ctx, access, view)
	if err != nil {
		return RecordTreePage{}, err
	}
	page, err := queryRecordTree(ctx, access, tree, view, configRevision, viewRevision, "", input)
	if err != nil {
		return RecordTreePage{}, err
	}
	return page, tx.Commit()
}

func findProjectTreeView(ctx context.Context, access recordAccess, id string) (SavedView, error) {
	actor := access.actor
	var view SavedView
	var err error
	if actor.IsApplication() {
		view, err = scanAccessibleView(access.tx.QueryRowContext(ctx, `SELECT id,revision,settings,access_mode,''::text,false,active_generation FROM project_views
			WHERE (project_views.tenant_id,project_views.project_id,project_views.id)=($1,$2,$3) AND `+applicationProjectViewVisibilitySQL,
			actor.TenantID, access.projectID, id))
	} else {
		view, err = findView(ctx, access.tx, actor, access.projectID, id, access.admin)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return SavedView{}, missing("view_not_found", "视图不存在或无法访问")
	}
	if err != nil {
		return SavedView{}, err
	}
	return view, requireProjectViewQueryAudience(view, access.admin)
}

type recordTreeLayer struct {
	definition ProjectHierarchyTreeLevel
	view       SavedView
	order      recordQueryOrder
	columns    *[]string
}

type recordTreePlan struct {
	access            recordAccess
	viewID, anchorID  string
	search            string
	hideEmpty         bool
	repeatedRoot      bool
	layers            []recordTreeLayer
	configRevision    int64
	viewRevision      ProjectViewReadRevision
	directoryRevision *int64
	formulaMatches    map[int][]string
}

type recordTreePick struct {
	id, parentID, titleKey string
	createdAt              time.Time
	matches                bool
}

type recordTreeNode struct {
	row      RecordTreeRow
	children []*recordTreeNode
}

func normalizeRecordTreeQuery(input *RecordTreeQuery, depth int) error {
	var err error
	input.Limit, err = recordPageLimit(input.Limit)
	if err != nil {
		return err
	}
	search, ok := normalizeRecordQuerySearch(input.Search)
	if !ok {
		return invalid("invalid_record_query", "搜索词最多 200 字")
	}
	input.Search = search
	if input.ExpandDepth == 0 {
		input.ExpandDepth = 1
	}
	if input.ExpandDepth < 1 || input.ExpandDepth > maxRecordHierarchyDepth {
		return invalid("invalid_tree_expand_depth", "树形查询一次可展开 1 至 10 层")
	}
	if input.ParentID == "" && input.ParentLevel != 0 || input.ParentID != "" &&
		(!ValidWorkItemID(input.ParentID) || input.ParentLevel < 1 || input.ParentLevel >= depth) {
		return invalid("invalid_tree_parent", "请选择当前树中可展开的父项及其层级")
	}
	return nil
}

func queryRecordTree(ctx context.Context, access recordAccess, tree ProjectHierarchyTree, view SavedView,
	configRevision int64, viewRevision ProjectViewReadRevision, anchorID string, input RecordTreeQuery,
) (RecordTreePage, error) {
	if view.Tree == nil {
		return RecordTreePage{}, invalid("invalid_tree_view", "请选择树形视图")
	}
	plan := newRecordTreePlan(access, tree, view, configRevision, viewRevision, anchorID)
	if err := normalizeRecordTreeQuery(&input, len(plan.layers)); err != nil {
		return RecordTreePage{}, err
	}
	plan.search = input.Search
	level := input.ParentLevel
	var rootID string
	if input.ParentID != "" {
		var err error
		rootID, err = plan.rootOf(ctx, input.ParentID, level-1)
		if err != nil {
			return RecordTreePage{}, err
		}
	}
	if err := plan.prepareFormulaMatches(ctx, input.ParentID, level-1, rootID); err != nil {
		return RecordTreePage{}, err
	}
	if input.ParentID != "" {
		if err := plan.requireExpandedParent(ctx, input.ParentID, level-1, rootID); err != nil {
			return RecordTreePage{}, err
		}
	}
	picks, next, err := plan.page(ctx, level, input)
	if err != nil {
		return RecordTreePage{}, err
	}
	page := RecordTreePage{Rows: []RecordTreeRow{}, NextCursor: next, ConfigRevision: configRevision, ViewRevision: viewRevision}
	return plan.expand(ctx, page, level, input.ExpandDepth, picks)
}

func newRecordTreePlan(access recordAccess, tree ProjectHierarchyTree, view SavedView, configRevision int64,
	viewRevision ProjectViewReadRevision, anchorID string,
) recordTreePlan {
	plan := recordTreePlan{
		access: access, viewID: view.ID, anchorID: anchorID, hideEmpty: view.Tree.HideEmptyAncestors,
		configRevision: configRevision, viewRevision: viewRevision,
		layers: make([]recordTreeLayer, 0, 1+len(tree.Levels)), formulaMatches: make(map[int][]string),
	}
	rootColumns := recordQueryFields(RecordQueryInput{}, view)
	if rootColumns != nil && view.GroupFieldID != "" && !slices.Contains(*rootColumns, view.GroupFieldID) {
		withGroup := append(slices.Clone(*rootColumns), view.GroupFieldID)
		rootColumns = &withGroup
	}
	view.TypeID = tree.RootTypeID
	plan.layers = append(plan.layers, recordTreeLayer{
		definition: ProjectHierarchyTreeLevel{TypeID: tree.RootTypeID}, view: view,
		order: recordQueryOrderFor(view.Tree.RootSort, view), columns: rootColumns,
	})
	for i, level := range tree.Levels {
		override := view.Tree.level(i + 2)
		layerView := SavedView{ViewInput: ViewInput{TypeID: level.TypeID, Search: view.Search,
			Filter: override.Filter, FormulaSort: override.FormulaSort, Columns: override.Columns}}
		plan.layers = append(plan.layers, recordTreeLayer{definition: level, view: layerView,
			order: recordQueryOrderFor(override.Sort, layerView), columns: recordQueryFields(RecordQueryInput{}, layerView)})
		plan.repeatedRoot = plan.repeatedRoot || level.TypeID == tree.RootTypeID
	}
	return plan
}

func (plan *recordTreePlan) cursorScope(parentID string, level int) (string, error) {
	actor := plan.access.actor
	raw, err := json.Marshal(struct {
		Identity [5]string
		View     string
		Anchor   string
		Parent   string
		Level    int
		Search   string
	}{[5]string{actor.TenantID, plan.access.projectID, actor.MemberID, actor.AppID, actor.InstallationID},
		plan.viewID, plan.anchorID, parentID, level, plan.search})
	return recordQueryChecksum(append([]byte("record-tree:v1\x00"), raw...)), err
}

func (plan *recordTreePlan) cursorOrder(level int) recordQueryOrder {
	if plan.layers[level].view.FormulaSort != nil {
		return formulaRecordCursorOrder
	}
	return plan.layers[level].order
}

func (plan *recordTreePlan) encodeCursor(pick recordTreePick, level int) (string, error) {
	scope, err := plan.cursorScope(pick.parentID, level)
	if err != nil {
		return "", err
	}
	return encodeRecordQueryCursor(scope, plan.configRevision, plan.viewRevision, plan.directoryRevision, plan.cursorOrder(level),
		recordQueryRow{RecordQueryItem: RecordQueryItem{ID: pick.id, CreatedAt: pick.createdAt}, titleKey: pick.titleKey})
}

func (plan *recordTreePlan) page(ctx context.Context, level int, input RecordTreeQuery) ([]recordTreePick, string, error) {
	scope, err := plan.cursorScope(input.ParentID, level)
	if err != nil {
		return nil, "", err
	}
	position, err := decodeRecordQueryCursor(input.Cursor, scope, plan.configRevision, plan.viewRevision, plan.directoryRevision, plan.cursorOrder(level))
	if err != nil {
		return nil, "", err
	}
	var parents []string
	if input.ParentID != "" {
		parents = []string{input.ParentID}
	}
	if plan.layers[level].view.FormulaSort != nil {
		picks, err := plan.formulaSortedPicks(ctx, level, parents)
		if err != nil {
			return nil, "", err
		}
		if position.Title != nil {
			index := slices.IndexFunc(picks, func(pick recordTreePick) bool { return pick.id == position.ID })
			if index < 0 || picks[index].titleKey != *position.Title {
				return nil, "", conflict("stale_query_cursor", "公式排序结果已更新，从查询首屏重新加载")
			}
			picks = picks[index+1:]
		}
		return plan.limitPage(picks, level, input.Limit)
	}
	picks, err := plan.picks(ctx, level, parents, input.Limit+1, position)
	if err != nil {
		return nil, "", err
	}
	return plan.limitPage(picks, level, input.Limit)
}

func (plan *recordTreePlan) limitPage(picks []recordTreePick, level, limit int) ([]recordTreePick, string, error) {
	if len(picks) <= limit {
		return picks, "", nil
	}
	picks = picks[:limit]
	last := picks[len(picks)-1]
	cursor, err := plan.encodeCursor(last, level)
	return picks, cursor, err
}

func (plan *recordTreePlan) expand(ctx context.Context, page RecordTreePage, level, depth int, picks []recordTreePick) (RecordTreePage, error) {
	var roots []*recordTreeNode
	var parents map[string]*recordTreeNode
	all := make([]*recordTreeNode, 0, len(picks))
	for end := min(level+depth, len(plan.layers)); level < end && len(picks) != 0; level++ {
		nodes, err := plan.readNodes(ctx, level, picks)
		if err != nil {
			return RecordTreePage{}, err
		}
		if parents == nil {
			roots = nodes
		} else {
			for _, node := range nodes {
				parent := parents[node.row.ParentID]
				parent.children = append(parent.children, node)
			}
		}
		all = append(all, nodes...)
		if level+1 == len(plan.layers) {
			break
		}
		parentIDs := make([]string, 0, len(nodes))
		parents = make(map[string]*recordTreeNode, len(nodes))
		for _, node := range nodes {
			id := node.row.Record.ID
			parentIDs = append(parentIDs, id)
			parents[id] = node
		}
		summaries, err := plan.summaries(ctx, level+1, parentIDs)
		if err != nil {
			return RecordTreePage{}, err
		}
		for _, summary := range summaries {
			node := parents[summary.parentID]
			node.row.ChildCount, node.row.HasChildren = summary.matched, summary.kept != 0
		}
		if level+1 == end {
			break
		}
		remaining := maxRecordTreeRows - len(all)
		picks, err = plan.prefetch(ctx, level+1, parentIDs, remaining)
		if err != nil {
			return RecordTreePage{}, err
		}
		if len(picks) > remaining {
			page.Truncated = true
			picks = picks[:remaining]
			if err := plan.setChildCursors(level+1, summaries, parents, picks); err != nil {
				return RecordTreePage{}, err
			}
		}
	}
	ids := make([]string, 0, len(all))
	seen := make(map[string]bool, len(all))
	for _, node := range all {
		id := node.row.Record.ID
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	revisions, err := plan.access.loadWorkItemRevisions(ctx, ids, authzsql.Active)
	if err != nil {
		return RecordTreePage{}, err
	}
	for _, node := range all {
		node.row.Record.WorkItemRevision = revisions[node.row.Record.ID]
		if node.row.Record.WorkItemRevision == "" {
			return RecordTreePage{}, invisibleRecord()
		}
	}
	page.Rows = appendRecordTreeRows(page.Rows, roots)
	return page, nil
}

func (plan *recordTreePlan) prefetch(ctx context.Context, level int, parents []string, remaining int) ([]recordTreePick, error) {
	if plan.layers[level].view.FormulaSort != nil {
		return plan.formulaSortedPicks(ctx, level, parents)
	}
	return plan.picks(ctx, level, parents, remaining+1, recordQueryPosition{})
}

func (plan *recordTreePlan) setChildCursors(level int, summaries []recordTreeSummary, parents map[string]*recordTreeNode, picks []recordTreePick) error {
	returned := make(map[string]int64, len(parents))
	last := make(map[string]recordTreePick, len(parents))
	for _, pick := range picks {
		returned[pick.parentID]++
		last[pick.parentID] = pick
	}
	for _, summary := range summaries {
		if count := returned[summary.parentID]; count == 0 || count == summary.kept {
			continue
		}
		cursor, err := plan.encodeCursor(last[summary.parentID], level)
		if err != nil {
			return err
		}
		parents[summary.parentID].row.ChildCursor = cursor
	}
	return nil
}

func (plan *recordTreePlan) readNodes(ctx context.Context, level int, picks []recordTreePick) ([]*recordTreeNode, error) {
	ids := make([]string, len(picks))
	for i, pick := range picks {
		ids[i] = pick.id
	}
	rows, err := readFormulaQueryRows(ctx, plan.access, ids, plan.layers[level].columns, true)
	if err != nil {
		return nil, err
	}
	nodes := make([]*recordTreeNode, 0, len(rows))
	for i, row := range rows {
		row.CanEdit = plan.access.admin || plan.access.projectEditor
		nodes = append(nodes, &recordTreeNode{row: RecordTreeRow{
			Record: row.RecordQueryItem, ProjectID: plan.access.projectID, Level: level + 1,
			ParentID: picks[i].parentID, Context: !picks[i].matches,
		}})
	}
	return nodes, nil
}

func appendRecordTreeRows(rows []RecordTreeRow, nodes []*recordTreeNode) []RecordTreeRow {
	for _, node := range nodes {
		rows = append(rows, node.row)
		rows = appendRecordTreeRows(rows, node.children)
	}
	return rows
}

func treeFormulaMembership(picks []recordTreePick) string {
	ids := make([]string, len(picks))
	for i, pick := range picks {
		ids[i] = pick.id
	}
	return recordQueryChecksum([]byte(strings.Join(ids, "\n")))
}
