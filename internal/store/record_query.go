package store

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/viewskit"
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

type RecordFormulaSort = viewskit.RecordFormulaSort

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
	input.Filter, err = configengine.NormalizeRecordQueryFilter(input.Filter)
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
