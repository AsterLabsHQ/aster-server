package workitem

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	maxRecordAttachments = workitemmodel.MaxRecordAttachments
	maxCompoundChildren  = 16
	maxCompoundFieldRows = 50
)

func readOnlyFormula() error {
	return invalid("formula_field_read_only", "公式字段由系统计算，不能写入、设为必填或设置默认值和写权限")
}

func invalidAttachmentReference() error {
	return workitemmodel.InvalidAttachmentReference()
}

func isMemberField(kind string) bool { return kind == "member" || kind == "multi_member" }

func normalizeSchedule(schedule *Schedule) (*Schedule, error) {
	if schedule == nil || (schedule.StartDate == "" && schedule.DueDate == "" && schedule.EstimateMinutes == nil) {
		return nil, nil
	}
	if !validOptionalScheduleDate(schedule.StartDate) || !validOptionalScheduleDate(schedule.DueDate) {
		return nil, invalid("invalid_schedule_date", "排期日期须为有效的 YYYY-MM-DD 日期")
	}
	if schedule.StartDate != "" && schedule.DueDate != "" && schedule.StartDate > schedule.DueDate {
		return nil, invalid("invalid_schedule_range", "截止日期不能早于开始日期")
	}
	if schedule.EstimateMinutes != nil && (*schedule.EstimateMinutes < 0 || *schedule.EstimateMinutes > 525600) {
		return nil, invalid("invalid_estimate_minutes", "预计工时须为 0 至 525600 分钟")
	}
	return schedule, nil
}

func validOptionalScheduleDate(value string) bool {
	return validate.ValidScheduleDate(value)
}

func scheduleColumns(schedule *Schedule) (string, string, *int) {
	if schedule == nil {
		return "", "", nil
	}
	return schedule.StartDate, schedule.DueDate, schedule.EstimateMinutes
}

func schedulesEqual(a, b *Schedule) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.StartDate != b.StartDate || a.DueDate != b.DueDate {
		return false
	}
	if a.EstimateMinutes == nil || b.EstimateMinutes == nil {
		return a.EstimateMinutes == b.EstimateMinutes
	}
	return *a.EstimateMinutes == *b.EstimateMinutes
}

func parseAttachmentFieldIDs(raw json.RawMessage) ([]string, error) {
	return workitemmodel.ParseAttachmentFieldIDs(raw)
}

func parseCompoundFieldRows(value json.RawMessage) ([]map[string]json.RawMessage, error) {
	invalidRows := invalid("invalid_field_value", "复合字段须为最多 50 个非空对象的数组，每行子字段标识不能重复")
	var rows []json.RawMessage
	if !workitembiz.ValidFieldJSON(value) || json.Unmarshal(value, &rows) != nil || rows == nil || len(rows) > maxCompoundFieldRows {
		return nil, invalidRows
	}
	result := make([]map[string]json.RawMessage, len(rows))
	for i, row := range rows {
		decoder := json.NewDecoder(bytes.NewReader(row))
		if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
			return nil, invalidRows
		}
		cells := make(map[string]json.RawMessage)
		for decoder.More() {
			key, err := decoder.Token()
			id, ok := key.(string)
			if err != nil || !ok || cells[id] != nil || len(cells) == maxCompoundChildren {
				return nil, invalidRows
			}
			var cell json.RawMessage
			if err := decoder.Decode(&cell); err != nil || recordValueCleared(cell) {
				return nil, invalid("invalid_field_value", "复合字段单元格不能为空值，可省略可选子字段")
			}
			cells[id] = cell
		}
		if len(cells) == 0 {
			return nil, invalidRows
		}
		result[i] = cells
	}
	return result, nil
}

func validateCompoundFieldValue(field configmodel.Field, value json.RawMessage) error {
	rows, err := parseCompoundFieldRows(value)
	if err != nil {
		return err
	}
	if field.Required && len(rows) == 0 {
		return invalid("required_field", "复合必填字段至少需要一行")
	}
	for _, row := range rows {
		known := 0
		for _, child := range field.Children {
			cell, provided := row[child.ID]
			if !provided {
				if child.Required {
					return invalid("required_field", "复合字段的每一行均须填写全部必填子字段")
				}
				continue
			}
			known++
			if err := validateSnapshotFieldValue(child.AsField(), cell); err != nil {
				return err
			}
		}
		if known != len(row) {
			return invalid("invalid_field_value", "复合字段包含未定义的子字段")
		}
	}
	return nil
}

func validateFieldValue(field configmodel.Field, raw json.RawMessage) (string, error) {
	if field.Kind == formulaFieldKind {
		return "", readOnlyFormula()
	}
	if field.Kind == compoundFieldKind {
		return "", validateCompoundFieldValue(field, raw)
	}
	if field.Kind == attachmentFieldKind {
		if !workitembiz.ValidFieldJSON(raw) {
			return "", invalid("invalid_field_value", "附件字段需要有效的附件标识数组")
		}
		ids, err := parseAttachmentFieldIDs(raw)
		if err == nil && field.Required && len(ids) == 0 {
			err = invalid("required_field", "请填写所有必填字段")
		}
		return "", err
	}
	if field.Kind == "tags" {
		tags, err := parseTagList(raw)
		if err == nil && field.Required && len(tags) == 0 {
			err = invalid("required_field", "请填写所有必填字段")
		}
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if !workitembiz.ValidFieldJSON(raw) || decoder.Decode(&value) != nil {
		return "", invalid("invalid_field_value", "字段值不是有效的 JSON")
	}
	str, isString := value.(string)
	switch field.Kind {
	case "text":
		if !isString || strings.ContainsRune(str, 0) {
			return "", invalid("invalid_field_value", "文本字段需要文本值")
		}
		if field.Required && strings.TrimSpace(str) == "" {
			return "", invalid("required_field", "请填写所有必填字段")
		}
	case "rich_text":
		if !isString || len(str) > maxRichTextBytes || strings.ContainsFunc(str, func(r rune) bool {
			return unicode.IsControl(r) && r != '\r' && r != '\n' && r != '\t'
		}) {
			return "", invalid("invalid_field_value", "Markdown 源文本最多 32768 字节，仅允许换行、回车和制表控制字符")
		}
		if field.Required && strings.TrimSpace(str) == "" {
			return "", invalid("required_field", "请填写所有必填字段")
		}
	case "number", "percentage":
		number, ok := value.(json.Number)
		if !ok {
			return "", invalid("invalid_field_value", "数字字段需要数字")
		}
		if !validate.ValidFieldDecimal(number, field.Kind == "percentage") {
			if field.Kind == "percentage" {
				return "", invalid("invalid_field_value", "百分比须为 0 至 100 的有效数字")
			}
			return "", invalid("invalid_field_value", "数字超出支持范围")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return "", invalid("invalid_field_value", "开关字段需要布尔值")
		}
	case "select":
		if !isString || strings.ContainsRune(str, 0) {
			return "", invalid("invalid_field_value", "选择字段需要选项标识")
		}
		return str, nil
	case "member":
		if !isString || !workitembiz.ConfigIdentifier.MatchString(str) {
			return "", invalid("invalid_field_value", "成员字段需要有效的成员标识")
		}
	case "multi_select", "multi_member":
		ids, err := parseFieldIDList(raw)
		if err != nil {
			return "", err
		}
		if field.Required && len(ids) == 0 {
			return "", invalid("required_field", "请填写所有必填字段")
		}
	case "date":
		if !isString || str == "" || !validOptionalScheduleDate(str) {
			return "", invalid("invalid_field_value", "日期字段需要有效的 YYYY-MM-DD 日期")
		}
	case "date_range":
		if _, err := parseFieldDateRange(raw); err != nil {
			return "", err
		}
	case "url":
		if !isString || !validate.ValidFieldURL(str) {
			return "", invalid("invalid_field_value", "链接字段需要有效的 HTTP 或 HTTPS 绝对链接")
		}
	default:
		return "", invalid("invalid_field_kind", "字段类型无效")
	}
	return "", nil
}

func validateSnapshotFieldValue(field configmodel.Field, value json.RawMessage) error {
	if _, err := validateFieldValue(field, value); err != nil {
		return err
	}
	for _, id := range choiceFieldOptions(field, value) {
		if !slices.ContainsFunc(field.Options, func(option configmodel.Option) bool { return option.ID == id }) {
			return invalid("invalid_field_option", "字段选项无效")
		}
	}
	return nil
}

func unknownRecordField() error {
	return invalid("unknown_field", "字段不属于当前工作项类型")
}

func validateRecordFieldValue(field configmodel.Field, value json.RawMessage) error {
	if field.Kind == formulaFieldKind {
		return readOnlyFormula()
	}
	if recordValueCleared(value) {
		if field.Required {
			return invalid("required_field", "请填写所有必填字段")
		}
		return nil
	}
	return validateSnapshotFieldValue(field, value)
}

func validateRecordFieldValueChange(field configmodel.Field, previous, next json.RawMessage) error {
	return workitemmodel.ValidateRecordFieldValueChange(field, previous, next)
}

func memberFieldValues(field configmodel.Field, value json.RawMessage) []string {
	return fieldReferenceValues(field, value, "member", "multi_member")
}

func fieldReferenceValues(field configmodel.Field, value json.RawMessage, single, multiple string) []string {
	if recordValueCleared(value) {
		return nil
	}
	switch field.Kind {
	case single:
		var id string
		if json.Unmarshal(value, &id) == nil {
			return []string{id}
		}
	case multiple:
		var ids []string
		if json.Unmarshal(value, &ids) == nil {
			return ids
		}
	}
	return nil
}

type compoundMemberReference struct {
	childID  string
	memberID string
}

func compoundFieldMemberCounts(field configmodel.Field, value json.RawMessage) map[compoundMemberReference]int {
	if !slices.ContainsFunc(field.Children, func(child configmodel.CompoundFieldChild) bool { return isMemberField(child.Kind) }) {
		return nil
	}
	rows, err := parseCompoundFieldRows(value)
	if err != nil {
		return nil
	}
	var members map[compoundMemberReference]int
	for _, row := range rows {
		for _, child := range field.Children {
			for _, id := range memberFieldValues(child.AsField(), row[child.ID]) {
				if members == nil {
					members = make(map[compoundMemberReference]int)
				}
				members[compoundMemberReference{childID: child.ID, memberID: id}]++
			}
		}
	}
	return members
}

func collectNewFieldMembers(target map[string]struct{}, field configmodel.Field, before, after json.RawMessage) {
	if field.Kind == compoundFieldKind {
		previous := compoundFieldMemberCounts(field, before)
		for reference, count := range compoundFieldMemberCounts(field, after) {
			if count > previous[reference] {
				target[reference.memberID] = struct{}{}
			}
		}
		return
	}
	newMembers := memberFieldValues(field, after)
	if len(newMembers) == 0 {
		return
	}
	previousMembers := make(map[string]bool)
	for _, id := range memberFieldValues(field, before) {
		previousMembers[id] = true
	}
	for _, id := range newMembers {
		if !previousMembers[id] {
			target[id] = struct{}{}
		}
	}
}

func validateNewFieldMembers(ctx context.Context, tx *sql.Tx, tenantID, projectID string, members map[string]struct{}) error {
	if len(members) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members pm
		JOIN tenant_members member ON (member.tenant_id, member.id) = (pm.tenant_id, pm.member_id)
		WHERE (pm.tenant_id, pm.project_id) = ($1, $2) AND pm.member_id = ANY($3::text[])
		AND member.disabled_at IS NULL`, tenantID, projectID, slices.Collect(maps.Keys(members))).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(members) {
		return invalid("invalid_member_reference", "人员字段新引用的人员必须是当前项目的有效成员")
	}
	return nil
}

func validateAssignees(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) error {
	if len(memberIDs) == 0 {
		return nil
	}
	var missing bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM unnest($3::text[]) AS wanted(id)
		WHERE NOT EXISTS (SELECT 1 FROM project_members pm
			JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
			WHERE (pm.tenant_id, pm.project_id, pm.member_id) = ($1, $2, wanted.id) AND m.disabled_at IS NULL))`,
		tenantID, projectID, memberIDs).Scan(&missing)
	if err == nil && missing {
		return invalid("invalid_assignee", "执行人员必须是当前项目的成员")
	}
	return err
}

func recordDefaults(values map[string]json.RawMessage, config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) (map[string]json.RawMessage, error) {
	return workitemmodel.RecordDefaults(values, config, kind)
}

func applyRecordValue(values map[string]json.RawMessage, id string, value json.RawMessage) {
	if recordValueCleared(value) {
		delete(values, id)
	} else {
		values[id] = value
	}
}

func recordFormHasRequiredValue(field configmodel.Field, value json.RawMessage) bool {
	field.Required = true
	return len(value) > 0 && validateRecordFieldValue(field, value) == nil
}

func validateCreateFormFields(config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType, values map[string]json.RawMessage) error {
	form := definitionRecordForm(config, kind.CreateFormID)
	if form == nil {
		return nil
	}
	fields := projectTypeFields(config, kind)
	var missing []string
	for _, field := range form.Fields {
		if workitemmodel.RecordFormFieldRequired(field, values) &&
			!recordFormHasRequiredValue(fields[field.FieldID], values[field.FieldID]) {
			missing = append(missing, field.FieldID)
		}
	}
	if len(missing) > 0 {
		return atFields(invalid("create_form_required_field", "请填写创建表单的必填字段"), missing...)
	}
	return nil
}

func validateCreateFormRoles(config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType, assignments map[string][]string, inactiveRoleIDs ...string) error {
	form := definitionRecordForm(config, kind.CreateFormID)
	if form != nil {
		for _, roleID := range form.RequiredRoleIDs {
			if !slices.Contains(inactiveRoleIDs, roleID) && len(assignments[roleID]) == 0 {
				return invalid("create_form_required_role", "请为创建表单的必填角色分配人员")
			}
		}
	}
	return nil
}

func projectPinnedCompoundValue(pinned, current configmodel.Field, value json.RawMessage) json.RawMessage {
	if pinned.Kind != compoundFieldKind || current.Kind != compoundFieldKind {
		return value
	}
	rows, err := parseCompoundFieldRows(value)
	if err != nil {
		return value
	}
	children := indexBy(pinned.Children, func(child configmodel.CompoundFieldChild) string { return child.ID })
	changed := false
	projectedRows := rows[:0]
	for _, row := range rows {
		for _, child := range current.Children {
			if cell, present := row[child.ID]; present && !pinnedCompoundCellFits(children[child.ID], child, cell) {
				delete(row, child.ID)
				changed = true
			}
		}
		if len(row) > 0 {
			projectedRows = append(projectedRows, row)
		}
	}
	if !changed {
		return value
	}
	projected, _ := json.Marshal(projectedRows)
	return projected
}

func pinnedCompoundWriteWouldReplaceCurrentData(pinned, current configmodel.Field, before, submitted json.RawMessage) bool {
	if pinned.Kind != compoundFieldKind || current.Kind != compoundFieldKind {
		return false
	}
	pinnedChildren := indexBy(pinned.Children, func(child configmodel.CompoundFieldChild) string { return child.ID })
	currentChildren := indexBy(current.Children, func(child configmodel.CompoundFieldChild) string { return child.ID })
	beforeRows, _ := parseCompoundFieldRows(before)
	for _, row := range beforeRows {
		for id, cell := range row {
			if !pinnedCompoundCellFits(pinnedChildren[id], currentChildren[id], cell) {
				return true
			}
		}
	}
	submittedRows, _ := parseCompoundFieldRows(submitted)
	for _, row := range submittedRows {
		for id := range row {
			if currentChildren[id].Kind != pinnedChildren[id].Kind {
				return true
			}
		}
	}
	return false
}

func pinnedCompoundCellFits(pinned, current configmodel.CompoundFieldChild, value json.RawMessage) bool {
	return pinned.Kind == current.Kind && pinned.Kind != "" && validateSnapshotFieldValue(pinned.AsField(), value) == nil
}

func checkUnavailableAttachmentSubmission(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitembiz.Record,
	currentFields map[string]configmodel.Field, input recordUpdate, form *configmodel.RecordTransitionForm,
) error {
	if form == nil {
		return nil
	}
	for _, field := range form.Fields {
		if field.Kind != attachmentFieldKind || currentFields[field.ID].Kind == attachmentFieldKind {
			continue
		}
		if _, supplied := input.TransitionValues[field.ID]; supplied {
			return invalidAttachmentReference()
		}
		if !field.Required {
			continue
		}
		if _, changed := input.Values[field.ID]; changed {
			return invalidAttachmentReference()
		}
		ids, err := parseAttachmentFieldIDs(record.Values[field.ID])
		if err != nil || len(ids) == 0 {
			return invalidAttachmentReference()
		}
		if input.edits != nil {
			for _, id := range ids {
				if input.edits.uploads[id] != record.ID+"\x00"+field.ID {
					return invalidAttachmentReference()
				}
			}
			continue
		}
		var claimed int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM record_file_bindings
			WHERE (tenant_id, project_id, record_id, field_id) = ($1, $2, $3, $4) AND file_id = ANY($5::uuid[])`,
			tenantID, projectID, record.ID, field.ID, ids).Scan(&claimed); err != nil {
			return err
		}
		if claimed != len(ids) {
			return invalidAttachmentReference()
		}
	}
	return nil
}

// A batch of updates shares immutable published definitions within one project transaction.
type recordProjectDefinitions map[int64]configmodel.ProjectDefinition

func (cache recordProjectDefinitions) load(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (configmodel.ProjectDefinition, error) {
	if definition, found := cache[revision]; found {
		return definition, nil
	}
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
	if err == nil && cache != nil {
		cache[revision] = definition
	}
	return definition, err
}

func prepareRecordValues(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64, memberID string,
	before workitembiz.Record, input recordUpdate, form *configmodel.RecordTransitionForm, removedLinks []workitembiz.Link, definitions recordProjectDefinitions,
) (map[string]json.RawMessage, []RecordHistoryChange, error) {
	if input.Values == nil && input.TransitionValues == nil && form == nil {
		return before.Values, nil, nil
	}
	values := maps.Clone(before.Values)
	members := make(map[string]struct{})
	var currentFields map[string]configmodel.Field
	var detail *configmodel.ProjectForm
	if input.Values != nil || form != nil {
		definition, err := definitions.load(ctx, tx, tenantID, projectID, revision)
		if err != nil {
			return nil, nil, err
		}
		kind, err := configuredProjectType(definition, before.TypeID)
		if err != nil {
			return nil, nil, err
		}
		currentFields = projectTypeFields(definition, kind)
		if len(input.Values) > 0 || hasDetailFieldConditions(definition, kind.ID) {
			var formID string
			if input.edits != nil {
				formID = workitemmodel.SelectedDetailFormID(kind, memberID, before.RoleAssignments, input.edits.routing[before.ID])
			} else {
				formID, err = readFullRecordDetailFormID(ctx, tx, tenantID, projectID, kind, memberID, before)
			}
			if err != nil {
				return nil, nil, err
			}
			detail = definitionRecordForm(definition, formID)
		}
	}
	if workitemmodel.HasRecordFormEditRules(detail) {
		merged := workitemmodel.RecordFormEditValues(currentFields, form, before.Values, input.Values, input.TransitionValues)
		if !input.generatedValues {
			if err := workitemmodel.ValidateRecordFormWrites(detail, before.Values, merged, input.Values); err != nil {
				return nil, nil, err
			}
			if err := workitemmodel.ValidateRecordFormWrites(detail, before.Values, merged, input.TransitionValues); err != nil {
				return nil, nil, err
			}
		}
		hidden := workitemmodel.HiddenRecordFormFields(detail, merged)
		for id := range hidden {
			field := currentFields[id]
			field.Required = false
			currentFields[id] = field
		}
		form = workitemmodel.VisibleTransitionRequirements(form, hidden)
	}
	if err := checkUnavailableAttachmentSubmission(ctx, tx, tenantID, projectID, before, currentFields, input, form); err != nil {
		return nil, nil, err
	}
	for _, id := range slices.Sorted(maps.Keys(input.Values)) {
		value := input.Values[id]
		if _, exists := input.TransitionValues[id]; exists {
			return nil, nil, invalid("duplicate_transition_field", "同一字段请仅在普通编辑或流转表单中提交一次")
		}
		if currentFields != nil {
			field, exists := currentFields[id]
			if !exists {
				return nil, nil, unknownRecordField()
			}
			if err := validateRecordFieldValueChange(field, before.Values[id], value); err != nil {
				return nil, nil, atFields(err, id)
			}
			collectNewFieldMembers(members, field, before.Values[id], value)
		} else if recordValueCleared(value) {
			if _, exists := before.Values[id]; !exists {
				field, err := recordFieldKind(ctx, tx, tenantID, projectID, before.TypeID, id)
				if err != nil {
					return nil, nil, err
				}
				if field.Kind == formulaFieldKind {
					return nil, nil, readOnlyFormula()
				}
			}
		}
		applyRecordValue(values, id, value)
	}
	submitted, err := applyRecordTransitionForm(values, currentFields, input.TransitionValues, form, members)
	if err != nil {
		return nil, nil, err
	}
	if input.activeMembers != nil {
		for id := range members {
			if !input.activeMembers[id] {
				return nil, nil, invalid("invalid_member_reference", "人员字段新引用的人员必须是当前项目的有效成员")
			}
		}
	} else if err := validateNewFieldMembers(ctx, tx, tenantID, projectID, members); err != nil {
		return nil, nil, err
	}
	if input.Values != nil && currentFields == nil {
		if err := validateFields(ctx, tx, tenantID, projectID, before.TypeID, values, before.Values); err != nil {
			return nil, nil, err
		}
	}
	if input.Values != nil && currentFields != nil {
		var missing []string
		for _, id := range slices.Sorted(maps.Keys(currentFields)) {
			if field := currentFields[id]; field.Required && (values[id] == nil || validateRecordFieldValue(field, values[id]) != nil) {
				missing = append(missing, id)
			}
		}
		if len(missing) > 0 {
			return nil, nil, atFields(invalid("required_field", "请填写所有必填字段"), missing...)
		}
	}
	if err := workitemmodel.ValidateDetailFormEdit(detail, currentFields, before.Values, values, input.Values, input.TransitionValues); err != nil {
		return nil, nil, err
	}
	if input.Values != nil || !maps.EqualFunc(before.Values, values, jsonValuesEqual) {
		if input.edits != nil {
			if err := input.edits.checkFilters(before.ID, values, removedLinks); err != nil {
				return nil, nil, err
			}
		} else if err := validateIncomingLinkFilters(ctx, tx, tenantID, projectID, before.ID, values, removedLinks); err != nil {
			return nil, nil, err
		}
	}
	return values, submitted, nil
}

func applyRecordTransitionForm(values map[string]json.RawMessage, currentFields map[string]configmodel.Field, input map[string]json.RawMessage,
	form *configmodel.RecordTransitionForm, members map[string]struct{},
) ([]RecordHistoryChange, error) {
	if form == nil {
		if len(input) != 0 {
			return nil, invalid("unexpected_transition_values", "当前流转未配置表单")
		}
		return nil, nil
	}
	fields := indexBy(form.Fields, func(field configmodel.Field) string { return field.ID })
	for id := range input {
		if _, exists := fields[id]; !exists {
			return nil, invalid("unknown_transition_field", "请选择该流转表单中的字段")
		}
	}
	var submissionOnly []RecordHistoryChange
	var missing []string
	for _, field := range form.Fields {
		current, bound := currentFields[field.ID]
		var previousMemberValue json.RawMessage
		if bound && current.Kind == field.Kind {
			previousMemberValue = projectPinnedCompoundValue(field, current, values[field.ID])
		}
		value, submitted := input[field.ID]
		if !submitted {
			if field.Required {
				value := projectPinnedCompoundValue(field, current, values[field.ID])
				if !recordFormHasRequiredValue(field, value) {
					missing = append(missing, field.ID)
					continue
				}
				collectNewFieldMembers(members, field, previousMemberValue, value)
			}
			continue
		}
		if err := validateRecordFieldValueChange(field, previousMemberValue, value); err != nil {
			return nil, atFields(err, field.ID)
		}
		if bound && current.Kind == field.Kind {
			if err := workitemmodel.ValidateFieldValueOptionAvailability(current, values[field.ID], value); err != nil {
				return nil, atFields(err, field.ID)
			}
		}
		collectNewFieldMembers(members, field, previousMemberValue, value)
		if bound && (current.Kind != field.Kind || validateRecordFieldValue(current, value) != nil ||
			pinnedCompoundWriteWouldReplaceCurrentData(field, current, values[field.ID], value)) {
			submissionOnly = append(submissionOnly, RecordHistoryChange{Field: "value", FieldID: field.ID, After: value})
			continue
		}
		applyRecordValue(values, field.ID, value)
	}
	if len(missing) > 0 {
		return nil, atFields(invalid("transition_required_field", "请填写流转表单的必填字段"), missing...)
	}
	return submissionOnly, nil
}

func validateIncomingLinkFilters(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	values map[string]json.RawMessage, removedLinks []workitembiz.Link,
) error {
	body, err := json.Marshal(values)
	if err != nil {
		return invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	removed, err := json.Marshal(removedLinks)
	if err != nil {
		return err
	}
	var hasConflict bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_links l JOIN relation_defs d
			ON (d.tenant_id, d.project_id, d.id) = (l.tenant_id, l.project_id, l.relation_id)
		WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.target_id = $3
			AND d.target_field_id IS NOT NULL
			AND ($4::jsonb ->> d.target_field_id) IS DISTINCT FROM d.target_option_id
			AND NOT EXISTS (SELECT 1 FROM jsonb_to_recordset(COALESCE(NULLIF($5::jsonb, 'null'::jsonb), '[]'::jsonb))
				AS removed("relationId" text, "sourceId" uuid, "targetId" uuid)
				WHERE (removed."relationId", removed."sourceId", removed."targetId") = (l.relation_id, l.source_id, l.target_id))
	)`, tenantID, projectID, recordID, string(body), string(removed)).Scan(&hasConflict)
	if err == nil && hasConflict {
		return conflict("relation_filter_conflict", "字段修改会使已有的关联失效，请先调整关联")
	}
	return err
}

func validateFields(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, values, previous map[string]json.RawMessage) error {
	var missingRequired bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM field_defs WHERE
		tenant_id = $1 AND project_id = $2 AND type_id = $3 AND required
		AND NOT (id = ANY($4::text[])))`, tenantID, projectID, typeID, slices.AppendSeq([]string{}, maps.Keys(values))).Scan(&missingRequired); err != nil {
		return err
	}
	if missingRequired {
		return invalid("required_field", "请填写所有必填字段")
	}
	members := make(map[string]struct{})
	for fieldID, raw := range values {
		field, err := recordFieldKind(ctx, tx, tenantID, projectID, typeID, fieldID)
		if err != nil {
			return err
		}
		if _, err := validateFieldValue(field, raw); err != nil {
			return err
		}
		if options := choiceFieldOptions(field, raw); len(options) > 0 {
			optRows, err := tx.QueryContext(ctx, `SELECT id, disabled, COALESCE(parent_id, '') FROM field_options
				WHERE (tenant_id, project_id, type_id, field_id) = ($1, $2, $3, $4)`,
				tenantID, projectID, typeID, fieldID)
			loadedOptions, err := scanRows(optRows, err, func(row scanner) (configmodel.Option, error) {
				var opt configmodel.Option
				err := row.Scan(&opt.ID, &opt.Disabled, &opt.ParentID)
				return opt, err
			})
			if err != nil {
				return err
			}
			field.Options = loadedOptions
			for _, id := range options {
				if !slices.ContainsFunc(field.Options, func(opt configmodel.Option) bool { return opt.ID == id }) {
					return invalid("invalid_field_option", "字段选项无效")
				}
			}
		}
		if err := workitemmodel.ValidateFieldValueOptionAvailability(field, previous[fieldID], raw); err != nil {
			return err
		}
		collectNewFieldMembers(members, field, previous[fieldID], raw)
	}
	return validateNewFieldMembers(ctx, tx, tenantID, projectID, members)
}

func recordFieldKind(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID, fieldID string) (configmodel.Field, error) {
	if strings.ContainsRune(fieldID, 0) {
		return configmodel.Field{}, invalid("invalid_field", "无效的字段标识")
	}
	field := configmodel.Field{ID: fieldID}
	var children []byte
	err := tx.QueryRowContext(ctx, `SELECT name, kind, required, compound_children, COALESCE(compound_layout, '') FROM field_defs
		WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3 AND id = $4`,
		tenantID, projectID, typeID, fieldID).Scan(&field.Name, &field.Kind, &field.Required, &children, &field.CompoundLayout)
	if errors.Is(err, sql.ErrNoRows) {
		return configmodel.Field{}, unknownRecordField()
	}
	if err == nil && field.Kind == compoundFieldKind {
		err = json.Unmarshal(children, &field.Children)
	}
	return field, err
}

func jsonValuesEqual(a, b json.RawMessage) bool {
	return validate.JSONValuesEqual(a, b)
}

func changedRecordFields(before, after map[string]json.RawMessage) []string {
	return validate.ChangedRecordFields(before, after)
}

func recordContentChanges(before, after workitembiz.Record, fieldIDs []string) []RecordHistoryChange {
	changes := make([]RecordHistoryChange, 0, len(fieldIDs)+1)
	if before.Title != after.Title {
		var previous json.RawMessage
		if before.ID != "" {
			previous, _ = json.Marshal(before.Title)
		}
		current, _ := json.Marshal(after.Title)
		changes = append(changes, RecordHistoryChange{Field: "title", Before: previous, After: current})
	}
	for _, id := range fieldIDs {
		changes = append(changes, RecordHistoryChange{Field: "value", FieldID: id, Before: before.Values[id], After: after.Values[id]})
	}
	return changes
}

func claimRecordAttachments(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, record workitembiz.Record, changedIDs []string) error {
	return updateRecordAttachmentClaims(ctx, tx, actor, projectID, record, changedIDs, false, nil)
}

func updateRecordAttachmentClaims(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, record workitembiz.Record,
	changedIDs []string, preview bool, batchClaims map[string]string,
) error {
	return recordAttachmentChanges(ctx, tx, actor, projectID, record, changedIDs, preview, batchClaims, nil)
}

func recordAttachmentChanges(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, record workitembiz.Record,
	changedIDs []string, preview bool, batchClaims map[string]string, edits *batchEdits,
) error {
	if len(changedIDs) == 0 {
		return nil
	}
	var fields []string
	var err error
	if edits != nil {
		for _, id := range changedIDs {
			if edits.fields[record.TypeID][id].Kind == attachmentFieldKind {
				fields = append(fields, id)
			}
		}
	} else {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM field_defs WHERE (tenant_id, project_id, type_id, kind) = ($1, $2, $3, $4)
		AND id = ANY($5::text[]) ORDER BY id`, actor.TenantID(), projectID, record.TypeID, attachmentFieldKind, changedIDs)
		fields, err = scanRows(rows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return err
		}
	}
	if len(fields) == 0 {
		return nil
	}
	if automationExecutionForActor(ctx, actor) != nil {
		return invalidAttachmentReference()
	}
	var rowClaims map[string]string
	if batchClaims != nil {
		rowClaims = make(map[string]string)
	}
	claims := make(map[string][]string, len(fields))
	for _, fieldID := range fields {
		var ids []string
		if raw := record.Values[fieldID]; raw != nil && !recordValueCleared(raw) {
			ids, err = parseAttachmentFieldIDs(raw)
			if err != nil {
				return err
			}
		}
		if rowClaims != nil {
			slot := record.ID + "\x00" + fieldID
			for _, id := range ids {
				if previous := batchClaims[id]; previous != "" && previous != slot {
					return invalidAttachmentReference()
				}
				if previous := rowClaims[id]; previous != "" && previous != slot {
					return invalidAttachmentReference()
				}
				rowClaims[id] = slot
			}
		}
		if preview {
			if len(ids) == 0 {
				continue
			}
			if edits != nil {
				for _, id := range ids {
					slot, ok := edits.uploads[id]
					if !ok || slot != "" && slot != record.ID+"\x00"+fieldID {
						return invalidAttachmentReference()
					}
				}
			} else if _, err := previewRecordAttachments(ctx, tx, actor, projectID, record.ID, fieldID, ids); err != nil {
				return err
			}
		} else {
			claims[fieldID] = ids
		}
	}
	if !preview {
		var bindings *recordAttachmentBindings
		if edits != nil {
			bindings = edits.bindings
		}
		if err := replaceRecordAttachments(ctx, tx, actor.TenantID(), projectID, record.ID, actor.MemberID(), actor.InstallationID(), claims, bindings); err != nil {
			return err
		}
	}
	maps.Copy(batchClaims, rowClaims)
	return nil
}

func checkPinnedAttachmentForms(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID, retiringFieldID, restoringRecordID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT flow.snapshot, r.status, blocked.forms,
		COALESCE((SELECT jsonb_agg(jsonb_build_object('nodeId', attempt.node_id, 'state', attempt.snapshot->'state',
			'selectedSuccessorIds', attempt.snapshot->'selectedSuccessorIds')) FROM record_node_attempts attempt
			WHERE (attempt.tenant_id, attempt.project_id, attempt.record_id) = (r.tenant_id, r.project_id, r.id)
			AND attempt.current_node_id IS NOT NULL AND flow.snapshot ? 'nodeFlow'), '[]'::jsonb)
	FROM records r JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
	JOIN LATERAL (
		SELECT jsonb_agg(DISTINCT form.id) AS forms
		FROM jsonb_each(COALESCE(flow.snapshot->'forms', '{}'::jsonb)) AS form(id, definition)
		CROSS JOIN LATERAL jsonb_array_elements(form.definition->'fields') AS field(definition)
		CROSS JOIN LATERAL (SELECT r.attributes->(field.definition->>'id') AS ids) prefill
		WHERE field.definition->>'kind' = $6 AND field.definition->'required' = 'true'::jsonb
		AND (CASE WHEN $4 <> '' THEN field.definition->>'id' = $4 ELSE NOT EXISTS (
			SELECT 1 FROM field_defs current_field WHERE (current_field.tenant_id, current_field.project_id, current_field.type_id, current_field.id)
				= (r.tenant_id, r.project_id, r.type_id, field.definition->>'id') AND current_field.kind = $6) END)
		AND NOT (CASE WHEN jsonb_typeof(prefill.ids) = 'array' THEN
			jsonb_array_length(prefill.ids) BETWEEN 1 AND $7
			AND jsonb_array_length(prefill.ids) = (SELECT count(*) FROM record_file_bindings a
				WHERE (a.tenant_id, a.project_id, a.record_id, a.field_id) = (r.tenant_id, r.project_id, r.id, field.definition->>'id')
				AND prefill.ids ? a.file_id::text)
			ELSE false END)
	) blocked ON blocked.forms IS NOT NULL
	WHERE (r.tenant_id, r.project_id, r.type_id) = ($1, $2, $3)
		AND (CASE WHEN $5::uuid IS NULL THEN r.archived_at IS NULL AND r.deleted_at IS NULL ELSE r.id = $5 END)`,
		tenantID, projectID, typeID, retiringFieldID,
		sql.NullString{String: restoringRecordID, Valid: restoringRecordID != ""}, attachmentFieldKind, maxRecordAttachments)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rawFlow, rawForms, rawAttempts []byte
		var status string
		if err := rows.Scan(&rawFlow, &status, &rawForms, &rawAttempts); err != nil {
			return err
		}
		var flow recordFlowSnapshot
		var forms []string
		var attempts []configmodel.RecordNodeAttempt
		if err := json.Unmarshal(rawFlow, &flow); err != nil {
			return err
		}
		if err := json.Unmarshal(rawForms, &forms); err != nil {
			return err
		}
		if err := json.Unmarshal(rawAttempts, &attempts); err != nil {
			return err
		}
		blocked := make(map[string]bool, len(forms))
		for _, form := range forms {
			blocked[form] = true
		}
		if pinnedAttachmentFormReachable(flow, status, recordNodeState{Attempts: attempts}, blocked) {
			return conflict("pinned_attachment_field_in_use", "工作项的固定流程仍需要当前附件字段。请保留字段或完成该流程后再修改配置或恢复工作项")
		}
	}
	return rows.Err()
}

func pinnedAttachmentFormReachable(flow recordFlowSnapshot, status string, state recordNodeState, blocked map[string]bool) bool {
	if flow.NodeFlow != nil {
		return pinnedNodeAttachmentFormReachable(*flow.NodeFlow, state, blocked)
	}
	seen := map[string]bool{status: true}
	queue := []string{status}
	for i := 0; i < len(queue); i++ {
		for _, transition := range flow.Transitions {
			if transition.From != queue[i] {
				continue
			}
			if blocked[transition.FormID] {
				return true
			}
			if !seen[transition.To] {
				seen[transition.To] = true
				queue = append(queue, transition.To)
			}
		}
	}
	return false
}

func pinnedNodeAttachmentFormReachable(flow configmodel.ProjectNodeFlow, state recordNodeState, blocked map[string]bool) bool {
	graph := compileRecordNodeGraph(flow)
	nodes := indexBy(flow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	retained := state.CurrentAttempts()
	for {
		possible := make(map[string]bool, len(nodes))
		returnTargets := make(map[string]bool)
		for _, nodeID := range graph.Ordered {
			index, started := retained[nodeID]
			if started && state.Attempts[index].State != nodeActive ||
				!started && !possible[nodeID] && graph.NextState(state, retained, nodeID) != nodeActive {
				continue
			}
			node := nodes[nodeID]
			if blocked[node.FormID] {
				return true
			}
			for _, edge := range graph.Outgoing[nodeID] {
				possible[edge.To] = true
			}
			for _, target := range node.ReturnToNodeIDs {
				targetIndex, exists := retained[target]
				if !exists || state.Attempts[targetIndex].State != nodeCompleted {
					continue
				}
				if started && state.CanReturn(retained, nodeID, target) ||
					!started && pinnedNodeCanReachFuture(graph, state, retained, target, nodeID) {
					returnTargets[target] = true
				}
			}
		}
		if len(returnTargets) == 0 {
			return false
		}
		for target := range returnTargets {
			for nodeID := range graph.ReturnPath(target) {
				delete(retained, nodeID)
			}
		}
	}
}

func pinnedNodeCanReachFuture(graph recordNodeGraph, state recordNodeState, current map[string]int, target, futureNode string) bool {
	seen := map[string]bool{target: true}
	queue := []string{target}
	appendNode := func(id string) {
		if !seen[id] {
			seen[id] = true
			queue = append(queue, id)
		}
	}
	for i := 0; i < len(queue); i++ {
		id := queue[i]
		if id == futureNode {
			return true
		}
		if index, exists := current[id]; exists {
			attempt := state.Attempts[index]
			if attempt.State == nodeCompleted {
				for _, successor := range attempt.SelectedSuccessorIDs {
					appendNode(successor)
				}
				continue
			}
			if attempt.State == nodeSkipped {
				continue
			}
		}
		for _, edge := range graph.Outgoing[id] {
			appendNode(edge.To)
		}
	}
	return false
}
