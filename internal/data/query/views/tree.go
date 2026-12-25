package views

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
)

const (
	recordQueryCreatedDesc = "created_desc"
	recordQueryCreatedAsc  = "created_asc"
	recordQueryTitleAsc    = "title_asc"
	recordQueryTitleDesc   = "title_desc"

	maxFormulaQueryCandidates = 2000
	maxFormulaQueryBytes      = 16 << 20
	formulaQueryBatchSize     = 50
)

type recordQueryOrder struct {
	sort  string
	title bool
}

var formulaRecordCursorOrder = recordQueryOrder{title: true}

func recordQueryOrderFor(sort string, view viewsquery.SavedView) recordQueryOrder {
	if sort == "" {
		sort = recordQueryTitleAsc
		if view.Descending {
			sort = recordQueryTitleDesc
		}
	}
	return recordQueryOrder{
		sort:  sort,
		title: sort == recordQueryTitleAsc || sort == recordQueryTitleDesc,
	}
}

func recordQueryFields(view viewsquery.SavedView) *[]string {
	if view.Columns == nil {
		return nil
	}
	fields := slices.DeleteFunc(slices.Clone(*view.Columns), func(id string) bool {
		switch id {
		case "__status", "__assignees", "__schedule", "__type":
			return true
		default:
			return false
		}
	})
	return &fields
}

func recordPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, errs.Invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

func normalizeRecordQuerySearch(value string) (string, bool) {
	search := strings.TrimSpace(value)
	return search, utf8.ValidString(search) && utf8.RuneCountInString(search) <= 200 && !strings.ContainsRune(search, 0)
}

func invisibleRecord() error {
	return errs.Concealed("record_not_found", "工作项不存在或无法访问")
}

func formulaQueryLimit() error {
	return errs.Invalid("formula_query_limit", "公式查询范围过大，请先缩小工作项范围后重试")
}

// projectedRecordRow is an internal scanned record row before attaching WorkItemRevision.
type projectedRecordRow struct {
	viewsquery.WorkItemQuerySnapshot
	titleKey        string
	formulaReadable []string
}

type recordQueryPosition struct {
	Version                       int                                `json:"v"`
	Scope                         string                             `json:"scope"`
	ConfigRevision                int64                              `json:"configRevision"`
	ViewRevision                  viewsquery.ProjectViewReadRevision `json:"viewRevision,omitempty"`
	BusinessLineDirectoryRevision *int64                             `json:"businessLineDirectoryRevision,omitempty"`
	ID                            string                             `json:"id"`
	At                            *time.Time                         `json:"at,omitempty"`
	Title                         *string                            `json:"title,omitempty"`
}

func recordQueryRevisionFingerprint(scope string, configRevision int64, viewRevision viewsquery.ProjectViewReadRevision) string {
	raw := scope + ":" + strconv.FormatInt(configRevision, 10) + ":" + string(viewRevision)
	return recordQueryChecksum([]byte(raw))
}

func (position recordQueryPosition) fingerprint(scope string) string {
	scope = recordQueryRevisionFingerprint(scope, position.ConfigRevision, position.ViewRevision)
	if position.BusinessLineDirectoryRevision != nil {
		scope = recordQueryChecksum([]byte(scope + ":" + strconv.FormatInt(*position.BusinessLineDirectoryRevision, 10)))
	}
	return scope
}

func encodeRecordQueryCursor(scope string, configRevision int64, viewRevision viewsquery.ProjectViewReadRevision,
	directoryRevision *int64, order recordQueryOrder, id string, createdAt time.Time, titleKey string,
) (string, error) {
	position := recordQueryPosition{
		Version:                       1,
		ConfigRevision:                configRevision,
		ViewRevision:                  viewRevision,
		BusinessLineDirectoryRevision: directoryRevision,
		ID:                            id,
	}
	position.Scope = position.fingerprint(scope)
	if order.title {
		position.Title = &titleKey
	} else {
		position.At = &createdAt
	}
	raw, err := json.Marshal(position)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeRecordQueryCursor(cursor, scope string, configRevision int64, viewRevision viewsquery.ProjectViewReadRevision,
	directoryRevision *int64, order recordQueryOrder,
) (recordQueryPosition, error) {
	if cursor == "" {
		return recordQueryPosition{}, nil
	}
	badCursor := errs.Invalid("invalid_cursor", "工作项查询分页标识无效或不属于此查询")
	if len(cursor) > 4096 {
		return recordQueryPosition{}, badCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || !utf8.Valid(raw) {
		return recordQueryPosition{}, badCursor
	}
	var position recordQueryPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Version != 1 ||
		!platformid.IsValidUUIDv7(position.ID) || position.ConfigRevision < 0 ||
		(position.ViewRevision != "" && !viewsquery.ValidProjectViewReadRevision(position.ViewRevision)) ||
		(position.BusinessLineDirectoryRevision != nil && *position.BusinessLineDirectoryRevision < 0) ||
		position.Scope != position.fingerprint(scope) ||
		(position.At == nil) == (position.Title == nil) {
		return recordQueryPosition{}, badCursor
	}
	if position.ConfigRevision != configRevision || position.ViewRevision != viewRevision {
		return recordQueryPosition{}, errs.Conflict("stale_query_cursor", "项目配置或保存视图已更新，从查询首屏重新加载")
	}
	if (position.BusinessLineDirectoryRevision == nil) != (directoryRevision == nil) {
		return recordQueryPosition{}, badCursor
	}
	if directoryRevision != nil && *position.BusinessLineDirectoryRevision != *directoryRevision {
		return recordQueryPosition{}, errs.Conflict("stale_query_cursor", "业务线目录已更新，从查询首屏重新加载")
	}
	if order.title != (position.Title != nil) || (position.At != nil && position.At.IsZero()) ||
		(position.Title != nil && strings.ContainsRune(*position.Title, 0)) {
		return recordQueryPosition{}, badCursor
	}
	return position, nil
}

type treeLayer struct {
	definition hierarchyTreeLevel
	view       viewsquery.SavedView
	order      recordQueryOrder
	columns    *[]string
}

type formulaLayerPlan struct {
	filter      *viewsquery.RecordQueryFilter
	sort        *viewsquery.RecordFormulaSort
	fields      map[string]configengine.RecordFilterField
	ids         []string
	typeID      string
	candidate   treeLevelSpec
	computed    []configengine.CompiledRecordFilterNode
	hasComputed bool
}

type treePlan struct {
	access            readAccess
	viewID, anchorID  string
	search            string
	quickFilterIDs    []string
	hideEmpty         bool
	repeatedRoot      bool
	layers            []treeLayer
	specs             []treeLevelSpec
	rootRules         []repeatedRootRule
	configRevision    int64
	viewRevision      viewsquery.ProjectViewReadRevision
	directoryRevision *int64
	formulaMatches    map[int][]string
}

type treePick struct {
	id, parentID, titleKey string
	createdAt              time.Time
	matches                bool
}

type treeNode struct {
	row      viewsquery.TreeRow
	children []*treeNode
}

type treeSummary struct {
	parentID      string
	matched, kept int64
}

func normalizeTreeQuery(input *viewsquery.TreeQuery, depth int) error {
	var err error
	input.Limit, err = recordPageLimit(input.Limit)
	if err != nil {
		return err
	}
	search, ok := normalizeRecordQuerySearch(input.Search)
	if !ok {
		return errs.Invalid("invalid_record_query", "搜索词最多 200 字")
	}
	input.Search = search
	if input.ExpandDepth == 0 {
		input.ExpandDepth = 1
	}
	if input.ExpandDepth < 1 || input.ExpandDepth > maxRecordHierarchyDepth {
		return errs.Invalid("invalid_tree_expand_depth", "树形查询一次可展开 1 至 10 层")
	}
	if err := validateWindowInput(*input); err != nil {
		return err
	}
	if input.ParentID == "" && input.ParentLevel != 0 || input.ParentID != "" &&
		(!platformid.IsValidUUIDv7(input.ParentID) || input.ParentLevel < 1 || input.ParentLevel >= depth) {
		return errs.Invalid("invalid_tree_parent", "请选择当前树中可展开的父项及其层级")
	}
	input.QuickFilterIDs, err = configengine.NormalizeQuickFilterIDs(input.QuickFilterIDs)
	return err
}

func queryRecordTree(ctx context.Context, access readAccess, tree hierarchyTree, view viewsquery.SavedView,
	configRevision int64, viewRevision viewsquery.ProjectViewReadRevision, input viewsquery.TreeQuery,
) (viewsquery.TreePage, error) {
	return queryRecordTreeWithScope(ctx, access, tree, view, configRevision, viewRevision, view.ID, "", input)
}

func queryRecordTreeWithScope(ctx context.Context, access readAccess, tree hierarchyTree, view viewsquery.SavedView,
	configRevision int64, viewRevision viewsquery.ProjectViewReadRevision, cursorViewID, anchorID string, input viewsquery.TreeQuery,
) (viewsquery.TreePage, error) {
	if view.Tree == nil {
		return viewsquery.TreePage{}, errs.Invalid("invalid_tree_view", "请选择树形视图")
	}
	var err error
	input.QuickFilterIDs, err = configengine.NormalizeQuickFilterIDs(input.QuickFilterIDs)
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	quickFilters, err := configengine.ResolveViewQuickFilters(view.QuickFilters, input.QuickFilterIDs)
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	if len(quickFilters) != 0 {
		filters := make([]*viewsquery.RecordQueryFilter, 0, len(quickFilters)+1)
		filters = append(filters, view.Filter)
		filters = append(filters, quickFilters...)
		view.Filter = configengine.CombineRecordQueryFilters(filters...)
	}
	plan := newTreePlan(access, tree, view, configRevision, viewRevision)
	plan.viewID = cursorViewID
	plan.anchorID = anchorID
	plan.quickFilterIDs = input.QuickFilterIDs
	if anchorID != "" {
		plan.repeatedRoot = false
		plan.rootRules = nil
	}
	if err := normalizeTreeQuery(&input, len(plan.layers)); err != nil {
		return viewsquery.TreePage{}, err
	}
	plan.search = input.Search
	level := input.ParentLevel
	var rootID string
	if input.ParentID != "" {
		var err error
		rootID, err = plan.rootOf(ctx, input.ParentID, level-1)
		if err != nil {
			return viewsquery.TreePage{}, err
		}
	}
	if err := plan.prepareLevels(ctx, input.ParentID, level-1, rootID); err != nil {
		return viewsquery.TreePage{}, err
	}
	if input.ParentID != "" {
		if err := plan.requireExpandedParent(ctx, input.ParentID, level-1, rootID); err != nil {
			return viewsquery.TreePage{}, err
		}
	}
	page := viewsquery.TreePage{
		Rows:           []viewsquery.TreeRow{},
		ConfigRevision: configRevision,
		ViewRevision:   viewRevision,
	}
	if input.Windowed() {
		return plan.window(ctx, page, input)
	}
	picks, next, err := plan.page(ctx, level, input)
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	page.NextCursor = next
	return plan.expand(ctx, page, level, input.ExpandDepth, picks)
}

func newTreePlan(access readAccess, tree hierarchyTree, view viewsquery.SavedView, configRevision int64,
	viewRevision viewsquery.ProjectViewReadRevision,
) treePlan {
	plan := treePlan{
		access:         access,
		viewID:         view.ID,
		hideEmpty:      view.Tree.HideEmptyAncestors,
		configRevision: configRevision,
		viewRevision:   viewRevision,
		layers:         make([]treeLayer, 0, 1+len(tree.Levels)),
		formulaMatches: make(map[int][]string),
	}
	rootColumns := recordQueryFields(view)
	if rootColumns != nil && view.GroupFieldID != "" && !slices.Contains(*rootColumns, view.GroupFieldID) {
		withGroup := append(slices.Clone(*rootColumns), view.GroupFieldID)
		rootColumns = &withGroup
	}
	view.TypeID = tree.RootTypeID
	plan.layers = append(plan.layers, treeLayer{
		definition: hierarchyTreeLevel{TypeID: tree.RootTypeID},
		view:       view,
		order:      recordQueryOrderFor(view.Tree.RootSort, view),
		columns:    rootColumns,
	})
	seenRules := make(map[repeatedRootRule]bool)
	for i, level := range tree.Levels {
		override := view.Tree.Level(i + 2)
		layerView := viewsquery.SavedView{ViewInput: viewsquery.ViewInput{
			TypeID:      level.TypeID,
			Search:      view.Search,
			Filter:      override.Filter,
			FormulaSort: override.FormulaSort,
			Columns:     override.Columns,
		}}
		plan.layers = append(plan.layers, treeLayer{
			definition: level,
			view:       layerView,
			order:      recordQueryOrderFor(override.Sort, layerView),
			columns:    recordQueryFields(layerView),
		})
		if level.TypeID == tree.RootTypeID {
			plan.repeatedRoot = true
			rule := repeatedRootRule{
				Kind:         level.Kind,
				RelationID:   level.RelationID,
				ParentTypeID: plan.layers[i].definition.TypeID,
			}
			if !seenRules[rule] {
				seenRules[rule] = true
				plan.rootRules = append(plan.rootRules, rule)
			}
		}
	}
	return plan
}

func (plan *treePlan) hasMatchesCriteria(level int) bool {
	if _, computed := plan.formulaMatches[level]; computed {
		return true
	}
	view := plan.layers[level].view
	return plan.search != "" || view.Search != "" || view.StatusID != "" || view.AssigneeID != "" ||
		view.BusinessLineFilter != nil || view.Filter != nil || view.Scope == viewScopeFixed
}

func (plan *treePlan) prepareLevels(ctx context.Context, parentID string, parentLevel int, rootID string) error {
	plan.specs = make([]treeLevelSpec, len(plan.layers))
	formulaPlans := make(map[int]*formulaLayerPlan)
	last := -1
	for level, layer := range plan.layers {
		spec, fplan, dirRev, err := plan.compileLayerSpec(ctx, level, layer)
		if err != nil {
			return err
		}
		plan.specs[level] = spec
		if level == 0 {
			plan.directoryRevision = dirRev
		}
		if fplan != nil {
			formulaPlans[level] = fplan
			if level >= parentLevel {
				last = level
			}
		}
	}
	if parentLevel > 0 && plan.repeatedRoot && formulaPlans[0] != nil {
		if err := plan.computeFormulaMatches(ctx, formulaPlans[0], 0, []string{rootID}); err != nil {
			return err
		}
	}
	if last < 0 {
		return nil
	}
	level := max(parentLevel, 0)
	ids := []string{parentID}
	if parentID == "" {
		if plan.anchorID != "" {
			ids = []string{plan.anchorID}
		} else {
			var err error
			ids, err = plan.formulaCandidateIDs(ctx, 0, nil)
			if err != nil {
				return err
			}
		}
	}
	for ; level <= last; level++ {
		if fplan := formulaPlans[level]; fplan != nil {
			if err := plan.computeFormulaMatches(ctx, fplan, level, ids); err != nil {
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

func (plan *treePlan) compileLayerSpec(ctx context.Context, level int, layer treeLayer) (treeLevelSpec, *formulaLayerPlan, *int64, error) {
	view := layer.view
	spec := treeLevelSpec{
		Level:      level,
		TypeID:     layer.definition.TypeID,
		EdgeKind:   layer.definition.Kind,
		RelationID: layer.definition.RelationID,
		StatusID:   view.StatusID,
		AssigneeID: view.AssigneeID,
	}
	if view.Scope == viewScopeFixed {
		spec.FixedViewID = view.ID
	}
	if plan.search != "" && plan.search != view.Search {
		spec.Searches = append(spec.Searches, plan.search)
	}
	if view.Search != "" {
		spec.Searches = append(spec.Searches, view.Search)
	}
	var dirRev *int64
	if view.BusinessLineFilter != nil {
		var directory viewsquery.BusinessLineDirectory
		if view.BusinessLineFilter.UsesDirectory() {
			var err error
			directory, err = readBusinessLineDirectory(ctx, plan.access.tx, plan.access.caller.Subject.TenantID(), plan.access.projectID)
			if err != nil {
				return treeLevelSpec{}, nil, nil, err
			}
			rev := directory.Revision
			dirRev = &rev
		}
		spec.HasBusinessLine = true
		spec.BusinessLineIDs = sliceOrEmpty(view.BusinessLineFilter.MatchingLineIDs(directory))
		spec.IncludeUnassignedBL = view.BusinessLineFilter.IncludeUnassigned
	}
	if view.Filter == nil {
		return spec, nil, dirRev, nil
	}
	fieldIDs := configengine.CollectRecordFilterFields(*view.Filter, nil)
	fields, err := loadRecordFilterFields(ctx, plan.access, layer.definition.TypeID, fieldIDs)
	if err != nil {
		return treeLevelSpec{}, nil, nil, err
	}
	view.Filter, err = ResolveRecordFilterTx(ctx, plan.access.tx, plan.access.caller, plan.access.projectID, view.Filter, fields)
	if err != nil {
		return treeLevelSpec{}, nil, nil, err
	}
	formulaIDs := slices.DeleteFunc(slices.Clone(fieldIDs), func(id string) bool { return !fields[id].Formula })
	if len(formulaIDs) == 0 {
		nodes, err := configengine.CompileRecordFilter(*view.Filter, fields, configengine.RecordFilterNative)
		if err != nil {
			return treeLevelSpec{}, nil, nil, err
		}
		spec.HasFilter = true
		spec.FilterNodes = nodes
		return spec, nil, dirRev, nil
	}
	candidateNodes, err := configengine.CompileRecordFilter(*view.Filter, fields, configengine.RecordFilterCandidate)
	if err != nil {
		return treeLevelSpec{}, nil, nil, err
	}
	computedNodes, err := configengine.CompileRecordFilter(*view.Filter, fields, configengine.RecordFilterComputed)
	if err != nil {
		return treeLevelSpec{}, nil, nil, err
	}
	candidateSpec := spec
	candidateSpec.HasFilter = true
	candidateSpec.FilterNodes = candidateNodes
	fplan := &formulaLayerPlan{
		filter:      view.Filter,
		fields:      fields,
		ids:         formulaIDs,
		typeID:      layer.definition.TypeID,
		candidate:   candidateSpec,
		computed:    computedNodes,
		hasComputed: true,
	}
	return spec, fplan, dirRev, nil
}

func (plan *treePlan) computeFormulaMatches(ctx context.Context, fplan *formulaLayerPlan, level int, ids []string) error {
	if len(ids) == 0 {
		plan.formulaMatches[level] = []string{}
		plan.specs[level].HasFormulaMatches = true
		plan.specs[level].FormulaMatchIDs = []string{}
		return nil
	}
	matches, err := plan.formulaRecordIDs(ctx, fplan, ids, plan.layers[level].order)
	if err != nil {
		return err
	}
	matches = sliceOrEmpty(matches)
	plan.formulaMatches[level] = matches
	plan.specs[level].HasFormulaMatches = true
	plan.specs[level].FormulaMatchIDs = matches
	return nil
}

func (plan *treePlan) formulaRecordIDs(ctx context.Context, fplan *formulaLayerPlan, candidateIDs []string, order recordQueryOrder) ([]string, error) {
	ids, err := plan.formulaCandidateRecordIDsSQL(ctx, fplan.candidate, candidateIDs)
	if err != nil || len(ids) == 0 {
		return ids, err
	}
	if len(ids) > maxFormulaQueryCandidates {
		return nil, formulaQueryLimit()
	}
	operands, err := plan.formulaOperands(ctx, fplan, ids)
	if err != nil {
		return nil, err
	}
	return plan.formulaRankedRecordIDsSQL(ctx, fplan, operands, order)
}

func (plan *treePlan) formulaOperands(ctx context.Context, fplan *formulaLayerPlan, ids []string) (string, error) {
	catalog, err := plan.access.formulaFields(ctx)
	if err != nil {
		return "", err
	}
	dependencies := make(map[string]bool)
	for _, field := range requestedFormulaFields(catalog[fplan.typeID], &fplan.ids) {
		if field.Formula != nil {
			walkFormulaFields(field.Formula.Expression, func(id string) bool { dependencies[id] = true; return true })
		}
	}
	dependencyIDs := slices.Sorted(maps.Keys(dependencies))
	var encoded bytes.Buffer
	encoded.WriteByte('[')
	for batch := range slices.Chunk(ids, formulaQueryBatchSize) {
		rows, fields, err := plan.readProjectedRows(ctx, batch, &fplan.ids, &dependencyIDs, false)
		if err != nil {
			return "", err
		}
		if err := plan.access.projectQueryFormulaOperands(ctx, rows, fields, &fplan.ids); err != nil {
			return "", err
		}
		for _, row := range rows {
			entry, err := json.Marshal(struct {
				ID     string                     `json:"id"`
				Values map[string]json.RawMessage `json:"values"`
			}{row.ID, row.Values})
			if err != nil {
				return "", err
			}
			if encoded.Len()+len(entry)+2 > maxFormulaQueryBytes {
				return "", formulaQueryLimit()
			}
			if encoded.Len() > 1 {
				encoded.WriteByte(',')
			}
			encoded.Write(entry)
		}
	}
	encoded.WriteByte(']')
	return encoded.String(), nil
}

func (plan *treePlan) formulaSortedPicks(ctx context.Context, level int, parents []string) ([]treePick, error) {
	picks, err := plan.picks(ctx, level, parents, maxFormulaQueryCandidates+1, recordQueryPosition{})
	if err != nil || len(picks) == 0 {
		return picks, err
	}
	if len(picks) > maxFormulaQueryCandidates {
		return nil, formulaQueryLimit()
	}
	ids := make([]string, 0, len(picks))
	byID := make(map[string]treePick, len(picks))
	for _, pick := range picks {
		ids = append(ids, pick.id)
		byID[pick.id] = pick
	}
	layer := plan.layers[level]
	fields, err := loadRecordFilterFields(ctx, plan.access, layer.definition.TypeID, []string{layer.view.FormulaSort.FieldID})
	if err != nil {
		return nil, err
	}
	if !fields[layer.view.FormulaSort.FieldID].Formula {
		return nil, errs.Invalid("invalid_record_formula_sort", "排序字段须为当前工作项类型的公式字段")
	}
	fplan := &formulaLayerPlan{
		sort:   layer.view.FormulaSort,
		fields: fields,
		ids:    []string{layer.view.FormulaSort.FieldID},
		typeID: layer.definition.TypeID,
		candidate: treeLevelSpec{
			Level:  level,
			TypeID: layer.definition.TypeID,
		},
	}
	ids, err = plan.formulaRecordIDs(ctx, fplan, ids, layer.order)
	if err != nil {
		return nil, err
	}
	byParent := make(map[string][]treePick, max(len(parents), 1))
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

func (plan *treePlan) cursorScope(parentID string, level int) (string, error) {
	subject := plan.access.caller.Subject
	memberID, appID, installationID := "", "", ""
	switch subject.Kind() {
	case authz.Member:
		memberID = subject.MemberID()
	case authz.Installation:
		appID = subject.ApplicationID()
		installationID = subject.InstallationID()
	}
	raw, err := json.Marshal(struct {
		Identity     [5]string
		View         string
		Anchor       string
		Parent       string
		Level        int
		Search       string
		QuickFilters []string `json:",omitempty"`
	}{
		[5]string{subject.TenantID(), plan.access.projectID, memberID, appID, installationID},
		plan.viewID, plan.anchorID, parentID, level, plan.search, plan.quickFilterIDs,
	})
	return recordQueryChecksum(append([]byte("record-tree:v1\x00"), raw...)), err
}

func (plan *treePlan) cursorOrder(level int) recordQueryOrder {
	if plan.layers[level].view.FormulaSort != nil {
		return formulaRecordCursorOrder
	}
	return plan.layers[level].order
}

func (plan *treePlan) encodeCursor(pick treePick, level int) (string, error) {
	scope, err := plan.cursorScope(pick.parentID, level)
	if err != nil {
		return "", err
	}
	return encodeRecordQueryCursor(scope, plan.configRevision, plan.viewRevision, plan.directoryRevision, plan.cursorOrder(level),
		pick.id, pick.createdAt, pick.titleKey)
}

func (plan *treePlan) page(ctx context.Context, level int, input viewsquery.TreeQuery) ([]treePick, string, error) {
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
			index := slices.IndexFunc(picks, func(pick treePick) bool { return pick.id == position.ID })
			if index < 0 || picks[index].titleKey != *position.Title {
				return nil, "", errs.Conflict("stale_query_cursor", "公式排序结果已更新，从查询首屏重新加载")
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

func (plan *treePlan) limitPage(picks []treePick, level, limit int) ([]treePick, string, error) {
	if len(picks) <= limit {
		return picks, "", nil
	}
	picks = picks[:limit]
	last := picks[len(picks)-1]
	cursor, err := plan.encodeCursor(last, level)
	return picks, cursor, err
}

func (plan *treePlan) expand(ctx context.Context, page viewsquery.TreePage, level, depth int, picks []treePick) (viewsquery.TreePage, error) {
	var roots []*treeNode
	var parents map[string]*treeNode
	all := make([]*treeNode, 0, len(picks))
	for end := min(level+depth, len(plan.layers)); level < end && len(picks) != 0; level++ {
		nodes, err := plan.readNodes(ctx, level, picks)
		if err != nil {
			return viewsquery.TreePage{}, err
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
		parents = make(map[string]*treeNode, len(nodes))
		for _, node := range nodes {
			id := node.row.Record.ID
			parentIDs = append(parentIDs, id)
			parents[id] = node
		}
		summaries, err := plan.summaries(ctx, level+1, parentIDs)
		if err != nil {
			return viewsquery.TreePage{}, err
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
			return viewsquery.TreePage{}, err
		}
		if len(picks) > remaining {
			page.Truncated = true
			picks = picks[:remaining]
			if err := plan.setChildCursors(level+1, summaries, parents, picks); err != nil {
				return viewsquery.TreePage{}, err
			}
		}
	}
	if err := plan.readRevisions(ctx, all); err != nil {
		return viewsquery.TreePage{}, err
	}
	page.Rows = appendTreeRows(page.Rows, roots)
	return page, plan.access.completeRows(ctx, page.Rows)
}

func (plan *treePlan) readRevisions(ctx context.Context, nodes []*treeNode) error {
	ids := make([]string, 0, len(nodes))
	seen := make(map[string]bool, len(nodes))
	for _, node := range nodes {
		id := node.row.Record.ID
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	revisions, err := plan.access.loadWorkItemRevisions(ctx, ids)
	if err != nil {
		return err
	}
	for _, node := range nodes {
		node.row.Record.Revision = revisions[node.row.Record.ID]
		if node.row.Record.Revision == "" {
			return invisibleRecord()
		}
	}
	return nil
}

// countChildren tells each row whether it can be expanded.
func (plan *treePlan) countChildren(ctx context.Context, level int, nodes []*treeNode) error {
	if level+1 == len(plan.layers) {
		return nil
	}
	parents := make([]string, 0, len(nodes))
	for _, node := range nodes {
		parents = append(parents, node.row.Record.ID)
	}
	summaries, err := plan.summaries(ctx, level+1, parents)
	if err != nil {
		return err
	}
	byParent := indexBy(summaries, func(summary treeSummary) string { return summary.parentID })
	for _, node := range nodes {
		summary := byParent[node.row.Record.ID]
		node.row.ChildCount, node.row.HasChildren = summary.matched, summary.kept != 0
	}
	return nil
}

func (plan *treePlan) prefetch(ctx context.Context, level int, parents []string, remaining int) ([]treePick, error) {
	if plan.layers[level].view.FormulaSort != nil {
		return plan.formulaSortedPicks(ctx, level, parents)
	}
	return plan.picks(ctx, level, parents, remaining+1, recordQueryPosition{})
}

func (plan *treePlan) setChildCursors(level int, summaries []treeSummary, parents map[string]*treeNode, picks []treePick) error {
	returned := make(map[string]int64, len(parents))
	last := make(map[string]treePick, len(parents))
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

func (plan *treePlan) readNodes(ctx context.Context, level int, picks []treePick) ([]*treeNode, error) {
	ids := make([]string, len(picks))
	for i, pick := range picks {
		ids[i] = pick.id
	}
	rows, fields, err := plan.readProjectedRows(ctx, ids, plan.layers[level].columns, nil, true)
	if err != nil {
		return nil, err
	}
	if err := plan.access.projectQueryFormulas(ctx, rows, fields, plan.layers[level].columns); err != nil {
		return nil, err
	}
	byID := indexBy(rows, func(row projectedRecordRow) string { return row.ID })
	nodes := make([]*treeNode, 0, len(picks))
	for i, id := range ids {
		row, ok := byID[id]
		if !ok {
			return nil, invisibleRecord()
		}
		row.CanEdit = plan.access.admin || plan.access.projectEditor
		nodes = append(nodes, &treeNode{row: viewsquery.TreeRow{
			Record:    row.WorkItemQuerySnapshot,
			ProjectID: plan.access.projectID,
			Level:     level + 1,
			ParentID:  picks[i].parentID,
			Context:   !picks[i].matches,
		}})
	}
	return nodes, nil
}

func appendTreeRows(rows []viewsquery.TreeRow, nodes []*treeNode) []viewsquery.TreeRow {
	for _, node := range nodes {
		rows = append(rows, node.row)
		rows = appendTreeRows(rows, node.children)
	}
	return rows
}

func treeFormulaMembership(picks []treePick) string {
	ids := make([]string, len(picks))
	for i, pick := range picks {
		ids[i] = pick.id
	}
	return recordQueryChecksum([]byte(strings.Join(ids, "\n")))
}
