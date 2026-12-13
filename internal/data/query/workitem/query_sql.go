package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
)

// QueryRecords executes a single-project work-item list or filtered/sorted query.
func (s *Service) QueryRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordQueryInput) (workitemquery.RecordQueryPage, error) {
	if s == nil || s.tx == nil {
		return workitemquery.RecordQueryPage{}, platformdb.ErrNilDB
	}
	if err := normalizeRecordQuery(&input); err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	var page workitemquery.RecordQueryPage
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, configRevision, err := authorizeProjectRead(ctx, tx, caller, projectID)
		if err != nil {
			return err
		}
		plan, err := prepareProjectRecordQuery(ctx, access, input, true, false)
		if err != nil {
			return err
		}
		scope, err := recordQueryFingerprint(caller.Subject, projectID, input)
		if err != nil {
			return err
		}
		page, err = plan.page(ctx, input, scope, configRevision)
		if err != nil {
			return err
		}
		if len(page.Items) == 0 {
			return nil
		}
		scopes := make([]recordHierarchyScope, len(page.Items))
		ids := make([]string, len(page.Items))
		for i, item := range page.Items {
			scopes[i] = recordHierarchyScope{projectID: access.projectID, recordID: item.ID, admin: access.admin}
			ids[i] = item.ID
		}
		revisions, err := access.loadWorkItemRevisions(ctx, ids)
		if err != nil {
			return err
		}
		hierarchy, err := loadRecordHierarchySummaries(ctx, tx, caller.Subject, scopes)
		if err != nil {
			return err
		}
		for i, summary := range hierarchy {
			item := &page.Items[i]
			item.Parent, item.ChildCount = summary.parent, &summary.childCount
			item.WorkItemRevision = revisions[item.ID]
			if item.WorkItemRevision == "" {
				return invisibleRecord()
			}
		}
		return nil
	})
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	return page, nil
}

// Normalization and cursor helpers.
func parseRecordDisplayCode(code string) (prefix string, number int64, ok bool) {
	if !workitemquery.RecordDisplayCodeRegex.MatchString(code) {
		return "", 0, false
	}
	prefix, digits, _ := strings.Cut(code, "-")
	number, err := strconv.ParseInt(digits, 10, 64)
	return prefix, number, err == nil
}

func normalizeRecordQuerySearch(value string) (string, bool) {
	search := strings.TrimSpace(value)
	return search, utf8.ValidString(search) && utf8.RuneCountInString(search) <= 200 && !strings.ContainsRune(search, 0)
}

func normalizeRecordQuery(input *workitemquery.RecordQueryInput) error {
	search, ok := normalizeRecordQuerySearch(input.Search)
	if !ok {
		return errs.Invalid("invalid_record_query", "搜索词最多 200 字")
	}
	input.Search = search
	if input.DisplayCode != "" {
		if _, _, ok := parseRecordDisplayCode(input.DisplayCode); !ok {
			return errs.Invalid("invalid_record_query", "展示编号须为大写前缀加正整数，例如 REQ-1042")
		}
	}
	for _, id := range []string{input.ViewID, input.AssigneeID, input.BusinessLineID} {
		if id != "" && !workitemquery.ConfigIdentifier.MatchString(id) {
			return errs.Invalid("invalid_record_query", "查询标识无效")
		}
	}
	var err error
	input.TypeIDs, err = configengine.NormalizeRecordQueryIDs(input.TypeIDs, 80)
	if err != nil {
		return err
	}
	input.StatusIDs, err = configengine.NormalizeRecordQueryIDs(input.StatusIDs, 80)
	if err != nil {
		return err
	}
	businessLineFilter, err := configengine.NormalizeBusinessLineFilter((*configengine.BusinessLineFilter)(input.BusinessLineFilter))
	input.BusinessLineFilter = (*workitemquery.BusinessLineFilter)(businessLineFilter)
	if err != nil {
		return err
	}
	if input.FieldIDs != nil {
		fields, err := configengine.NormalizeRecordQueryIDs(*input.FieldIDs, 84)
		if err != nil {
			return err
		}
		if fields == nil {
			fields = []string{}
		}
		input.FieldIDs = &fields
	}
	if input.FormulaSort != nil && input.Sort != "" {
		return errs.Invalid("invalid_record_query", "公式排序和常规排序须单独使用")
	}
	if err := configengine.NormalizeRecordFormulaSort(input.FormulaSort); err != nil {
		return err
	}
	switch input.Sort {
	case "":
		if input.ViewID == "" && input.FormulaSort == nil {
			input.Sort = workitemquery.RecordQueryCreatedDesc
		}
	case workitemquery.RecordQueryCreatedDesc, workitemquery.RecordQueryCreatedAsc, workitemquery.RecordQueryTitleAsc, workitemquery.RecordQueryTitleDesc:
	default:
		return errs.Invalid("invalid_record_query", "查询排序无效")
	}
	if input.Limit == 0 {
		input.Limit = 50
	}
	if input.Limit < 1 || input.Limit > 100 {
		return errs.Invalid("invalid_record_query", "每页须查询 1 至 100 条工作项")
	}
	input.Filter, err = configengine.NormalizeRecordQueryFilterForRead(input.Filter)
	return err
}

type recordQueryOrder struct {
	sort  string
	title bool
}

var formulaRecordCursorOrder = recordQueryOrder{title: true}

func recordQueryOrderFor(sort string, view viewsquery.SavedView) recordQueryOrder {
	if sort == "" {
		sort = workitemquery.RecordQueryTitleAsc
		if view.Descending {
			sort = workitemquery.RecordQueryTitleDesc
		}
	}
	return recordQueryOrder{
		sort:  sort,
		title: sort == workitemquery.RecordQueryTitleAsc || sort == workitemquery.RecordQueryTitleDesc,
	}
}

func effectiveRecordFormulaSort(input workitemquery.RecordQueryInput, view viewsquery.SavedView) *workitemquery.RecordFormulaSort {
	if input.Sort != "" || input.FormulaSort != nil {
		return input.FormulaSort
	}
	return view.FormulaSort
}

func recordQueryFields(input workitemquery.RecordQueryInput, view viewsquery.SavedView) *[]string {
	if input.FieldIDs != nil || view.Columns == nil {
		return input.FieldIDs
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

type recordQueryPosition struct {
	Version                       int                                   `json:"v"`
	Scope                         string                                `json:"scope"`
	ConfigRevision                int64                                 `json:"configRevision"`
	ViewRevision                  workitemquery.ProjectViewReadRevision `json:"viewRevision,omitempty"`
	BusinessLineDirectoryRevision *int64                                `json:"businessLineDirectoryRevision,omitempty"`
	ID                            string                                `json:"id"`
	At                            *time.Time                            `json:"at,omitempty"`
	Title                         *string                               `json:"title,omitempty"`
}

func recordQueryChecksum(raw []byte) string {
	checksum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(checksum[:])
}

func subjectIdentityParts(subject authz.Subject) (memberID, appID, installationID string) {
	switch subject.Kind() {
	case authz.Member:
		return subject.MemberID(), "", ""
	case authz.Installation:
		return "", subject.ApplicationID(), subject.InstallationID()
	default:
		return "", "", ""
	}
}

func recordQueryFingerprint(subject authz.Subject, projectID string, input workitemquery.RecordQueryInput) (string, error) {
	input.Cursor, input.Limit = "", 0
	memberID, appID, installationID := subjectIdentityParts(subject)
	scope := struct {
		Identity [5]string
		Query    workitemquery.RecordQueryInput
	}{[5]string{subject.TenantID(), projectID, memberID, appID, installationID}, input}
	raw, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	return recordQueryChecksum(raw), nil
}

func recordQueryRevisionFingerprint(scope string, configRevision int64, viewRevision workitemquery.ProjectViewReadRevision) string {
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

func encodeRecordQueryCursor(scope string, configRevision int64, viewRevision workitemquery.ProjectViewReadRevision, directoryRevision *int64, order recordQueryOrder, row recordQueryRow) (string, error) {
	position := recordQueryPosition{
		Version:                       1,
		ConfigRevision:                configRevision,
		ViewRevision:                  viewRevision,
		BusinessLineDirectoryRevision: directoryRevision,
		ID:                            row.ID,
	}
	position.Scope = position.fingerprint(scope)
	if order.title {
		position.Title = &row.titleKey
	} else {
		position.At = &row.CreatedAt
	}
	raw, err := json.Marshal(position)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeRecordQueryCursor(cursor, scope string, configRevision int64, viewRevision workitemquery.ProjectViewReadRevision, directoryRevision *int64, order recordQueryOrder) (recordQueryPosition, error) {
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
		!ValidWorkItemID(position.ID) || position.ConfigRevision < 0 ||
		(position.ViewRevision != "" && !ValidProjectViewReadRevision(position.ViewRevision)) ||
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

// Compiled query criteria specification for static SQL execution.
type businessLineSpec struct {
	IDs               []string `json:"ids"`
	IncludeUnassigned bool     `json:"includeUnassigned,omitempty"`
}

type queryCriteriaSpec struct {
	AlwaysFalse           bool               `json:"alwaysFalse,omitempty"`
	FixedViewID           string             `json:"fixedViewId,omitempty"`
	ViewTypeID            string             `json:"viewTypeId,omitempty"`
	ViewStatusID          string             `json:"viewStatusId,omitempty"`
	HasNewWorkflowVersion *bool              `json:"hasNewWorkflowVersion,omitempty"`
	Search                string             `json:"search,omitempty"`
	ViewSearch            string             `json:"viewSearch,omitempty"`
	DisplayPrefix         string             `json:"displayPrefix,omitempty"`
	DisplayNumber         int64              `json:"displayNumber,omitempty"`
	AssigneeID            string             `json:"assigneeId,omitempty"`
	ViewAssigneeID        string             `json:"viewAssigneeId,omitempty"`
	BusinessLineID        string             `json:"businessLineId,omitempty"`
	BLFilters             []businessLineSpec `json:"blFilters,omitempty"`
	SharedTypeKeys        []string           `json:"sharedTypeKeys,omitempty"`
	SharedSearch          string             `json:"sharedSearch,omitempty"`
}

func (spec queryCriteriaSpec) isEmpty() bool {
	return !spec.AlwaysFalse && spec.FixedViewID == "" && spec.ViewStatusID == "" &&
		spec.HasNewWorkflowVersion == nil && spec.Search == "" && spec.ViewSearch == "" &&
		spec.DisplayPrefix == "" && spec.AssigneeID == "" && spec.ViewAssigneeID == "" &&
		spec.BusinessLineID == "" && len(spec.BLFilters) == 0 &&
		len(spec.SharedTypeKeys) == 0 && spec.SharedSearch == ""
}

func (spec queryCriteriaSpec) isLight() bool {
	return !spec.AlwaysFalse && spec.FixedViewID == "" && spec.ViewStatusID == "" &&
		spec.HasNewWorkflowVersion == nil && spec.ViewSearch == "" &&
		spec.DisplayPrefix == "" && spec.AssigneeID == "" && spec.ViewAssigneeID == "" &&
		len(spec.BLFilters) == 0
}

type projectRecordQuery struct {
	access                        readAccess
	view                          viewsquery.SavedView
	viewRevision                  workitemquery.ProjectViewReadRevision
	order                         recordQueryOrder
	typeIDs                       []string
	statusIDs                     []string
	spec                          queryCriteriaSpec
	filterNodes                   []configengine.CompiledRecordFilterNode
	flatAndLeaves                 []configengine.CompiledRecordFilterNode
	hasFlatAnd                    bool
	hasTreeFilter                 bool
	portableNodes                 []compiledPortableFilterNode
	portableFlatLeaves            []compiledPortableFilterNode
	hasPortableFilter             bool
	hasPortableFlatScalar         bool
	hasPortableFlatChoice         bool
	hasPortableTree               bool
	formulaPlan                   *formulaQueryPlan
	businessLineDirectoryRevision *int64
	exportOnly                    bool
}

func prepareProjectRecordQuery(ctx context.Context, access readAccess, input workitemquery.RecordQueryInput, includeViewRevision, exportOnly bool) (projectRecordQuery, error) {
	view, viewRevision, err := queryviews.LoadRecordQueryViewTx(ctx, access.tx, access.caller, access.projectID, input.ViewID, access.admin, includeViewRevision)
	if err != nil {
		return projectRecordQuery{}, err
	}
	if !exportOnly && view.Mode == workitemquery.ProjectViewModeTree {
		return projectRecordQuery{}, errs.Invalid("tree_view_query_required", "请通过树形视图接口查询此视图")
	}
	plan := projectRecordQuery{
		access:       access,
		view:         view,
		viewRevision: viewRevision,
		order:        recordQueryOrderFor(input.Sort, view),
		exportOnly:   exportOnly,
	}
	if view.Scope == workitemquery.ViewScopeFixed {
		plan.spec.FixedViewID = view.ID
	}
	types := input.TypeIDs
	if view.TypeID != "" {
		if len(types) != 0 && !slices.Contains(types, view.TypeID) {
			plan.spec.AlwaysFalse = true
		}
		types = []string{view.TypeID}
	}
	plan.typeIDs = types
	plan.statusIDs = input.StatusIDs
	plan.spec.HasNewWorkflowVersion = input.HasNewWorkflowVersion
	if view.StatusID != "" {
		plan.spec.ViewTypeID = view.TypeID
		plan.spec.ViewStatusID = view.StatusID
	}
	plan.spec.Search = input.Search
	if input.DisplayCode != "" {
		prefix, number, _ := parseRecordDisplayCode(input.DisplayCode)
		plan.spec.DisplayPrefix = prefix
		plan.spec.DisplayNumber = number
	}
	if view.Search != "" && view.Search != input.Search {
		plan.spec.ViewSearch = view.Search
	}
	plan.spec.AssigneeID = input.AssigneeID
	if view.AssigneeID != "" && view.AssigneeID != input.AssigneeID {
		plan.spec.ViewAssigneeID = view.AssigneeID
	}
	plan.spec.BusinessLineID = input.BusinessLineID
	if err := plan.addBusinessLineCriteria(ctx, input.BusinessLineFilter, view.BusinessLineFilter); err != nil {
		return projectRecordQuery{}, err
	}
	filter := combinedRecordQueryFilter(view.Filter, input.Filter)
	formulaSort := effectiveRecordFormulaSort(input, view)
	if filter != nil || formulaSort != nil {
		if err := plan.compileFieldCriteria(ctx, filter, formulaSort); err != nil {
			return projectRecordQuery{}, err
		}
	}
	return plan, nil
}

func (plan *projectRecordQuery) addBusinessLineCriteria(ctx context.Context, adHoc, saved *workitemquery.BusinessLineFilter) error {
	var directory businessLineDirectory
	if businessLineFilterUsesDirectory(adHoc) || businessLineFilterUsesDirectory(saved) {
		var err error
		directory, err = readBusinessLineDirectory(ctx, plan.access.tx, plan.access.tenantID(), plan.access.projectID)
		if err != nil {
			return err
		}
		rev := directory.Revision
		plan.businessLineDirectoryRevision = &rev
	}
	for _, filter := range []*workitemquery.BusinessLineFilter{adHoc, saved} {
		if filter == nil {
			continue
		}
		ids := businessLineFilterMatchingIDs(filter, directory)
		if len(ids) == 0 && !filter.IncludeUnassigned {
			plan.spec.AlwaysFalse = true
			continue
		}
		plan.spec.BLFilters = append(plan.spec.BLFilters, businessLineSpec{
			IDs:               sliceOrEmpty(ids),
			IncludeUnassigned: filter.IncludeUnassigned,
		})
	}
	return nil
}

func (plan *projectRecordQuery) compileFieldCriteria(ctx context.Context, filter *workitemquery.RecordQueryFilter, sort *workitemquery.RecordFormulaSort) error {
	var ids []string
	if filter != nil {
		ids = configengine.CollectRecordFilterFields(*filter, nil)
	}
	if sort != nil {
		if len(plan.typeIDs) != 1 {
			return errs.Invalid("record_formula_sort_requires_type", "按公式排序时必须选择一个工作项类型")
		}
		if !slices.Contains(ids, sort.FieldID) {
			ids = append(ids, sort.FieldID)
		}
	}
	fields, err := loadRecordFilterFields(ctx, plan.access, plan.typeIDs, ids)
	if err != nil {
		return err
	}
	if sort != nil && !fields[sort.FieldID].Formula {
		return errs.Invalid("invalid_record_formula_sort", "排序字段须为当前工作项类型的公式字段")
	}
	formulaIDs := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !fields[id].Formula })
	if len(formulaIDs) > 0 {
		var computedNodes []configengine.CompiledRecordFilterNode
		hasComputed := false
		if filter != nil {
			filterHasFormula := slices.ContainsFunc(configengine.CollectRecordFilterFields(*filter, nil), func(id string) bool { return fields[id].Formula })
			candidateNodes, err := configengine.CompileRecordFilter(*filter, fields, configengine.RecordFilterCandidate)
			if err != nil {
				return err
			}
			plan.setCompiledFilter(candidateNodes)
			if filterHasFormula {
				computedNodes, err = configengine.CompileRecordFilter(*filter, fields, configengine.RecordFilterComputed)
				if err != nil {
					return err
				}
				hasComputed = true
			}
		}
		plan.formulaPlan = &formulaQueryPlan{
			filter:      filter,
			sort:        sort,
			fields:      fields,
			ids:         formulaIDs,
			typeID:      plan.typeIDs[0],
			computed:    computedNodes,
			hasComputed: hasComputed,
		}
		return nil
	}
	if filter != nil {
		nodes, err := configengine.CompileRecordFilter(*filter, fields, configengine.RecordFilterNative)
		if err != nil {
			return err
		}
		plan.setCompiledFilter(nodes)
	}
	return nil
}

func (plan *projectRecordQuery) setCompiledFilter(nodes []configengine.CompiledRecordFilterNode) {
	if leaves, flat := extractFlatAndLeaves(nodes); flat {
		if len(leaves) > 0 {
			plan.flatAndLeaves = leaves
			plan.hasFlatAnd = true
		}
		return
	}
	plan.filterNodes = nodes
	plan.hasTreeFilter = true
}

func (plan projectRecordQuery) isUnfilteredFastPath() bool {
	return !plan.exportOnly && !plan.hasFlatAnd && !plan.hasTreeFilter && !plan.hasPortableFilter &&
		plan.spec.isEmpty() && len(plan.statusIDs) == 0 && len(plan.typeIDs) <= 1
}

func (plan projectRecordQuery) page(ctx context.Context, input workitemquery.RecordQueryInput, scope string, configRevision int64) (workitemquery.RecordQueryPage, error) {
	if plan.formulaPlan != nil {
		return plan.formulaPage(ctx, input, scope, configRevision)
	}
	position, err := decodeRecordQueryCursor(input.Cursor, scope, configRevision, plan.viewRevision, plan.businessLineDirectoryRevision, plan.order)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	requested := recordQueryFields(input, plan.view)
	formulas, formulaTypeIDs, err := plan.access.prepareFormulaProjection(ctx, requested)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	rows, err := plan.queryRows(ctx, requested, formulaTypeIDs, position, input.Limit+1)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	page := workitemquery.RecordQueryPage{
		Items:          make([]workitemquery.RecordQueryItem, 0, min(len(rows), input.Limit)),
		ConfigRevision: configRevision,
		ViewRevision:   plan.viewRevision,
	}
	if len(rows) > input.Limit {
		rows = rows[:input.Limit]
		page.NextCursor, err = encodeRecordQueryCursor(scope, configRevision, plan.viewRevision, plan.businessLineDirectoryRevision, plan.order, rows[len(rows)-1])
		if err != nil {
			return workitemquery.RecordQueryPage{}, err
		}
	}
	if err := plan.access.projectQueryFormulas(ctx, rows, formulas, requested, false); err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	for _, row := range rows {
		row.CanEdit = plan.access.canEdit
		page.Items = append(page.Items, row.RecordQueryItem)
	}
	return page, nil
}

func (plan projectRecordQuery) formulaPage(ctx context.Context, input workitemquery.RecordQueryInput, scope string, configRevision int64) (workitemquery.RecordQueryPage, error) {
	position, err := decodeRecordQueryCursor(input.Cursor, scope, configRevision, plan.viewRevision, plan.businessLineDirectoryRevision, formulaRecordCursorOrder)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	ids, err := plan.formulaRecordIDs(ctx)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	snapshot := recordQueryChecksum([]byte(strings.Join(ids, "\n")))
	if position.Title != nil {
		index := slices.Index(ids, position.ID)
		if *position.Title != snapshot || index < 0 {
			return workitemquery.RecordQueryPage{}, errs.Conflict("stale_query_cursor", "公式筛选或排序结果已更新，从查询首屏重新加载")
		}
		ids = ids[index+1:]
	}
	pageIDs := ids[:min(len(ids), input.Limit)]
	rows, err := readFormulaQueryRows(ctx, plan.access, pageIDs, recordQueryFields(input, plan.view), true)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	page := workitemquery.RecordQueryPage{
		Items:          make([]workitemquery.RecordQueryItem, 0, len(rows)),
		ConfigRevision: configRevision,
		ViewRevision:   plan.viewRevision,
	}
	if len(ids) > input.Limit {
		last := rows[len(rows)-1]
		last.titleKey = snapshot
		page.NextCursor, err = encodeRecordQueryCursor(scope, configRevision, plan.viewRevision, plan.businessLineDirectoryRevision, formulaRecordCursorOrder, last)
		if err != nil {
			return workitemquery.RecordQueryPage{}, err
		}
	}
	for _, row := range rows {
		row.CanEdit = plan.access.canEdit
		page.Items = append(page.Items, row.RecordQueryItem)
	}
	return page, nil
}

func (plan projectRecordQuery) formulaRecordIDs(ctx context.Context) ([]string, error) {
	if plan.spec.AlwaysFalse {
		return nil, nil
	}
	ids, err := plan.queryCandidateIDs(ctx, workitemquery.MaxFormulaQueryCandidates+1)
	if err != nil || len(ids) == 0 {
		return ids, err
	}
	if len(ids) > workitemquery.MaxFormulaQueryCandidates {
		return nil, formulaQueryLimit()
	}
	operands, err := plan.formulaPlan.formulaOperands(ctx, plan.access, ids)
	if err != nil {
		return nil, err
	}
	return formulaRankedRecordIDsSQL(ctx, plan.access, plan.formulaPlan, operands, plan.order)
}

func readFormulaQueryRows(ctx context.Context, access readAccess, ids []string, requested *[]string, includeProjectMetadata bool) ([]recordQueryRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	formulas, formulaTypeIDs, err := access.prepareFormulaProjection(ctx, requested)
	if err != nil {
		return nil, err
	}
	rows, err := readProjectedRowsByIDs(ctx, access, ids, requested, formulaTypeIDs, includeProjectMetadata)
	if err != nil {
		return nil, err
	}
	if err := access.projectQueryFormulas(ctx, rows, formulas, requested, !includeProjectMetadata); err != nil {
		return nil, err
	}
	byID := indexBy(rows, func(row recordQueryRow) string { return row.ID })
	ordered := make([]recordQueryRow, len(ids))
	for i, id := range ids {
		row, ok := byID[id]
		if !ok {
			return nil, invisibleRecord()
		}
		ordered[i] = row
	}
	return ordered, nil
}

// Reusable static SQL fragments (constants only so archguard verifies every statement).
const (
	sqlRecordDisplayCode = `COALESCE((
		SELECT series.prefix || '-' || r.record_number::text
		FROM project_record_number_series series
		WHERE (series.tenant_id, series.project_id, series.id) = (r.tenant_id, r.project_id, r.number_series_id)
	), '')`

	sqlWorkflowDefinitionCTE = `, workflow_definition AS MATERIALIZED (
		SELECT project.tenant_id, project.id, COALESCE((
			SELECT revision FROM project_config_revisions
			WHERE (tenant_id, project_id) = ($1, $2)
			  AND revision <= project.current_config_revision
			  AND (revision = 1 OR definition_draft_revision IS NOT NULL)
			ORDER BY revision DESC LIMIT 1
		), 0) AS revision
		FROM projects project WHERE (project.tenant_id, project.id) = ($1, $2)
	)`

	sqlHasNewWorkflowVersionFromCTE = `EXISTS (
		SELECT 1 FROM workflow_definition workflow_project
		JOIN project_record_flows workflow_pinned ON
			(workflow_pinned.tenant_id, workflow_pinned.project_id, workflow_pinned.config_revision, workflow_pinned.type_id, workflow_pinned.flow_key) =
			(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN project_record_flows workflow_available ON
			(workflow_available.tenant_id, workflow_available.project_id, workflow_available.config_revision, workflow_available.type_id, workflow_available.flow_key) =
			(r.tenant_id, r.project_id, workflow_project.revision, r.type_id, r.flow_key)
		WHERE (workflow_project.tenant_id, workflow_project.id) = (r.tenant_id, r.project_id)
			AND workflow_available.snapshot IS DISTINCT FROM workflow_pinned.snapshot
	)`

	sqlHasNewWorkflowVersionInline = `EXISTS (
		SELECT 1 FROM projects workflow_project
		JOIN project_record_flows workflow_pinned ON
			(workflow_pinned.tenant_id, workflow_pinned.project_id, workflow_pinned.config_revision, workflow_pinned.type_id, workflow_pinned.flow_key) =
			(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN project_record_flows workflow_available ON
			(workflow_available.tenant_id, workflow_available.project_id, workflow_available.config_revision, workflow_available.type_id, workflow_available.flow_key) =
			(r.tenant_id, r.project_id, COALESCE((
				SELECT revision FROM project_config_revisions
				WHERE (tenant_id, project_id) = (r.tenant_id, r.project_id)
				  AND revision <= workflow_project.current_config_revision
				  AND (revision = 1 OR definition_draft_revision IS NOT NULL)
				ORDER BY revision DESC LIMIT 1
			), 0), r.type_id, r.flow_key)
		WHERE (workflow_project.tenant_id, workflow_project.id) = (r.tenant_id, r.project_id)
			AND workflow_available.snapshot IS DISTINCT FROM workflow_pinned.snapshot
	)`

	sqlRecordAssigneesAgg = `COALESCE((
		SELECT jsonb_agg(assignee.member_id ORDER BY assignee.member_id)
		FROM record_assignees assignee
		WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (r.tenant_id, r.project_id, r.id)
	), '[]'::jsonb)`

	sqlSelectedColumnsMeta   = `r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.revision, r.attributes, r.created_at, r.business_line_id, r.number_series_id, r.record_number, r.flow_key, r.flow_config_revision`
	sqlSelectedColumnsNoMeta = `r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.revision, r.attributes, r.created_at, r.business_line_id`

	sqlFilterNodesCTE = `filter_nodes AS MATERIALIZED (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			COALESCE((el->>'formula')::boolean, false) AS formula,
			el->>'fieldId' AS field_id,
			el->>'fieldKind' AS field_kind,
			el->>'jsonKind' AS json_kind,
			el->>'operator' AS operator,
			el->'value' AS val,
			COALESCE(el->>'valueText', '') AS val_text
		FROM jsonb_array_elements(`

	sqlFilterValueMatchR = `COALESCE((CASE n.operator
		WHEN 'is_empty' THEN
			(r.attributes->n.field_id) IS NULL
			OR (r.attributes->n.field_id) = 'null'::jsonb
			OR (n.field_kind IN ('text','rich_text') AND (r.attributes->n.field_id) = '""'::jsonb)
			OR (n.json_kind = 'array' AND (r.attributes->n.field_id) = '[]'::jsonb)
		WHEN 'is_set' THEN
			jsonb_typeof(r.attributes->n.field_id) = n.json_kind
			AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->n.field_id) <> '""'::jsonb)
			AND (n.json_kind <> 'array' OR (r.attributes->n.field_id) <> '[]'::jsonb)
		WHEN 'eq' THEN
			jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND (r.attributes->n.field_id) = n.val
		WHEN 'ne' THEN
			jsonb_typeof(r.attributes->n.field_id) = n.json_kind
			AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->n.field_id) <> '""'::jsonb)
			AND (n.json_kind <> 'array' OR (r.attributes->n.field_id) <> '[]'::jsonb)
			AND (r.attributes->n.field_id) <> n.val
		WHEN 'contains' THEN
			CASE WHEN n.json_kind = 'array' THEN
				jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND ((r.attributes->n.field_id) ? n.val_text)
			ELSE
				jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND strpos(lower(r.attributes->>n.field_id), lower(n.val_text)) > 0
			END
		WHEN 'lt' THEN
			jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
				THEN (r.attributes->>n.field_id) COLLATE "C" < (n.val_text COLLATE "C")
				ELSE (r.attributes->n.field_id) < n.val END
		WHEN 'lte' THEN
			jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
				THEN (r.attributes->>n.field_id) COLLATE "C" <= (n.val_text COLLATE "C")
				ELSE (r.attributes->n.field_id) <= n.val END
		WHEN 'gt' THEN
			jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
				THEN (r.attributes->>n.field_id) COLLATE "C" > (n.val_text COLLATE "C")
				ELSE (r.attributes->n.field_id) > n.val END
		WHEN 'gte' THEN
			jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
				THEN (r.attributes->>n.field_id) COLLATE "C" >= (n.val_text COLLATE "C")
				ELSE (r.attributes->n.field_id) >= n.val END
		ELSE false END), false)`

	sqlFilterNodesCTERef = `WITH leaf AS (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'true' THEN true
			WHEN 'false' THEN false
			WHEN 'leaf' THEN COALESCE((`

	sqlFilterLeafFieldPrefix = `(` + sqlFilterValueMatchR + `) AND EXISTS (
				SELECT 1 FROM field_defs filter_field
				WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
					= (r.tenant_id, r.project_id, r.type_id, n.field_id)
				  AND (`

	sqlFilterLeafFieldSuffix = `))), false)
			ELSE NULL::boolean END AS ok
		FROM filter_nodes n
	)`

	sqlFilterLeafComputedBodyPrefix = `
				(CASE WHEN n.formula THEN (computed.values ? n.field_id) ELSE EXISTS (
					SELECT 1 FROM field_defs filter_field
					WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
						= (r.tenant_id, r.project_id, r.type_id, n.field_id)
					  AND (`

	sqlFilterLeafComputedBody = `)
				) END) AND CASE n.operator
				WHEN 'is_empty' THEN
					(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) IS NULL
					OR (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = 'null'::jsonb
					OR (n.field_kind IN ('text','rich_text') AND (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = '""'::jsonb)
					OR (n.json_kind = 'array' AND (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = '[]'::jsonb)
				WHEN 'is_set' THEN
					jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
					AND (n.field_kind NOT IN ('text','rich_text') OR (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <> '""'::jsonb)
					AND (n.json_kind <> 'array' OR (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <> '[]'::jsonb)
				WHEN 'eq' THEN
					jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
					AND (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.val
				WHEN 'ne' THEN
					jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
					AND (n.field_kind NOT IN ('text','rich_text') OR (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <> '""'::jsonb)
					AND (n.json_kind <> 'array' OR (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <> '[]'::jsonb)
					AND (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <> n.val
				WHEN 'contains' THEN
					CASE WHEN n.json_kind = 'array' THEN
						jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
						AND ((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) ? n.val_text)
					ELSE
						jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
						AND strpos(lower(CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END), lower(n.val_text)) > 0
					END
				WHEN 'lt' THEN
					jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
					AND CASE WHEN n.field_kind = 'date'
						THEN (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END) COLLATE "C" < (n.val_text COLLATE "C")
						ELSE (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) < n.val END
				WHEN 'lte' THEN
					jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
					AND CASE WHEN n.field_kind = 'date'
						THEN (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END) COLLATE "C" <= (n.val_text COLLATE "C")
						ELSE (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <= n.val END
				WHEN 'gt' THEN
					jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
					AND CASE WHEN n.field_kind = 'date'
						THEN (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END) COLLATE "C" > (n.val_text COLLATE "C")
						ELSE (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) > n.val END
				WHEN 'gte' THEN
					jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
					AND CASE WHEN n.field_kind = 'date'
						THEN (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END) COLLATE "C" >= (n.val_text COLLATE "C")
						ELSE (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) >= n.val END
				ELSE false END
			), false)
			ELSE NULL::boolean END AS ok
		FROM filter_nodes n
	)`

	sqlFilterNodesRollupSuffix = `, d3 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE((SELECT bool_and(c.ok) FROM leaf c WHERE c.parent = l.idx), true)
			WHEN 'any' THEN COALESCE((SELECT bool_or(c.ok) FROM leaf c WHERE c.parent = l.idx), false)
			ELSE l.ok END AS ok
		FROM leaf l WHERE l.depth = 3
	), d2 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE((SELECT bool_and(c.ok) FROM d3 c WHERE c.parent = l.idx), true)
			WHEN 'any' THEN COALESCE((SELECT bool_or(c.ok) FROM d3 c WHERE c.parent = l.idx), false)
			ELSE l.ok END AS ok
		FROM leaf l WHERE l.depth = 2
	)
	SELECT COALESCE(
		CASE l.op
		WHEN 'all' THEN (SELECT bool_and(c.ok) FROM d2 c WHERE c.parent = l.idx)
		WHEN 'any' THEN (SELECT bool_or(c.ok) FROM d2 c WHERE c.parent = l.idx)
		ELSE l.ok END,
		false)
	FROM leaf l WHERE l.idx = 0`

	// Light spec predicates referencing $5::jsonb (zero view/workflow/assignee/business-line-array subplans).
	sqlCriteriaLight = `
		(COALESCE($5::jsonb->>'search', '') = '' OR strpos(lower(r.title), lower($5::jsonb->>'search')) > 0)
		AND (COALESCE($5::jsonb->>'sharedSearch', '') = '' OR strpos(lower(r.title), lower($5::jsonb->>'sharedSearch')) > 0)
		AND (COALESCE($5::jsonb->>'businessLineId', '') = '' OR r.business_line_id = ($5::jsonb->>'businessLineId'))
		AND (NOT ($5::jsonb ? 'sharedTypeKeys') OR EXISTS (
			SELECT 1 FROM entity_types kind
			WHERE (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
			  AND ($5::jsonb->'sharedTypeKeys') ? kind.key
		))`

	// Spec predicates referencing $5::jsonb.
	sqlCriteriaSpecPrefix = `
		NOT COALESCE(($5::jsonb->>'alwaysFalse')::boolean, false)
		AND (COALESCE($5::jsonb->>'fixedViewId', '') = '' OR EXISTS (
			SELECT 1 FROM project_view_records pinned
			WHERE (pinned.tenant_id, pinned.project_id, pinned.view_id, pinned.record_id) =
				(r.tenant_id, r.project_id, $5::jsonb->>'fixedViewId', r.id)
		))
		AND (NOT ($5::jsonb ? 'hasNewWorkflowVersion') OR (` + sqlHasNewWorkflowVersionInline + `) = ($5::jsonb->>'hasNewWorkflowVersion')::boolean)
		AND (COALESCE($5::jsonb->>'viewStatusId', '') = '' OR CASE
			WHEN COALESCE($5::jsonb->>'viewTypeId', '') = '' THEN EXISTS (
				SELECT 1 FROM project_record_flows flow
				CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
				WHERE (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
					= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
				  AND status_definition->>'id' = r.status
				  AND status_definition->>'category' = ($5::jsonb->>'viewStatusId')
			)
			ELSE r.status = ($5::jsonb->>'viewStatusId')
		END)
		AND (COALESCE($5::jsonb->>'search', '') = '' OR strpos(lower(r.title), lower($5::jsonb->>'search')) > 0)
		AND (COALESCE($5::jsonb->>'sharedSearch', '') = '' OR strpos(lower(r.title), lower($5::jsonb->>'sharedSearch')) > 0)
		AND (NOT ($5::jsonb ? 'sharedTypeKeys') OR r.type_id IN (
			SELECT kind.id FROM entity_types kind
			WHERE (kind.tenant_id, kind.project_id) = ($1, $2)
			  AND ($5::jsonb->'sharedTypeKeys') ? kind.key
		))
		AND (COALESCE($5::jsonb->>'displayPrefix', '') = '' OR (
			r.number_series_id = (SELECT series.id FROM project_record_number_series series
				WHERE (series.tenant_id, series.project_id, series.prefix) = ($1, $2, $5::jsonb->>'displayPrefix'))
			AND r.record_number = ($5::jsonb->>'displayNumber')::bigint
		))
		AND (COALESCE($5::jsonb->>'assigneeId', '') = '' OR EXISTS (
			SELECT 1 FROM record_assignees filter_assignee
			WHERE (filter_assignee.tenant_id, filter_assignee.project_id, filter_assignee.record_id, filter_assignee.member_id)
				= (r.tenant_id, r.project_id, r.id, $5::jsonb->>'assigneeId')
		))
		AND (COALESCE($5::jsonb->>'viewAssigneeId', '') = '' OR EXISTS (
			SELECT 1 FROM record_assignees filter_assignee
			WHERE (filter_assignee.tenant_id, filter_assignee.project_id, filter_assignee.record_id, filter_assignee.member_id)
				= (r.tenant_id, r.project_id, r.id, $5::jsonb->>'viewAssigneeId')
		))
		AND (COALESCE($5::jsonb->>'businessLineId', '') = '' OR r.business_line_id = ($5::jsonb->>'businessLineId'))
		AND (NOT ($5::jsonb ? 'blFilters') OR NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements(COALESCE($5::jsonb->'blFilters', '[]'::jsonb)) AS bl(item)
			WHERE NOT (
				(COALESCE((bl.item->>'includeUnassigned')::boolean, false) AND r.business_line_id IS NULL)
				OR (r.business_line_id IS NOT NULL AND COALESCE(bl.item->'ids', '[]'::jsonb) ? r.business_line_id)
			)
		))
		AND (COALESCE($5::jsonb->>'viewSearch', '') = '' OR (
			strpos(lower(r.title), lower($5::jsonb->>'viewSearch')) > 0 OR EXISTS (
				SELECT 1 FROM field_defs search_field
				LEFT JOIN field_options search_option ON (search_option.tenant_id, search_option.project_id, search_option.type_id,
					search_option.field_id, search_option.id) = (search_field.tenant_id, search_field.project_id, search_field.type_id,
					search_field.id, r.attributes->>search_field.id)
				WHERE (search_field.tenant_id, search_field.project_id, search_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
				  AND (`

	sqlCriteriaSpecSuffix = `)
				  AND CASE search_field.kind
				  WHEN 'attachment' THEN false
				  WHEN 'formula' THEN false
				  WHEN 'tags' THEN EXISTS (SELECT 1 FROM jsonb_array_elements(
					CASE WHEN jsonb_typeof(r.attributes->search_field.id) = 'array' THEN r.attributes->search_field.id ELSE '[]'::jsonb END
				  ) AS tag(label) WHERE jsonb_typeof(tag.label) = 'string' AND strpos(lower(tag.label #>> '{}'), lower($5::jsonb->>'viewSearch')) > 0)
				  WHEN 'rich_text' THEN jsonb_typeof(r.attributes->search_field.id) = 'string'
					AND strpos(lower(r.attributes->>search_field.id), lower($5::jsonb->>'viewSearch')) > 0
				  ELSE strpos(lower(CASE WHEN search_field.kind = 'multi_select' AND jsonb_typeof(r.attributes->search_field.id) = 'array'
					THEN COALESCE((SELECT string_agg(COALESCE(choice.label, selected.option_id), ', ' ORDER BY selected.position)
						FROM jsonb_array_elements_text(r.attributes->search_field.id) WITH ORDINALITY selected(option_id, position)
						LEFT JOIN field_options choice ON (choice.tenant_id, choice.project_id, choice.type_id, choice.field_id, choice.id)
							= (search_field.tenant_id, search_field.project_id, search_field.type_id, search_field.id, selected.option_id)), '—')
					ELSE CASE COALESCE(r.attributes->search_field.id, 'null'::jsonb)
						WHEN 'null'::jsonb THEN '—' WHEN '""'::jsonb THEN '—' WHEN 'true'::jsonb THEN '是' WHEN 'false'::jsonb THEN '否'
						ELSE COALESCE(search_option.label, r.attributes->>search_field.id) END END), lower($5::jsonb->>'viewSearch')) > 0 END
			)
		))`
)

// Row scanning & projected value helpers.
type recordQueryRow struct {
	workitemquery.RecordQueryItem
	titleKey        string
	formulaReadable []string
}

func scanRecordQueryProjection(row platformdb.RowScanner, includeProjectMetadata bool) (recordQueryRow, error) {
	var result recordQueryRow
	var values, readable, assignees []byte
	targets := []any{&result.ID, &result.TypeID, &result.Title, &result.Status, &result.Revision,
		&result.CreatedAt, &result.titleKey, &values, &readable, &assignees, &result.BusinessLineID}
	if includeProjectMetadata {
		targets = append(targets, &result.DisplayCode, &result.HasNewWorkflowVersion)
	}
	if err := row.Scan(targets...); err != nil {
		return recordQueryRow{}, err
	}
	if err := json.Unmarshal(values, &result.Values); err != nil {
		return recordQueryRow{}, err
	}
	if err := json.Unmarshal(readable, &result.formulaReadable); err != nil {
		return recordQueryRow{}, err
	}
	if err := json.Unmarshal(assignees, &result.AssigneeIDs); err != nil {
		return recordQueryRow{}, err
	}
	result.CreatedAt = result.CreatedAt.UTC()
	return result, nil
}

func projectionParams(requested *[]string, formulaTypeIDs []string) (allFields bool, fieldIDs []string, formulaTypes []string) {
	if requested == nil {
		allFields = true
		fieldIDs = []string{}
	} else {
		fieldIDs = *requested
		if fieldIDs == nil {
			fieldIDs = []string{}
		}
	}
	formulaTypes = formulaTypeIDs
	if formulaTypes == nil {
		formulaTypes = []string{}
	}
	return allFields, fieldIDs, formulaTypes
}

// Single-project query execution.
func (plan projectRecordQuery) queryRows(
	ctx context.Context,
	requested *[]string,
	formulaTypeIDs []string,
	position recordQueryPosition,
	limit int,
) ([]recordQueryRow, error) {
	if plan.spec.AlwaysFalse {
		return nil, nil
	}
	if plan.isUnfilteredFastPath() {
		if plan.access.admin {
			return plan.queryRowsFastAdmin(ctx, requested, formulaTypeIDs, position, limit)
		}
		return plan.queryRowsFastMember(ctx, requested, formulaTypeIDs, position, limit)
	}
	return plan.queryRowsFiltered(ctx, requested, formulaTypeIDs, position, limit)
}

func (plan projectRecordQuery) queryRowsFastAdmin(
	ctx context.Context,
	requested *[]string,
	formulaTypeIDs []string,
	position recordQueryPosition,
	limit int,
) ([]recordQueryRow, error) {
	tenantID, projectID := plan.access.tenantID(), plan.access.projectID
	allFields, fieldIDs, formulaTypes := projectionParams(requested, formulaTypeIDs)
	singleType := ""
	if len(plan.typeIDs) == 1 {
		singleType = plan.typeIDs[0]
	}

	valuesExpr := `CASE WHEN (NOT $3::boolean AND cardinality($4::text[]) = 0) THEN '{}'::jsonb ELSE COALESCE((
		SELECT jsonb_object_agg(field.id, r.attributes->field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND field.kind <> 'formula' AND r.attributes ? field.id
		  AND ($3::boolean OR field.id = ANY($4::text[]) OR (cardinality($5::text[]) > 0 AND r.type_id = ANY($5::text[])))
	), '{}'::jsonb) END`
	readableExpr := `CASE WHEN cardinality($5::text[]) > 0 AND r.type_id = ANY($5::text[]) THEN COALESCE((
		SELECT jsonb_agg(field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
	), '[]'::jsonb) ELSE '[]'::jsonb END`
	selectProjection := sqlWorkflowDefinitionCTE + `
		SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, lower(r.title), ` + valuesExpr + `, ` + readableExpr + `,
			` + sqlRecordAssigneesAgg + `, COALESCE(r.business_line_id, ''), ` + sqlRecordDisplayCode + `, ` + sqlHasNewWorkflowVersionFromCTE + `
		FROM selected r`
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)

	var (
		rows *sql.Rows
		err  error
	)
	if singleType != "" {
		prefix := `WITH selected AS MATERIALIZED (SELECT ` + sqlSelectedColumnsMeta + ` FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + lifecycle + ` AND r.type_id = $6`
		if position.ID == "" {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at ASC, r.id ASC LIMIT $7)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, singleType, limit)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $7)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, singleType, limit)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $7)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, singleType, limit)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at DESC, r.id DESC LIMIT $7)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, singleType, limit)
			}
		} else {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) > ($8::timestamptz, $9::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $7)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, singleType, limit, *position.At, position.ID)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) > ($8::text COLLATE "C", $9::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $7)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, singleType, limit, *position.Title, position.ID)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) < ($8::text COLLATE "C", $9::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $7)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, singleType, limit, *position.Title, position.ID)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) < ($8::timestamptz, $9::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $7)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, singleType, limit, *position.At, position.ID)
			}
		}
	} else {
		prefix := `WITH selected AS MATERIALIZED (SELECT ` + sqlSelectedColumnsMeta + ` FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + lifecycle
		if position.ID == "" {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at ASC, r.id ASC LIMIT $6)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, limit)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $6)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, limit)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $6)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, limit)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at DESC, r.id DESC LIMIT $6)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, limit)
			}
		} else {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) > ($7::timestamptz, $8::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $6)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, limit, *position.At, position.ID)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) > ($7::text COLLATE "C", $8::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $6)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, limit, *position.Title, position.ID)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) < ($7::text COLLATE "C", $8::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $6)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, limit, *position.Title, position.ID)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) < ($7::timestamptz, $8::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $6)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, allFields, fieldIDs, formulaTypes, limit, *position.At, position.ID)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordQueryRow, error) {
		return scanRecordQueryProjection(row, true)
	})
}

func (plan projectRecordQuery) queryRowsFastMember(
	ctx context.Context,
	requested *[]string,
	formulaTypeIDs []string,
	position recordQueryPosition,
	limit int,
) ([]recordQueryRow, error) {
	tenantID, projectID, memberID := plan.access.tenantID(), plan.access.projectID, plan.access.memberID()
	allFields, fieldIDs, formulaTypes := projectionParams(requested, formulaTypeIDs)
	singleType := ""
	if len(plan.typeIDs) == 1 {
		singleType = plan.typeIDs[0]
	}

	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Ref("false"))
	valuesExpr := `CASE WHEN (NOT $4::boolean AND cardinality($5::text[]) = 0) THEN '{}'::jsonb ELSE COALESCE((
		SELECT jsonb_object_agg(field.id, r.attributes->field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND field.kind <> 'formula' AND r.attributes ? field.id AND ` + fieldRead + `
		  AND ($4::boolean OR field.id = ANY($5::text[]) OR (cardinality($6::text[]) > 0 AND r.type_id = ANY($6::text[])))
	), '{}'::jsonb) END`
	readableExpr := `CASE WHEN cardinality($6::text[]) > 0 AND r.type_id = ANY($6::text[]) THEN COALESCE((
		SELECT jsonb_agg(field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND ` + fieldRead + `
	), '[]'::jsonb) ELSE '[]'::jsonb END`
	selectProjection := sqlWorkflowDefinitionCTE + `
		SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, lower(r.title), ` + valuesExpr + `, ` + readableExpr + `,
			` + sqlRecordAssigneesAgg + `, COALESCE(r.business_line_id, ''), ` + sqlRecordDisplayCode + `, ` + sqlHasNewWorkflowVersionFromCTE + `
		FROM selected r`
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)

	var (
		rows *sql.Rows
		err  error
	)
	if singleType != "" {
		prefix := `WITH selected AS MATERIALIZED (SELECT ` + sqlSelectedColumnsMeta + ` FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible + ` AND r.type_id = $7`
		if position.ID == "" {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at ASC, r.id ASC LIMIT $8)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, singleType, limit)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $8)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, singleType, limit)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $8)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, singleType, limit)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at DESC, r.id DESC LIMIT $8)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, singleType, limit)
			}
		} else {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) > ($9::timestamptz, $10::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $8)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, singleType, limit, *position.At, position.ID)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) > ($9::text COLLATE "C", $10::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $8)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, singleType, limit, *position.Title, position.ID)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) < ($9::text COLLATE "C", $10::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $8)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, singleType, limit, *position.Title, position.ID)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) < ($9::timestamptz, $10::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $8)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, singleType, limit, *position.At, position.ID)
			}
		}
	} else {
		prefix := `WITH selected AS MATERIALIZED (SELECT ` + sqlSelectedColumnsMeta + ` FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible
		if position.ID == "" {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at ASC, r.id ASC LIMIT $7)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, limit)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $7)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, limit)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $7)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, limit)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at DESC, r.id DESC LIMIT $7)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, limit)
			}
		} else {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) > ($8::timestamptz, $9::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $7)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, limit, *position.At, position.ID)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) > ($8::text COLLATE "C", $9::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $7)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, limit, *position.Title, position.ID)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) < ($8::text COLLATE "C", $9::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $7)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, limit, *position.Title, position.ID)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) < ($8::timestamptz, $9::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $7)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, allFields, fieldIDs, formulaTypes, limit, *position.At, position.ID)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordQueryRow, error) {
		return scanRecordQueryProjection(row, true)
	})
}

func (plan projectRecordQuery) queryRowsFiltered(
	ctx context.Context,
	requested *[]string,
	formulaTypeIDs []string,
	position recordQueryPosition,
	limit int,
) ([]recordQueryRow, error) {
	if plan.spec.isLight() && !plan.hasTreeFilter {
		return plan.queryRowsFilteredLight(ctx, requested, formulaTypeIDs, position, limit)
	}
	if plan.hasTreeFilter || plan.spec.ViewSearch != "" {
		if _, err := plan.access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
			return nil, err
		}
	}
	specJSON, err := json.Marshal(plan.spec)
	if err != nil {
		return nil, err
	}
	var filterJSON []byte
	switch {
	case plan.hasFlatAnd:
		filterJSON, err = json.Marshal(plan.flatAndLeaves)
	case plan.hasTreeFilter:
		filterJSON, err = json.Marshal(plan.filterNodes)
	default:
		filterJSON = []byte("[]")
	}
	if err != nil {
		return nil, err
	}

	tenantID, projectID := plan.access.tenantID(), plan.access.projectID
	memberID, admin := plan.access.memberID(), plan.access.admin
	allFields, fieldIDs, formulaTypes := projectionParams(requested, formulaTypeIDs)
	typeIDs := sliceOrEmpty(plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.statusIDs)

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4))

	valuesExpr := `CASE WHEN (NOT $8::boolean AND cardinality($9::text[]) = 0) THEN '{}'::jsonb ELSE COALESCE((
		SELECT jsonb_object_agg(field.id, r.attributes->field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND field.kind <> 'formula' AND r.attributes ? field.id AND ` + fieldRead + `
		  AND ($8::boolean OR field.id = ANY($9::text[]) OR (cardinality($10::text[]) > 0 AND r.type_id = ANY($10::text[])))
	), '{}'::jsonb) END`
	readableExpr := `CASE WHEN cardinality($10::text[]) > 0 AND r.type_id = ANY($10::text[]) THEN COALESCE((
		SELECT jsonb_agg(field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND ` + fieldRead + `
	), '[]'::jsonb) ELSE '[]'::jsonb END`
	selectProjection := sqlWorkflowDefinitionCTE + `
		SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, lower(r.title), ` + valuesExpr + `, ` + readableExpr + `,
			` + sqlRecordAssigneesAgg + `, COALESCE(r.business_line_id, ''), ` + sqlRecordDisplayCode + `, ` + sqlHasNewWorkflowVersionFromCTE + `
		FROM selected r`

	commonWhere := `SELECT ` + sqlSelectedColumnsMeta + ` FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (` + sqlCriteriaSpecPrefix + searchRead + sqlCriteriaSpecSuffix + `)`

	var rows *sql.Rows
	switch {
	case plan.hasFlatAnd:
		prefix := `WITH ` + sqlFilterNodesCTE + `$12::jsonb) AS el), selected AS MATERIALIZED (` + commonWhere +
			` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR EXISTS (
				SELECT 1 FROM field_defs filter_field
				WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
					= (r.tenant_id, r.project_id, r.type_id, n.field_id)
				  AND (` + filterRead + `)))))`
		if position.ID == "" {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			}
		} else {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) > ($13::timestamptz, $14::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.At, position.ID)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) > ($13::text COLLATE "C", $14::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.Title, position.ID)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) < ($13::text COLLATE "C", $14::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.Title, position.ID)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) < ($13::timestamptz, $14::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.At, position.ID)
			}
		}
	case plan.hasTreeFilter:
		prefix := `WITH ` + sqlFilterNodesCTE + `$12::jsonb) AS el), selected AS MATERIALIZED (` + commonWhere +
			` AND (` + sqlFilterNodesCTERef + sqlFilterLeafFieldPrefix + filterRead + sqlFilterLeafFieldSuffix + sqlFilterNodesRollupSuffix + `)`
		if position.ID == "" {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			}
		} else {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) > ($13::timestamptz, $14::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.At, position.ID)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) > ($13::text COLLATE "C", $14::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.Title, position.ID)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) < ($13::text COLLATE "C", $14::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.Title, position.ID)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) < ($13::timestamptz, $14::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.At, position.ID)
			}
		}
	default:
		prefix := `WITH selected AS MATERIALIZED (` + commonWhere
		if position.ID == "" {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit)
			}
		} else {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) > ($12::timestamptz, $13::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, *position.At, position.ID)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) > ($12::text COLLATE "C", $13::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, *position.Title, position.ID)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) < ($12::text COLLATE "C", $13::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, *position.Title, position.ID)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) < ($12::timestamptz, $13::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, *position.At, position.ID)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordQueryRow, error) {
		return scanRecordQueryProjection(row, true)
	})
}

func (plan projectRecordQuery) queryRowsFilteredLight(
	ctx context.Context,
	requested *[]string,
	formulaTypeIDs []string,
	position recordQueryPosition,
	limit int,
) ([]recordQueryRow, error) {
	specJSON, err := json.Marshal(plan.spec)
	if err != nil {
		return nil, err
	}
	var filterJSON []byte
	if plan.hasFlatAnd {
		filterJSON, err = json.Marshal(plan.flatAndLeaves)
		if err != nil {
			return nil, err
		}
	}

	tenantID, projectID := plan.access.tenantID(), plan.access.projectID
	memberID, admin := plan.access.memberID(), plan.access.admin
	allFields, fieldIDs, formulaTypes := projectionParams(requested, formulaTypeIDs)
	typeIDs := sliceOrEmpty(plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.statusIDs)

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4))

	valuesExpr := `CASE WHEN (NOT $8::boolean AND cardinality($9::text[]) = 0) THEN '{}'::jsonb ELSE COALESCE((
		SELECT jsonb_object_agg(field.id, r.attributes->field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND field.kind <> 'formula' AND r.attributes ? field.id AND ` + fieldRead + `
		  AND ($8::boolean OR field.id = ANY($9::text[]) OR (cardinality($10::text[]) > 0 AND r.type_id = ANY($10::text[])))
	), '{}'::jsonb) END`
	readableExpr := `CASE WHEN cardinality($10::text[]) > 0 AND r.type_id = ANY($10::text[]) THEN COALESCE((
		SELECT jsonb_agg(field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND ` + fieldRead + `
	), '[]'::jsonb) ELSE '[]'::jsonb END`
	selectProjection := sqlWorkflowDefinitionCTE + `
		SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, lower(r.title), ` + valuesExpr + `, ` + readableExpr + `,
			` + sqlRecordAssigneesAgg + `, COALESCE(r.business_line_id, ''), ` + sqlRecordDisplayCode + `, ` + sqlHasNewWorkflowVersionFromCTE + `
		FROM selected r`

	commonWhere := `SELECT ` + sqlSelectedColumnsMeta + ` FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (` + sqlCriteriaLight + `)`

	var rows *sql.Rows
	if plan.hasFlatAnd {
		prefix := `WITH ` + sqlFilterNodesCTE + `$12::jsonb) AS el), selected AS MATERIALIZED (` + commonWhere +
			` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR EXISTS (
				SELECT 1 FROM field_defs filter_field
				WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
					= (r.tenant_id, r.project_id, r.type_id, n.field_id)
				  AND (` + filterRead + `)))))`
		if position.ID == "" {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON))
			}
		} else {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) > ($13::timestamptz, $14::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.At, position.ID)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) > ($13::text COLLATE "C", $14::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.Title, position.ID)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) < ($13::text COLLATE "C", $14::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.Title, position.ID)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) < ($13::timestamptz, $14::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, string(filterJSON), *position.At, position.ID)
			}
		}
	} else {
		prefix := `WITH selected AS MATERIALIZED (` + commonWhere
		if position.ID == "" {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit)
			}
		} else {
			switch plan.order.sort {
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) > ($12::timestamptz, $13::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, *position.At, position.ID)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) > ($12::text COLLATE "C", $13::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, *position.Title, position.ID)
			case workitemquery.RecordQueryTitleDesc:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) < ($12::text COLLATE "C", $13::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, *position.Title, position.ID)
			default:
				rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) < ($12::timestamptz, $13::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $11)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, allFields, fieldIDs, formulaTypes, limit, *position.At, position.ID)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordQueryRow, error) {
		return scanRecordQueryProjection(row, true)
	})
}

func (plan projectRecordQuery) queryCandidateIDs(ctx context.Context, limit int) ([]string, error) {
	if plan.exportOnly && !plan.access.admin {
		return plan.queryExportCandidateIDs(ctx, limit)
	}
	specJSON, err := json.Marshal(plan.spec)
	if err != nil {
		return nil, err
	}
	var filterJSON []byte
	switch {
	case plan.hasFlatAnd:
		filterJSON, err = json.Marshal(plan.flatAndLeaves)
	case plan.hasTreeFilter:
		filterJSON, err = json.Marshal(plan.filterNodes)
	default:
		filterJSON = []byte("[]")
	}
	if err != nil {
		return nil, err
	}
	portableJSON := []byte("[]")
	if plan.hasPortableFilter {
		portableJSON, err = json.Marshal(plan.portableNodes)
		if err != nil {
			return nil, err
		}
	}

	tenantID, projectID := plan.access.tenantID(), plan.access.projectID
	memberID, admin := plan.access.memberID(), plan.access.admin
	typeIDs := sliceOrEmpty(plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.statusIDs)

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	portableRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(3), authzsql.Param(4))

	commonWhere := `SELECT r.id FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (` + sqlCriteriaSpecPrefix + searchRead + sqlCriteriaSpecSuffix + `)`

	portableCheck := ` AND (NOT $9::boolean OR (` + sqlPortableFilterCTERef + portableRead + sqlPortableFilterBody + sqlPortableFilterRollupSuffix + `))`

	var rows *sql.Rows
	switch {
	case plan.hasFlatAnd && len(plan.typeIDs) == 1 && plan.spec.isEmpty() && !plan.hasPortableFilter:
		// Optimized fast path for single-type flat-AND formula candidate discovery (e.g. benchmark p10).
		if admin {
			lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
			stmt := `WITH ` + sqlFilterNodesCTE + `$5::jsonb) AS el)
				SELECT r.id FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.type_id = $3 AND ` + lifecycle + `
				  AND (cardinality($4::text[]) = 0 OR r.status = ANY($4::text[]))
				  AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT (` + sqlFilterValueMatchR + `))
				ORDER BY r.id LIMIT $6`
			rows, err = plan.access.tx.QueryContext(ctx, stmt, tenantID, projectID, plan.typeIDs[0], statusIDs, string(filterJSON), limit)
		} else {
			visMember := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)
			filterReadMember := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("n"), authzsql.Param(3), authzsql.Ref("false"))
			stmt := `WITH filter_nodes AS MATERIALIZED (
				SELECT
					el->>'fieldId' AS field_id,
					el->>'fieldKind' AS field_kind,
					el->>'jsonKind' AS json_kind,
					el->>'operator' AS operator,
					el->'value' AS val,
					COALESCE(el->>'valueText', '') AS val_text,
					(filter_field.id IS NOT NULL) AS has_field,
					COALESCE(filter_field.read_role_ids, '{}'::text[]) AS read_role_ids,
					COALESCE(filter_field.read_group_ids, '{}'::text[]) AS read_group_ids
				FROM jsonb_array_elements($6::jsonb) AS el
				LEFT JOIN field_defs filter_field
					ON (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
						= ($1, $2, $4, el->>'fieldId')
			)
				SELECT r.id FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.type_id = $4 AND ` + visMember + `
				  AND (cardinality($5::text[]) = 0 OR r.status = ANY($5::text[]))
				  AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND n.has_field AND (` + filterReadMember + `)))
				ORDER BY r.id LIMIT $7`
			rows, err = plan.access.tx.QueryContext(ctx, stmt, tenantID, projectID, memberID, plan.typeIDs[0], statusIDs, string(filterJSON), limit)
		}
	case plan.hasFlatAnd:
		if _, err := plan.access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
			return nil, err
		}
		stmt := `WITH ` + sqlFilterNodesCTE + `$11::jsonb) AS el), ` + sqlPortableNodesCTE + `$10::jsonb) AS el) ` + commonWhere +
			` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR EXISTS (
				SELECT 1 FROM field_defs filter_field
				WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
					= (r.tenant_id, r.project_id, r.type_id, n.field_id)
				  AND (` + filterRead + `)))))` + portableCheck + ` ORDER BY r.id LIMIT $8`
		rows, err = plan.access.tx.QueryContext(ctx, stmt,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, plan.hasPortableFilter, string(portableJSON), string(filterJSON))
	case plan.hasTreeFilter:
		if _, err := plan.access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
			return nil, err
		}
		stmt := `WITH ` + sqlFilterNodesCTE + `$11::jsonb) AS el), ` + sqlPortableNodesCTE + `$10::jsonb) AS el) ` + commonWhere +
			` AND (` + sqlFilterNodesCTERef + sqlFilterLeafFieldPrefix + filterRead + sqlFilterLeafFieldSuffix + sqlFilterNodesRollupSuffix + `)` +
			portableCheck + ` ORDER BY r.id LIMIT $8`
		rows, err = plan.access.tx.QueryContext(ctx, stmt,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, plan.hasPortableFilter, string(portableJSON), string(filterJSON))
	default:
		if _, err := plan.access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
			return nil, err
		}
		stmt := `WITH ` + sqlPortableNodesCTE + `$10::jsonb) AS el) ` + commonWhere + portableCheck + ` ORDER BY r.id LIMIT $8`
		rows, err = plan.access.tx.QueryContext(ctx, stmt,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, plan.hasPortableFilter, string(portableJSON))
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

func readProjectedRowsByIDs(
	ctx context.Context,
	access readAccess,
	ids []string,
	requested *[]string,
	formulaTypeIDs []string,
	includeProjectMetadata bool,
) ([]recordQueryRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	tenantID, projectID := access.tenantID(), access.projectID
	memberID, admin := access.memberID(), access.admin
	allFields, fieldIDs, formulaTypes := projectionParams(requested, formulaTypeIDs)

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4))

	valuesExpr := `CASE WHEN (NOT $6::boolean AND cardinality($7::text[]) = 0) THEN '{}'::jsonb ELSE COALESCE((
		SELECT jsonb_object_agg(field.id, r.attributes->field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND field.kind <> 'formula' AND r.attributes ? field.id AND ` + fieldRead + `
		  AND ($6::boolean OR field.id = ANY($7::text[]) OR (cardinality($8::text[]) > 0 AND r.type_id = ANY($8::text[])))
	), '{}'::jsonb) END`
	readableExpr := `CASE WHEN cardinality($8::text[]) > 0 AND r.type_id = ANY($8::text[]) THEN COALESCE((
		SELECT jsonb_agg(field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND ` + fieldRead + `
	), '[]'::jsonb) ELSE '[]'::jsonb END`

	var (
		rows *sql.Rows
		err  error
	)
	if includeProjectMetadata {
		stmt := `WITH selected AS MATERIALIZED (
			SELECT ` + sqlSelectedColumnsMeta + `
			FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible + ` AND r.id = ANY($5::uuid[])
		)` + sqlWorkflowDefinitionCTE + `
		SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, lower(r.title), ` + valuesExpr + `, ` + readableExpr + `,
			` + sqlRecordAssigneesAgg + `, COALESCE(r.business_line_id, ''), ` + sqlRecordDisplayCode + `, ` + sqlHasNewWorkflowVersionFromCTE + `
		FROM selected r`
		rows, err = access.tx.QueryContext(ctx, stmt, tenantID, projectID, memberID, admin, ids, allFields, fieldIDs, formulaTypes)
	} else {
		stmt := `WITH selected AS MATERIALIZED (
			SELECT ` + sqlSelectedColumnsNoMeta + `
			FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible + ` AND r.id = ANY($5::uuid[])
		)
		SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, lower(r.title), ` + valuesExpr + `, ` + readableExpr + `,
			` + sqlRecordAssigneesAgg + `, COALESCE(r.business_line_id, '')
		FROM selected r`
		rows, err = access.tx.QueryContext(ctx, stmt, tenantID, projectID, memberID, admin, ids, allFields, fieldIDs, formulaTypes)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordQueryRow, error) {
		return scanRecordQueryProjection(row, includeProjectMetadata)
	})
}

// Work item revision loading.
type workItemRevisionKey struct {
	projectID string
	recordID  string
}

type workItemRevisionTarget struct {
	workItemRevisionKey
	admin bool
}

type workItemRevisionFacts struct {
	projectID, recordID string
	headerGeneration    int64
	fields              json.RawMessage
	assigneeGeneration  int64
	roles               json.RawMessage
}

func (facts workItemRevisionFacts) revision(subject authz.Subject, projectID string) (workitemquery.WorkItemRevision, error) {
	memberID, appID, installationID := subjectIdentityParts(subject)
	encoded, err := json.Marshal(struct {
		Domain, TenantID, ProjectID, RecordID, MemberID, AppID, InstallationID string
		HeaderGeneration                                                       int64
		AssigneeGeneration                                                     int64
		Fields, Roles                                                          json.RawMessage
	}{
		Domain:             "work-item-mutation-v1",
		TenantID:           subject.TenantID(),
		ProjectID:          projectID,
		RecordID:           facts.recordID,
		MemberID:           memberID,
		AppID:              appID,
		InstallationID:     installationID,
		HeaderGeneration:   facts.headerGeneration,
		Fields:             facts.fields,
		AssigneeGeneration: facts.assigneeGeneration,
		Roles:              facts.roles,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return workitemquery.WorkItemRevision(hex.EncodeToString(digest[:])), nil
}

func (access readAccess) loadWorkItemRevisions(ctx context.Context, ids []string) (map[string]workitemquery.WorkItemRevision, error) {
	targets := make([]workItemRevisionTarget, 0, len(ids))
	for _, id := range ids {
		targets = append(targets, workItemRevisionTarget{workItemRevisionKey{access.projectID, id}, access.admin})
	}
	scoped, err := loadWorkItemRevisionScope(ctx, access.tx, access.caller.Subject, targets)
	if err != nil {
		return nil, err
	}
	revisions := make(map[string]workitemquery.WorkItemRevision, len(scoped))
	for key, revision := range scoped {
		revisions[key.recordID] = revision
	}
	return revisions, nil
}

func loadWorkItemRevisionScope(ctx context.Context, tx *sql.Tx, subject authz.Subject, targets []workItemRevisionTarget) (map[workItemRevisionKey]workitemquery.WorkItemRevision, error) {
	revisions := make(map[workItemRevisionKey]workitemquery.WorkItemRevision, len(targets))
	if len(targets) == 0 {
		return revisions, nil
	}
	projects, ids, admins := make([]string, 0, len(targets)), make([]string, 0, len(targets)), make([]bool, 0, len(targets))
	for _, target := range targets {
		projects = append(projects, target.projectID)
		ids = append(ids, target.recordID)
		admins = append(admins, target.admin)
	}
	memberID, _, _ := subjectIdentityParts(subject)
	query := `SELECT r.project_id, r.id, r.record_header_generation,
		COALESCE((SELECT jsonb_agg(jsonb_build_array(field.id, COALESCE(clock.generation,0)) ORDER BY field.id COLLATE "C")
			FROM field_defs field
			LEFT JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id,clock.field_id)
				=(r.tenant_id,r.project_id,r.id,field.id)
			WHERE (field.tenant_id,field.project_id,field.type_id)=(r.tenant_id,r.project_id,r.type_id)
				AND field.kind<>'formula' AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(5), authzsql.Ref("target.admin")) + `), '[]'::jsonb),
		CASE WHEN $5::text<>'' THEN COALESCE(assignee_clock.generation,0) ELSE 0 END,
		CASE WHEN $5::text<>'' THEN COALESCE((
			SELECT jsonb_agg(jsonb_build_array(role.item->>'id',COALESCE(role_clock.generation,0)) ORDER BY (role.item->>'id') COLLATE "C")
			FROM jsonb_array_elements(COALESCE(NULLIF(pinned.snapshot->'roles','null'::jsonb),'[]'::jsonb)) AS role(item)
			LEFT JOIN record_assignment_clocks role_clock ON (role_clock.tenant_id,role_clock.project_id,role_clock.record_id,role_clock.role_id)
				=(r.tenant_id,r.project_id,r.id,role.item->>'id')
			WHERE NOT (COALESCE(r.inactive_role_ids,'[]'::jsonb) ? (role.item->>'id'))
		), '[]'::jsonb) ELSE '[]'::jsonb END
		FROM unnest($2::text[],$3::uuid[],$4::boolean[]) AS target(project_id,id,admin)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,target.project_id,target.id)
		JOIN project_record_flows pinned ON (pinned.tenant_id,pinned.project_id,pinned.config_revision,pinned.type_id,pinned.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		LEFT JOIN record_assignment_clocks assignee_clock ON (assignee_clock.tenant_id,assignee_clock.project_id,assignee_clock.record_id,assignee_clock.role_id)
			=(r.tenant_id,r.project_id,r.id,'')
		WHERE ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("target.admin"), authzsql.Active)
	rows, err := tx.QueryContext(ctx, query, subject.TenantID(), projects, ids, admins, memberID)
	if err != nil {
		return nil, err
	}
	factsList, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (workItemRevisionFacts, error) {
		var facts workItemRevisionFacts
		err := row.Scan(&facts.projectID, &facts.recordID, &facts.headerGeneration, &facts.fields, &facts.assigneeGeneration, &facts.roles)
		return facts, err
	})
	if err != nil {
		return nil, err
	}
	for _, row := range factsList {
		revision, err := row.revision(subject, row.projectID)
		if err != nil {
			return nil, err
		}
		revisions[workItemRevisionKey{row.projectID, row.recordID}] = revision
	}
	return revisions, nil
}

// Hierarchy summaries (parent + childCount).
type recordHierarchyScope struct {
	projectID string
	recordID  string
	admin     bool
}

type recordHierarchySummary struct {
	parent     *workitemquery.RecordHierarchyParent
	childCount int64
}

func loadRecordHierarchySummaries(ctx context.Context, tx *sql.Tx, subject authz.Subject, scopes []recordHierarchyScope) ([]recordHierarchySummary, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	projects, ids, admins := make([]string, len(scopes)), make([]string, len(scopes)), make([]bool, len(scopes))
	for i, scope := range scopes {
		projects[i], ids[i], admins[i] = scope.projectID, scope.recordID, scope.admin
	}
	memberID, _, _ := subjectIdentityParts(subject)
	visibleParent := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("requested.admin"), authzsql.Active)
	visibleChild := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("requested.admin"), authzsql.Active)
	query := `SELECT COALESCE(parent.id::text, ''),
		COALESCE(parent.title, ''), COALESCE(parent.relation_id, ''), children.count
		FROM unnest($2::text[], $3::uuid[], $4::boolean[]) WITH ORDINALITY AS requested(project_id, id, admin, position)
		LEFT JOIN LATERAL (
			SELECT r.id, r.title, link.relation_id
			FROM LATERAL (
				SELECT inbound.tenant_id,inbound.project_id,inbound.target_id,inbound.source_id,inbound.relation_id
				FROM record_links inbound WHERE inbound.hierarchy
					AND (inbound.tenant_id,inbound.project_id,inbound.target_id)>=($1,requested.project_id,requested.id)
				ORDER BY inbound.tenant_id,inbound.project_id,inbound.target_id LIMIT 1
			) link
			JOIN LATERAL (
				SELECT candidate.* FROM records candidate
				WHERE (candidate.tenant_id,candidate.project_id,candidate.id)>=(link.tenant_id,link.project_id,link.source_id)
				ORDER BY candidate.tenant_id,candidate.project_id,candidate.id LIMIT 1
			) r ON (r.tenant_id, r.project_id, r.id) = (link.tenant_id, link.project_id, link.source_id)
			WHERE (link.tenant_id, link.project_id, link.target_id) = ($1, requested.project_id, requested.id)
				AND ` + visibleParent + `
		) parent ON true
		CROSS JOIN LATERAL (
			SELECT count(*) FROM record_links link
			JOIN LATERAL (
				SELECT candidate.* FROM records candidate
				WHERE (candidate.tenant_id,candidate.project_id,candidate.id)>=(link.tenant_id,link.project_id,link.target_id)
				ORDER BY candidate.tenant_id,candidate.project_id,candidate.id LIMIT 1
			) r ON (r.tenant_id, r.project_id, r.id) = (link.tenant_id, link.project_id, link.target_id)
			WHERE (link.tenant_id, link.project_id, link.source_id) = ($1, requested.project_id, requested.id)
				AND link.hierarchy AND ` + visibleChild + `
		) children
		ORDER BY requested.position`
	rows, err := tx.QueryContext(ctx, query, subject.TenantID(), projects, ids, admins, memberID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordHierarchySummary, error) {
		var parent workitemquery.RecordHierarchyParent
		var summary recordHierarchySummary
		err := row.Scan(&parent.ID, &parent.Title, &parent.RelationID, &summary.childCount)
		if parent.ID != "" {
			summary.parent = &parent
		}
		return summary, err
	})
}
