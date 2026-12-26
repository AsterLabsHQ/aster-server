package importexport

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

var importDecimalPattern = regexp.MustCompile(`^-?(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

type recordImportMemberDirectory struct {
	byID    map[string]bool
	byLogin map[string]string
}

func newRecordImportMemberDirectory() recordImportMemberDirectory {
	return recordImportMemberDirectory{
		byID:    make(map[string]bool),
		byLogin: make(map[string]string),
	}
}

func (d recordImportMemberDirectory) add(memberID, login string) {
	if memberID == "" {
		return
	}
	d.byID[memberID] = true
	if normalized := strings.ToLower(strings.TrimSpace(login)); normalized != "" {
		d.byLogin[normalized] = memberID
	}
}

// resolve matches only active project member IDs or case-insensitive login
// accounts. Display names are intentionally never matched.
func (d recordImportMemberDirectory) resolve(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if d.byID[trimmed] {
		return trimmed, true
	}
	if memberID, ok := d.byLogin[strings.ToLower(trimmed)]; ok {
		return memberID, true
	}
	return "", false
}

func (s *Service) loadRecordImportMemberDirectory(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (recordImportMemberDirectory, error) {
	rows, err := s.collaborators.LoadMemberDirectory(ctx, tx, tenantID, projectID)
	if err != nil {
		return recordImportMemberDirectory{}, err
	}
	dir := newRecordImportMemberDirectory()
	for _, member := range rows {
		dir.add(member.ID, member.Login)
	}
	return dir, nil
}

type parsedImportRelationLink struct {
	ColumnID       string
	Relation       Relation
	Direction      string
	TargetRecordID string
}

type parsedImportCrossSpaceLink struct {
	ColumnID       string
	RelationID     string
	PeerProjectID  string
	TargetRecordID string
}

type parsedImportRow struct {
	rowNumber       int
	input           CreateRecordInput
	updateInput     UpdateRecordInput
	parentRecordID  string
	parentRowRef    int
	relations       []parsedImportRelationLink
	crossSpaceLinks []parsedImportCrossSpaceLink
	errors          []importexportbiz.RecordImportRowError
	erroredColumns  map[string]bool
}

func (p *parsedImportRow) addError(column, code, message string) {
	p.errors = append(p.errors, importexportbiz.RecordImportRowError{
		RowNumber: p.rowNumber,
		Column:    column,
		Code:      code,
		Message:   message,
	})
	if column != "" {
		p.erroredColumns[column] = true
	}
}

func (p *parsedImportRow) addErr(column string, err error) {
	code, message := importErrorDetails(err)
	p.addError(column, code, message)
}

func importErrorDetails(err error) (string, string) {
	var domain *errs.Error
	if errors.As(err, &domain) {
		return domain.Code, domain.Message
	}
	return "invalid_import_row", err.Error()
}

func splitImportMultiValues(raw string) ([]string, error) {
	parts := strings.Split(raw, "|")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			return nil, invalid("invalid_field_value", "多值字段包含空项，请检查 | 分隔符")
		}
		result = append(result, trimmed)
	}
	return result, nil
}

func parseImportRange(raw string) (string, string, bool) {
	sep := "~"
	if !strings.Contains(raw, "~") {
		if !strings.Contains(raw, "～") {
			return "", "", false
		}
		sep = "～"
	}
	left, right, ok := strings.Cut(raw, sep)
	if !ok || strings.Contains(right, "~") || strings.Contains(right, "～") {
		return "", "", false
	}
	return strings.TrimSpace(left), strings.TrimSpace(right), true
}

func parseImportSchedule(rules CellRules, raw string, date1904 bool) (*Schedule, error) {
	left, right, ok := parseImportRange(raw)
	if !ok || (left == "" && right == "") {
		return nil, invalid("invalid_schedule", "排期格式应为「开始日期 ~ 结束日期」（可只填开始或结束日期）")
	}
	var schedule Schedule
	var err error
	if left != "" {
		schedule.StartDate, err = parseImportDate(left, date1904)
		if err != nil {
			return nil, invalid("invalid_schedule_date", "排期开始日期格式无效")
		}
	}
	if right != "" {
		schedule.DueDate, err = parseImportDate(right, date1904)
		if err != nil {
			return nil, invalid("invalid_schedule_date", "排期结束日期格式无效")
		}
	}
	return rules.NormalizeSchedule(&schedule)
}

func validateImportFieldValue(field Field, encoded json.RawMessage, forUpdate bool) error {
	if forUpdate && field.ValidateUpdateValue != nil {
		return field.ValidateUpdateValue(encoded)
	}
	return field.ValidateValue(encoded)
}

func parseImportDateRange(field Field, raw string, date1904, forUpdate bool) (json.RawMessage, error) {
	left, right, ok := parseImportRange(raw)
	if !ok || (left == "" && right == "") || (!forUpdate && (left == "" || right == "")) {
		return nil, invalid("invalid_field_value", "日期范围格式应为「开始日期 ~ 结束日期」")
	}
	var startDate, endDate string
	var err error
	if left != "" {
		startDate, err = parseImportDate(left, date1904)
		if err != nil {
			return nil, invalid("invalid_field_value", "日期范围的开始日期格式无效")
		}
	}
	if right != "" {
		endDate, err = parseImportDate(right, date1904)
		if err != nil {
			return nil, invalid("invalid_field_value", "日期范围的结束日期格式无效")
		}
	}
	encoded, err := json.Marshal(struct {
		StartDate string `json:"startDate"`
		EndDate   string `json:"endDate"`
	}{StartDate: startDate, EndDate: endDate})
	if err != nil {
		return nil, err
	}
	if startDate != "" && endDate != "" {
		if err := field.ValidateValue(encoded); err != nil {
			return nil, err
		}
	}
	return encoded, nil
}

func canonicalizeImportDecimal(trimmed string) (string, bool) {
	if !importDecimalPattern.MatchString(trimmed) {
		return "", false
	}
	negative := strings.HasPrefix(trimmed, "-")
	body := strings.TrimPrefix(trimmed, "-")
	mantissa := body
	expPart := ""
	if idx := strings.IndexAny(body, "eE"); idx >= 0 {
		mantissa = body[:idx]
		expPart = body[idx:]
	}
	whole, frac, hasDot := strings.Cut(mantissa, ".")
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	var b strings.Builder
	if negative {
		b.WriteByte('-')
	}
	b.WriteString(whole)
	if hasDot {
		b.WriteByte('.')
		b.WriteString(frac)
	}
	b.WriteString(expPart)
	return b.String(), true
}

func parseImportDecimal(field Field, raw string) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(raw)
	if field.Kind == "percentage" && strings.HasSuffix(trimmed, "%") {
		trimmed = strings.TrimSpace(strings.TrimSuffix(trimmed, "%"))
	}
	canonical, ok := canonicalizeImportDecimal(trimmed)
	if !ok {
		if field.Kind == "percentage" {
			return nil, invalid("invalid_field_value", "百分比须为 0 至 100 的有效数字")
		}
		return nil, invalid("invalid_field_value", "数字字段需要有效的数字")
	}
	encoded := json.RawMessage(canonical)
	if err := field.ValidateValue(encoded); err != nil {
		return nil, err
	}
	return encoded, nil
}

func parseImportBoolean(raw string) (json.RawMessage, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "是", "1", "yes":
		return json.RawMessage("true"), nil
	case "false", "否", "0", "no":
		return json.RawMessage("false"), nil
	default:
		return nil, invalid("invalid_field_value", "布尔字段仅支持 是/否 或 true/false")
	}
}

func importOptionPaths(options []importexportbiz.Option) map[string]string {
	byID := make(map[string]importexportbiz.Option, len(options))
	hasParent := false
	for _, opt := range options {
		byID[opt.ID] = opt
		if opt.ParentID != "" {
			hasParent = true
		}
	}
	if !hasParent {
		return nil
	}
	paths := make(map[string]string)
	for _, opt := range options {
		if opt.ParentID == "" {
			continue
		}
		parts := []string{opt.Label}
		seen := map[string]bool{opt.ID: true}
		cur := opt
		for cur.ParentID != "" && len(parts) <= 5 {
			if seen[cur.ParentID] {
				break
			}
			parent, ok := byID[cur.ParentID]
			if !ok {
				break
			}
			seen[parent.ID] = true
			parts = append(parts, parent.Label)
			cur = parent
		}
		slices.Reverse(parts)
		paths[opt.ID] = strings.Join(parts, " / ")
	}
	return paths
}

func importOptionDisabled(options []importexportbiz.Option) map[string]bool {
	byID := make(map[string]importexportbiz.Option, len(options))
	hasDisabled := false
	for _, opt := range options {
		byID[opt.ID] = opt
		if opt.Disabled {
			hasDisabled = true
		}
	}
	if !hasDisabled {
		return nil
	}
	disabled := make(map[string]bool)
	for _, opt := range options {
		cur := opt
		for depth := 0; depth <= 6; depth++ {
			if cur.Disabled {
				disabled[opt.ID] = true
				break
			}
			if cur.ParentID == "" {
				break
			}
			parent, ok := byID[cur.ParentID]
			if !ok {
				break
			}
			cur = parent
		}
	}
	return disabled
}

func resolveImportOption(options []importexportbiz.Option, raw string) (string, error) {
	token := strings.TrimSpace(raw)
	for _, opt := range options {
		if opt.ID == token {
			return opt.ID, nil
		}
	}
	paths := importOptionPaths(options)
	var matched []string
	for _, opt := range options {
		if opt.Label == token || (paths[opt.ID] != "" && paths[opt.ID] == token) {
			matched = append(matched, opt.ID)
		}
	}
	switch len(matched) {
	case 1:
		return matched[0], nil
	case 0:
		return "", invalid("invalid_field_option", "找不到字段选项「"+token+"」")
	default:
		return "", invalid("ambiguous_field_option", "字段选项名称「"+token+"」存在重名，请改用完整路径或选项 ID")
	}
}

func parseImportParentCell(raw string) (string, int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", 0, nil
	}
	if strings.HasPrefix(trimmed, "#") {
		numStr := trimmed[1:]
		if numStr == "" {
			return "", 0, invalid("invalid_parent_reference", "父工作项行号引用格式无效，请使用 #行号（如 #3）")
		}
		for i := 0; i < len(numStr); i++ {
			if numStr[i] < '0' || numStr[i] > '9' {
				return "", 0, invalid("invalid_parent_reference", "父工作项行号引用格式无效，请使用 #行号（如 #3）")
			}
		}
		n, err := strconv.Atoi(numStr)
		if err != nil || n <= 0 {
			return "", 0, invalid("invalid_parent_reference", "父工作项行号引用格式无效，请使用 #行号（如 #3）")
		}
		return "", n, nil
	}
	if !importexportbiz.ValidWorkItemID(trimmed) {
		return "", 0, invalid("invalid_parent_reference", "父工作项须填写有效的工作项 ID 或 #行号")
	}
	return trimmed, 0, nil
}

func parseImportFieldCell(field Field, members recordImportMemberDirectory, raw string, date1904, forUpdate bool) (json.RawMessage, error) {
	var encoded json.RawMessage
	var err error
	switch field.Kind {
	case "text", "rich_text":
		encoded, err = json.Marshal(raw)
		if err != nil {
			return nil, invalid("invalid_field_value", "文本字段值无效")
		}
	case "url":
		encoded, err = json.Marshal(strings.TrimSpace(raw))
		if err != nil {
			return nil, invalid("invalid_field_value", "链接字段值无效")
		}
	case "number", "percentage":
		return parseImportDecimal(field, raw)
	case "boolean":
		encoded, err = parseImportBoolean(raw)
		if err != nil {
			return nil, err
		}
	case "date":
		dateStr, err := parseImportDate(raw, date1904)
		if err != nil {
			return nil, err
		}
		encoded, err = json.Marshal(dateStr)
		if err != nil {
			return nil, err
		}
	case "date_range":
		return parseImportDateRange(field, raw, date1904, forUpdate)
	case "select":
		optID, err := resolveImportOption(field.Options, raw)
		if err != nil {
			return nil, err
		}
		encoded, err = json.Marshal(optID)
		if err != nil {
			return nil, err
		}
	case "multi_select":
		tokens, err := splitImportMultiValues(raw)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(tokens))
		seen := make(map[string]bool, len(tokens))
		for _, token := range tokens {
			optID, err := resolveImportOption(field.Options, token)
			if err != nil {
				return nil, err
			}
			if seen[optID] {
				return nil, invalid("duplicate_field_option", "多选字段包含重复选项「"+token+"」")
			}
			seen[optID] = true
			ids = append(ids, optID)
		}
		encoded, err = json.Marshal(ids)
		if err != nil {
			return nil, err
		}
	case "member":
		token := strings.TrimSpace(raw)
		memberID, ok := members.resolve(token)
		if !ok {
			return nil, invalid("invalid_member", "找不到有效的项目成员「"+token+"」，请使用成员 ID 或登录账号")
		}
		encoded, err = json.Marshal(memberID)
		if err != nil {
			return nil, err
		}
	case "multi_member":
		tokens, err := splitImportMultiValues(raw)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(tokens))
		seen := make(map[string]bool, len(tokens))
		for _, token := range tokens {
			memberID, ok := members.resolve(token)
			if !ok {
				return nil, invalid("invalid_member", "找不到有效的项目成员「"+token+"」，请使用成员 ID 或登录账号")
			}
			if seen[memberID] {
				return nil, invalid("duplicate_member", "多成员字段包含重复成员「"+token+"」")
			}
			seen[memberID] = true
			ids = append(ids, memberID)
		}
		encoded, err = json.Marshal(ids)
		if err != nil {
			return nil, err
		}
	case "tags":
		tokens, err := splitImportMultiValues(raw)
		if err != nil {
			return nil, err
		}
		encoded, err = json.Marshal(tokens)
		if err != nil {
			return nil, err
		}
	case "compound":
		encoded = json.RawMessage(strings.TrimSpace(raw))
	default:
		return nil, invalid("unsupported_field_kind", "该字段类型暂不支持导入")
	}
	if err := validateImportFieldValue(field, encoded, forUpdate); err != nil {
		return nil, err
	}
	return encoded, nil
}

func parseUpdateIdentifier(col importexportbiz.RecordImportColumn, rawCells []string) (UpdateRecordInput, *importexportbiz.RecordImportRowError) {
	var raw string
	if col.Index >= 0 && col.Index < len(rawCells) {
		raw = strings.TrimSpace(rawCells[col.Index])
	}
	if col.Target == importexportbiz.ImportColID {
		if raw == "" {
			return UpdateRecordInput{}, &importexportbiz.RecordImportRowError{Code: "missing_record_identifier", Message: "缺少工作项 ID"}
		}
		if !importexportbiz.ValidWorkItemID(raw) {
			return UpdateRecordInput{}, &importexportbiz.RecordImportRowError{Code: "invalid_record_identifier", Message: "工作项 ID 格式无效"}
		}
		return UpdateRecordInput{RecordID: raw}, nil
	}
	if raw == "" {
		return UpdateRecordInput{}, &importexportbiz.RecordImportRowError{Code: "missing_record_identifier", Message: "缺少展示编号"}
	}
	code := strings.ToUpper(raw)
	if _, _, ok := validate.ParseRecordDisplayCode(code); !ok {
		return UpdateRecordInput{}, &importexportbiz.RecordImportRowError{Code: "invalid_record_identifier", Message: "展示编号须为大写前缀加正整数，例如 REQ-1042"}
	}
	return UpdateRecordInput{DisplayCode: code}, nil
}

// Reuse the original value so a lossy export still passes through write authorization.
func (schema recordImportSchemaContext) keepExportedValue(input *UpdateRecordInput, target recordImportTarget, raw string) bool {
	current := schema.current
	if current == nil || current.TypeID != schema.typeID {
		return false
	}
	matches := func(exported string) bool {
		// The CSV reader normalizes CRLF even inside quoted cells.
		if schema.csv {
			exported = strings.ReplaceAll(exported, "\r\n", "\n")
		}
		return raw == exported
	}
	if target.Category == "field" {
		value := current.Values[target.ID]
		if !matches(workitemquery.ImportableFieldText(value, target.FieldKind, target.importablePaths, schema.csv)) {
			return false
		}
		input.Values[target.ID] = value
		return true
	}
	switch target.ID {
	case importexportbiz.ImportColTitle:
		if matches(workitemquery.ExportText(current.Title, schema.csv)) {
			input.Title = &current.Title
			return true
		}
	case importexportbiz.ImportColAssignees:
		if raw == workitemquery.ExportText(strings.Join(current.AssigneeIDs, "|"), schema.csv) {
			input.AssigneeIDs = slices.Clone(current.AssigneeIDs)
			return true
		}
	case importexportbiz.ImportColSchedule:
		if current.Schedule != nil && raw == workitemquery.ImportableScheduleText(current.Schedule.StartDate, current.Schedule.DueDate) {
			input.Schedule = current.Schedule
			return true
		}
	}
	return false
}

func parseImportRow(schema recordImportSchemaContext, columns []importexportbiz.RecordImportColumn, members recordImportMemberDirectory, rowNumber int, rawCells []string) parsedImportRow {
	parsed := parsedImportRow{rowNumber: rowNumber, erroredColumns: make(map[string]bool)}
	isUpdate := schema.isUpdate()
	values := make(map[string]json.RawMessage)
	if isUpdate {
		parsed.updateInput = UpdateRecordInput{TypeID: schema.typeID, Values: values}
	} else {
		parsed.input = CreateRecordInput{TypeID: schema.typeID, Values: values}
	}
	for _, col := range columns {
		if col.Ignored || col.Status != "matched" || col.Target == "" {
			continue
		}
		target, exists := schema.byID[col.Target]
		if !exists || !target.Writable {
			continue
		}
		if target.Category == "identifier" {
			identifier, issue := parseUpdateIdentifier(col, rawCells)
			if issue != nil {
				parsed.addError(target.ID, issue.Code, issue.Message)
			} else {
				parsed.updateInput.RecordID = identifier.RecordID
				parsed.updateInput.DisplayCode = identifier.DisplayCode
			}
			continue
		}
		var raw string
		if col.Index >= 0 && col.Index < len(rawCells) {
			raw = rawCells[col.Index]
		}
		if strings.TrimSpace(raw) == "" || (isUpdate && schema.keepExportedValue(&parsed.updateInput, target, raw)) {
			continue
		}
		switch target.Category {
		case "builtin":
			switch target.ID {
			case importexportbiz.ImportColTitle:
				title, err := schema.cellRules.NormalizeTitle(raw)
				if err != nil {
					parsed.addErr(importexportbiz.ImportColTitle, err)
				} else if isUpdate {
					parsed.updateInput.Title = &title
				} else {
					parsed.input.Title = title
				}
			case importexportbiz.ImportColParent:
				recordID, rowRef, err := parseImportParentCell(raw)
				if err != nil {
					parsed.addErr(importexportbiz.ImportColParent, err)
				} else {
					parsed.parentRecordID = recordID
					parsed.parentRowRef = rowRef
					if schema.kind.IsTask && recordID != "" {
						parsed.input.OwnerID = recordID
					}
				}
			case importexportbiz.ImportColAssignees:
				tokens, err := splitImportMultiValues(raw)
				if err != nil {
					parsed.addErr(importexportbiz.ImportColAssignees, err)
					continue
				}
				ids := make([]string, 0, len(tokens))
				var failed bool
				for _, token := range tokens {
					memberID, ok := members.resolve(token)
					if !ok {
						parsed.addError(importexportbiz.ImportColAssignees, "invalid_assignee", "找不到有效的项目成员「"+token+"」，请使用成员 ID 或登录账号")
						failed = true
						break
					}
					ids = append(ids, memberID)
				}
				if !failed {
					normalized, err := schema.cellRules.NormalizeAssignees(ids)
					if err != nil {
						parsed.addErr(importexportbiz.ImportColAssignees, err)
					} else if isUpdate {
						parsed.updateInput.AssigneeIDs = normalized
					} else {
						parsed.input.AssigneeIDs = normalized
					}
				}
			case importexportbiz.ImportColSchedule:
				schedule, err := parseImportSchedule(schema.cellRules, raw, schema.date1904)
				if err != nil {
					parsed.addErr(importexportbiz.ImportColSchedule, err)
				} else if isUpdate {
					parsed.updateInput.Schedule = schedule
				} else {
					parsed.input.Schedule = schedule
				}
			}
		case "field":
			if target.Field == nil {
				continue
			}
			encoded, err := parseImportFieldCell(*target.Field, members, raw, schema.date1904, isUpdate)
			if err != nil {
				parsed.addErr(target.ID, err)
			} else {
				values[target.ID] = encoded
			}
		case "relation":
			if target.Relation == nil {
				continue
			}
			tokens, err := splitImportMultiValues(raw)
			if err != nil {
				parsed.addErr(target.ID, err)
				continue
			}
			seen := make(map[string]bool, len(tokens))
			var colFailed bool
			for _, token := range tokens {
				if !importexportbiz.ValidWorkItemID(token) {
					parsed.addError(target.ID, "invalid_link", "关联工作项须填写有效的工作项 ID")
					colFailed = true
					break
				}
				if seen[token] {
					parsed.addError(target.ID, "duplicate_link", "同一关联列包含重复的工作项 ID")
					colFailed = true
					break
				}
				seen[token] = true
			}
			if colFailed {
				continue
			}
			for _, token := range tokens {
				parsed.relations = append(parsed.relations, parsedImportRelationLink{
					ColumnID:       target.ID,
					Relation:       *target.Relation,
					Direction:      target.RelationDirection,
					TargetRecordID: token,
				})
				parsed.input.InitialLinks = append(parsed.input.InitialLinks, CreateRecordInitialLink{
					RelationID: target.Relation.ID,
					Direction:  target.RelationDirection,
					RecordID:   token,
				})
			}
		case "cross_space_field":
			if target.CrossSpaceField == nil || target.CrossSpacePeerProjectID == "" || target.CrossSpaceRelationID == "" {
				continue
			}
			tokens, err := splitImportMultiValues(raw)
			if err != nil {
				parsed.addErr(target.ID, err)
				continue
			}
			seen := make(map[string]bool, len(tokens))
			var colFailed bool
			for _, token := range tokens {
				if !importexportbiz.ValidWorkItemID(token) {
					parsed.addError(target.ID, "invalid_cross_space_link", "跨空间关联字段须填写有效的工作项 ID")
					colFailed = true
					break
				}
				if seen[token] {
					parsed.addError(target.ID, "duplicate_cross_space_link", "跨空间关联字段包含重复的工作项 ID")
					colFailed = true
					break
				}
				seen[token] = true
			}
			if colFailed {
				continue
			}
			if parsed.input.CrossSpaceFieldValues == nil {
				parsed.input.CrossSpaceFieldValues = make(map[string][]CrossSpaceFieldValue)
			}
			for _, token := range tokens {
				parsed.crossSpaceLinks = append(parsed.crossSpaceLinks, parsedImportCrossSpaceLink{
					ColumnID:       target.ID,
					RelationID:     target.CrossSpaceRelationID,
					PeerProjectID:  target.CrossSpacePeerProjectID,
					TargetRecordID: token,
				})
				parsed.input.CrossSpaceFieldValues[target.CrossSpaceField.ID] = append(
					parsed.input.CrossSpaceFieldValues[target.CrossSpaceField.ID],
					CrossSpaceFieldValue{ProjectID: target.CrossSpacePeerProjectID, RecordID: token},
				)
			}
		}
	}
	return parsed
}

type recordImportParentGraphInput struct {
	RowNumbers           []int
	ParentRowRefs        map[int]int
	ExistingParentDepths map[int]int
	HasOwnErrors         map[int]bool
	AllowSelfRowParent   bool
	SelfParentSourceMax  *int
	MaxDepth             int
}

type recordImportParentGraphResult struct {
	Errors        map[int][]importexportbiz.RecordImportRowError
	ValidRowLinks map[int]int
}

func validateRecordImportParentGraph(input recordImportParentGraphInput) recordImportParentGraphResult {
	result := recordImportParentGraphResult{
		Errors:        make(map[int][]importexportbiz.RecordImportRowError),
		ValidRowLinks: make(map[int]int),
	}
	maxDepth := input.MaxDepth
	if maxDepth <= 0 {
		maxDepth = maxRecordHierarchyDepth
	}
	rowExists := make(map[int]bool, len(input.RowNumbers))
	for _, r := range input.RowNumbers {
		rowExists[r] = true
	}

	edge := make(map[int]int)
	badEdge := make(map[int]bool)
	addErr := func(rowNumber int, code, message string) {
		result.Errors[rowNumber] = append(result.Errors[rowNumber], importexportbiz.RecordImportRowError{
			RowNumber: rowNumber,
			Column:    importexportbiz.ImportColParent,
			Code:      code,
			Message:   message,
		})
	}

	for _, r := range input.RowNumbers {
		ref := input.ParentRowRefs[r]
		if ref == 0 {
			continue
		}
		if !input.AllowSelfRowParent {
			addErr(r, "invalid_hierarchy_parent_type", "当前工作项类型未配置同类型父子层级关系，无法通过 #行号 引用同文件行")
			badEdge[r] = true
			continue
		}
		if !rowExists[ref] {
			addErr(r, "invalid_parent_reference", fmt.Sprintf("父工作项引用的行号 #%d 不存在或为空行", ref))
			badEdge[r] = true
			continue
		}
		if ref == r {
			addErr(r, "record_hierarchy_cycle", "父子关系不能形成循环（不能引用自身）")
			badEdge[r] = true
			continue
		}
		edge[r] = ref
	}

	// 3-color DFS on the functional graph (out-degree <= 1).
	visitState := make(map[int]uint8, len(input.RowNumbers)) // 0=unvisited, 1=visiting, 2=done
	inCycle := make(map[int]bool)
	leadsToCycle := make(map[int]bool)
	depth := make(map[int]int, len(input.RowNumbers))

	for _, start := range input.RowNumbers {
		if visitState[start] != 0 {
			continue
		}
		var path []int
		pos := make(map[int]int)
		curr := start
		for curr != 0 && visitState[curr] == 0 {
			pos[curr] = len(path)
			path = append(path, curr)
			visitState[curr] = 1
			curr = edge[curr]
		}
		if curr != 0 && visitState[curr] == 1 {
			cycleStart := pos[curr]
			for i := cycleStart; i < len(path); i++ {
				node := path[i]
				inCycle[node] = true
				badEdge[node] = true
				addErr(node, "record_hierarchy_cycle", "父子关系不能形成循环")
				visitState[node] = 2
			}
			for i := cycleStart - 1; i >= 0; i-- {
				node := path[i]
				leadsToCycle[node] = true
				visitState[node] = 2
			}
			continue
		}
		for i := len(path) - 1; i >= 0; i-- {
			node := path[i]
			visitState[node] = 2
			parent := edge[node]
			if parent == 0 {
				depth[node] = input.ExistingParentDepths[node]
				continue
			}
			if inCycle[parent] || leadsToCycle[parent] {
				leadsToCycle[node] = true
				continue
			}
			depth[node] = depth[parent] + 1
		}
	}

	// Enforce optional SourceMax cardinality on self-type hierarchy relations.
	if input.SelfParentSourceMax != nil {
		childCounts := make(map[int]int)
		for _, r := range input.RowNumbers {
			parent := edge[r]
			if parent == 0 || inCycle[r] {
				continue
			}
			childCounts[parent]++
			if childCounts[parent] > *input.SelfParentSourceMax {
				addErr(r, "relation_limit", "此关系的关联数量已达到上限")
			}
		}
	}

	// Enforce max hierarchy depth on non-cyclic #rowNumber edges.
	for _, r := range input.RowNumbers {
		if edge[r] != 0 && !inCycle[r] && !leadsToCycle[r] && depth[r] > maxDepth {
			addErr(r, "record_hierarchy_too_deep", "父子关系最多支持 10 层父子链接")
		}
	}

	// Propagate parent errors to children in topological order (ascending depth).
	order := make([]int, 0, len(input.RowNumbers))
	for _, r := range input.RowNumbers {
		if !inCycle[r] {
			order = append(order, r)
		}
	}
	slices.SortFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(depth[a], depth[b]), cmp.Compare(a, b))
	})

	rowInvalid := make(map[int]bool, len(input.RowNumbers))
	for _, r := range input.RowNumbers {
		if input.HasOwnErrors[r] || len(result.Errors[r]) > 0 {
			rowInvalid[r] = true
		}
	}
	for _, r := range order {
		parent := edge[r]
		if parent == 0 {
			continue
		}
		if leadsToCycle[r] || rowInvalid[parent] {
			if len(result.Errors[r]) == 0 {
				addErr(r, "parent_row_has_errors", fmt.Sprintf("引用的父工作项行 #%d 存在错误，当前行无法创建", parent))
			}
			rowInvalid[r] = true
		}
	}

	for _, r := range input.RowNumbers {
		if parent := edge[r]; parent != 0 && !badEdge[r] && !inCycle[r] {
			result.ValidRowLinks[r] = parent
		}
	}
	return result
}
