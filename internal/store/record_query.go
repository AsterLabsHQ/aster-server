package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/authzsql"
)

type RecordQueryInput struct {
	TypeIDs               []string            `json:"typeIds,omitempty"`
	StatusIDs             []string            `json:"statusIds,omitempty"`
	Search                string              `json:"search,omitempty"`
	DisplayCode           string              `json:"displayCode,omitempty"`
	AssigneeID            string              `json:"assigneeId,omitempty"`
	BusinessLineID        string              `json:"businessLineId,omitempty"`
	BusinessLineFilter    *BusinessLineFilter `json:"businessLineFilter,omitempty"`
	HasNewWorkflowVersion *bool               `json:"hasNewWorkflowVersion,omitempty"`
	ViewID                string              `json:"viewId,omitempty"`
	Filter                *RecordQueryFilter  `json:"filter,omitempty"`
	FieldIDs              *[]string           `json:"fieldIds,omitempty"`
	Sort                  string              `json:"sort,omitempty"`
	FormulaSort           *RecordFormulaSort  `json:"formulaSort,omitempty"`
	Limit                 int                 `json:"limit,omitempty"`
	Cursor                string              `json:"cursor,omitempty"`
}

type RecordFormulaSort struct {
	FieldID   string `json:"fieldId"`
	Direction string `json:"direction"`
}

type RecordQueryItem struct {
	ID                    string                     `json:"id"`
	Parent                *RecordHierarchyParent     `json:"parent,omitempty"`
	ChildCount            *int64                     `json:"childCount,omitempty"`
	DisplayCode           string                     `json:"displayCode,omitempty"`
	TypeID                string                     `json:"typeId"`
	BusinessLineID        string                     `json:"businessLineId,omitempty"`
	Title                 string                     `json:"title"`
	Status                string                     `json:"status"`
	WorkItemRevision      WorkItemRevision           `json:"-"`
	Revision              int64                      `json:"revision"`
	Values                map[string]json.RawMessage `json:"values"`
	AssigneeIDs           []string                   `json:"assigneeIds"`
	CreatedAt             time.Time                  `json:"createdAt"`
	CanEdit               bool                       `json:"canEdit"`
	HasNewWorkflowVersion *bool                      `json:"hasNewWorkflowVersion,omitempty"`
}

type RecordQueryPage struct {
	Items          []RecordQueryItem       `json:"items"`
	NextCursor     string                  `json:"nextCursor,omitempty"`
	ConfigRevision int64                   `json:"configRevision"`
	ViewRevision   ProjectViewReadRevision `json:"viewRevision,omitempty"`
}

const (
	recordQueryCreatedDesc   = "created_desc"
	recordQueryCreatedAsc    = "created_asc"
	recordQueryTitleAsc      = "title_asc"
	recordQueryTitleDesc     = "title_desc"
	recordDisplayCodePattern = `^[A-Z][A-Z0-9]{0,11}-[1-9][0-9]{0,18}$`
)

var recordDisplayCodeRegex = regexp.MustCompile(recordDisplayCodePattern)

func parseRecordDisplayCode(code string) (prefix string, number int64, ok bool) {
	if !recordDisplayCodeRegex.MatchString(code) {
		return "", 0, false
	}
	prefix, digits, _ := strings.Cut(code, "-")
	number, err := strconv.ParseInt(digits, 10, 64)
	return prefix, number, err == nil
}

func (s *Store) QueryRecords(ctx context.Context, actor Principal, projectID string, input RecordQueryInput) (RecordQueryPage, error) {
	if err := normalizeRecordQuery(&input); err != nil {
		return RecordQueryPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordQueryPage{}, err
	}
	defer tx.Rollback()
	configRevision, canEdit, err := authorizeRecordForm(ctx, tx, actor, projectID, false)
	if err != nil {
		return RecordQueryPage{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordQueryPage{}, err
	}
	plan, err := prepareProjectRecordQuery(ctx, access, input)
	if err != nil {
		return RecordQueryPage{}, err
	}
	scope, err := recordQueryFingerprint(actor, projectID, input)
	if err != nil {
		return RecordQueryPage{}, err
	}
	page, err := plan.page(ctx, input, scope, configRevision, canEdit)
	if err != nil {
		return RecordQueryPage{}, err
	}
	scopes := make([]recordHierarchyScope, len(page.Items))
	ids := make([]string, len(page.Items))
	for i, item := range page.Items {
		scopes[i] = access.hierarchyScope(item.ID)
		ids[i] = item.ID
	}
	revisions, err := access.loadWorkItemRevisions(ctx, ids, authzsql.Active)
	if err != nil {
		return RecordQueryPage{}, err
	}
	hierarchy, err := loadRecordHierarchySummaries(ctx, tx, actor, scopes)
	if err != nil {
		return RecordQueryPage{}, err
	}
	for i, summary := range hierarchy {
		item := &page.Items[i]
		item.Parent, item.ChildCount = summary.parent, &summary.childCount
		item.WorkItemRevision = revisions[item.ID]
		if item.WorkItemRevision == "" {
			return RecordQueryPage{}, invisibleRecord()
		}
	}
	return page, tx.Commit()
}

type projectRecordQuery struct {
	access       recordAccess
	view         SavedView
	viewRevision ProjectViewReadRevision
	order        recordQueryOrder
	query        *recordQueryStatement
}

func prepareProjectRecordQuery(ctx context.Context, access recordAccess, input RecordQueryInput) (projectRecordQuery, error) {
	view, err := loadRecordQueryView(ctx, access, input.ViewID)
	if err != nil {
		return projectRecordQuery{}, err
	}
	if view.Mode == "tree" {
		return projectRecordQuery{}, invalid("tree_view_query_required", "请通过树形视图接口查询此视图")
	}
	query := newRecordQueryStatement(access)
	query.includeProjectMetadata = true
	query.allowFormulaCriteria = true
	if err := query.addCriteria(ctx, access, input, view); err != nil {
		return projectRecordQuery{}, err
	}
	viewRevision, err := projectViewReadRevision(ctx, access, view)
	if err != nil {
		return projectRecordQuery{}, err
	}
	return projectRecordQuery{access: access, view: view, viewRevision: viewRevision, order: recordQueryOrderFor(input.Sort, view), query: query}, nil
}

func (plan projectRecordQuery) page(ctx context.Context, input RecordQueryInput, scope string, configRevision int64, canEdit bool) (RecordQueryPage, error) {
	query, access, view, sort := plan.query, plan.access, plan.view, plan.order
	if query.formulaPlan != nil {
		return query.formulaQueryPage(ctx, access, input, view, plan.viewRevision, sort, scope, configRevision, canEdit)
	}
	position, err := decodeRecordQueryCursor(input.Cursor, scope, configRevision, plan.viewRevision, query.businessLineDirectoryRevision, sort)
	if err != nil {
		return RecordQueryPage{}, err
	}
	requested := recordQueryFields(input, view)
	formulas, err := query.prepareFormulaProjection(ctx, access, requested)
	if err != nil {
		return RecordQueryPage{}, err
	}
	statement := query.statement(input, view, sort, position)
	rows, err := queryRows(ctx, access.tx, scanProjectRecordQueryRow, statement, query.args...)
	if err != nil {
		return RecordQueryPage{}, err
	}
	page := RecordQueryPage{
		Items: make([]RecordQueryItem, 0, min(len(rows), input.Limit)), ConfigRevision: configRevision, ViewRevision: plan.viewRevision,
	}
	if len(rows) > input.Limit {
		rows = rows[:input.Limit]
		page.NextCursor, err = encodeRecordQueryCursor(scope, configRevision, plan.viewRevision, query.businessLineDirectoryRevision, sort, rows[len(rows)-1])
		if err != nil {
			return RecordQueryPage{}, err
		}
	}
	if err := access.projectRecordQueryFormulas(ctx, rows, formulas, requested, false); err != nil {
		return RecordQueryPage{}, err
	}
	for _, row := range rows {
		row.CanEdit = canEdit
		page.Items = append(page.Items, row.RecordQueryItem)
	}
	return page, nil
}

func loadRecordQueryView(ctx context.Context, access recordAccess, id string) (SavedView, error) {
	if id == "" {
		return SavedView{}, nil
	}
	scope, err := recordAuthorizationContext(access.tx, access.actor, access.projectID, "project_view.read")
	if err != nil {
		return SavedView{}, err
	}
	view, err := findView(ctx, scope.Transaction(), access.actor, scope.ProjectID(), id, access.admin)
	if errors.Is(err, sql.ErrNoRows) {
		return SavedView{}, missing("view_not_found", "视图不存在或无法访问")
	}
	if err != nil {
		return SavedView{}, err
	}
	return view, requireProjectViewQueryAudience(view, access.admin)
}

func normalizeRecordQuerySearch(value string) (string, bool) {
	search := strings.TrimSpace(value)
	return search, utf8.ValidString(search) && utf8.RuneCountInString(search) <= 200 && !strings.ContainsRune(search, 0)
}

func normalizeRecordQuery(input *RecordQueryInput) error {
	search, ok := normalizeRecordQuerySearch(input.Search)
	if !ok {
		return invalid("invalid_record_query", "搜索词最多 200 字")
	}
	input.Search = search
	if input.DisplayCode != "" {
		if _, _, ok := parseRecordDisplayCode(input.DisplayCode); !ok {
			return invalid("invalid_record_query", "展示编号须为大写前缀加正整数，例如 REQ-1042")
		}
	}
	for _, id := range []string{input.ViewID, input.AssigneeID, input.BusinessLineID} {
		if id != "" && !configIdentifier.MatchString(id) {
			return invalid("invalid_record_query", "查询标识无效")
		}
	}
	var err error
	input.TypeIDs, err = normalizeRecordQueryIDs(input.TypeIDs, 80)
	if err != nil {
		return err
	}
	input.StatusIDs, err = normalizeRecordQueryIDs(input.StatusIDs, 80)
	if err != nil {
		return err
	}
	input.BusinessLineFilter, err = normalizeBusinessLineFilter(input.BusinessLineFilter)
	if err != nil {
		return err
	}
	if input.FieldIDs != nil {
		fields, err := normalizeRecordQueryIDs(*input.FieldIDs, 84)
		if err != nil {
			return err
		}
		if fields == nil {
			fields = []string{}
		}
		input.FieldIDs = &fields
	}
	if input.FormulaSort != nil && input.Sort != "" {
		return invalid("invalid_record_query", "公式排序和常规排序须单独使用")
	}
	if err := normalizeRecordFormulaSort(input.FormulaSort); err != nil {
		return err
	}
	switch input.Sort {
	case "":
		if input.ViewID == "" && input.FormulaSort == nil {
			input.Sort = recordQueryCreatedDesc
		}
	case recordQueryCreatedDesc, recordQueryCreatedAsc, recordQueryTitleAsc, recordQueryTitleDesc:
	default:
		return invalid("invalid_record_query", "查询排序无效")
	}
	if input.Limit == 0 {
		input.Limit = 50
	}
	if input.Limit < 1 || input.Limit > 100 {
		return invalid("invalid_record_query", "每页须查询 1 至 100 条工作项")
	}
	input.Filter, err = normalizeRecordQueryFilter(input.Filter)
	return err
}

func normalizeRecordFormulaSort(sort *RecordFormulaSort) error {
	if sort != nil && (!configIdentifier.MatchString(sort.FieldID) || (sort.Direction != "asc" && sort.Direction != "desc")) {
		return invalid("invalid_record_query", "公式排序须指定有效字段和方向")
	}
	return nil
}

func normalizeRecordQueryIDs(input []string, maxItems int) ([]string, error) {
	if len(input) > maxItems {
		return nil, invalid("invalid_record_query", "查询的类型、状态或字段数量超出限制")
	}
	if len(input) == 0 {
		return nil, nil
	}
	for _, id := range input {
		if !configIdentifier.MatchString(id) {
			return nil, invalid("invalid_record_query", "查询标识无效")
		}
	}
	ids := slices.Clone(input)
	slices.Sort(ids)
	return slices.Compact(ids), nil
}
