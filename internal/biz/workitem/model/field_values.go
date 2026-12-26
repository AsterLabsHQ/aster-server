package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	AttachmentFieldKind  = "attachment"
	CompoundFieldKind    = "compound"
	FormulaFieldKind     = "formula"
	MaxRecordAttachments = 20
	MaxCompoundChildren  = 16
	MaxCompoundFieldRows = 50
	MaxRichTextBytes     = 32 * 1024
)

var fieldConfigIdentifier = validate.ConfigIdentifierPattern

// Rejected fields stay private until the caller's read permissions are checked.
type FieldIssue struct{ IDs []string }

func (issue FieldIssue) Error() string { return "rejected field values" }

func WithFieldIssue(err error, ids ...string) error {
	domain, ok := errs.As(err)
	if !ok || len(ids) == 0 {
		return err
	}
	return domain.WithCause(FieldIssue{ids})
}

func readOnlyFormulaError() error {
	return errs.Invalid("formula_field_read_only", "计算字段为只读字段，由系统自动计算")
}

// InvalidAttachmentReference returns the standard 400 error for unclaimable attachments.
func InvalidAttachmentReference() error {
	return errs.Invalid("invalid_attachment_reference", "附件不可用于此工作项与字段，请重新上传或选择可用附件")
}

// IsMemberField reports whether kind holds member references.
func IsMemberField(kind string) bool { return kind == "member" || kind == "multi_member" }

// RecordValueCleared reports whether value is JSON null.
func RecordValueCleared(value json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(value), []byte("null"))
}

// ConfiguredProjectType looks up typeID in config.Types.
func ConfiguredProjectType(config configmodel.ProjectDefinition, typeID string) (configmodel.ProjectWorkItemType, error) {
	index := slices.IndexFunc(config.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == typeID })
	if index < 0 {
		return configmodel.ProjectWorkItemType{}, errs.Invalid("unknown_type", "请选择项目采用的工作项类型")
	}
	return config.Types[index], nil
}

// ProjectTypeFields resolves all bound fields of kind from config.
func ProjectTypeFields(config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) map[string]configmodel.Field {
	fields := make(map[string]configmodel.ProjectField, len(config.Fields))
	for _, field := range config.Fields {
		fields[field.ID] = field
	}
	result := make(map[string]configmodel.Field, len(kind.FieldBindings))
	for _, binding := range kind.FieldBindings {
		result[binding.FieldID] = binding.AsProjectField(fields[binding.FieldID])
	}
	return result
}

func SelectedDetailFormID(kind configmodel.ProjectWorkItemType, memberID string, assignments map[string][]string, businessLineKey string) string {
	for _, variant := range kind.DetailFormVariants {
		if variant.BusinessLineKey != "" && variant.BusinessLineKey != businessLineKey {
			continue
		}
		if len(variant.RoleIDs) == 0 {
			if variant.BusinessLineKey != "" {
				return variant.FormID
			}
			continue
		}
		if memberID != "" && slices.ContainsFunc(variant.RoleIDs, func(roleID string) bool { return slices.Contains(assignments[roleID], memberID) }) {
			return variant.FormID
		}
	}
	return kind.DetailFormID
}

func RecordFormFieldVisible(field configmodel.ProjectFormField, values map[string]json.RawMessage) bool {
	return field.VisibleWhen == nil || ProjectFormConditionMatches(field.VisibleWhen, values)
}

func RecordFormFieldWritable(field configmodel.ProjectFormField, values map[string]json.RawMessage) bool {
	return RecordFormFieldVisible(field, values) && !ProjectFormConditionMatches(field.ReadOnlyWhen, values)
}

func RecordFormFieldRequired(field configmodel.ProjectFormField, values map[string]json.RawMessage) bool {
	return RecordFormFieldVisible(field, values) && (field.Required || ProjectFormConditionMatches(field.RequiredWhen, values))
}

func HasRecordFormEditRules(form *configmodel.ProjectForm) bool {
	return form != nil && slices.ContainsFunc(form.Fields, func(field configmodel.ProjectFormField) bool {
		return field.VisibleWhen != nil || field.ReadOnlyWhen != nil
	})
}

func RecordCreateForm(config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) *configmodel.ProjectForm {
	if kind.CreateFormID != "" {
		for i := range config.Forms {
			if config.Forms[i].ID == kind.CreateFormID {
				return &config.Forms[i]
			}
		}
	}
	return nil
}

// A hidden field also suspends the type binding's required flag.
func HiddenRecordFormFields(form *configmodel.ProjectForm, values map[string]json.RawMessage) map[string]bool {
	var hidden map[string]bool
	if form != nil {
		for _, field := range form.Fields {
			if !RecordFormFieldVisible(field, values) {
				if hidden == nil {
					hidden = make(map[string]bool)
				}
				hidden[field.FieldID] = true
			}
		}
	}
	return hidden
}

// ValidateRecordFormFieldWrite checks one submitted cell against the merged row state.
func ValidateRecordFormFieldWrite(field configmodel.ProjectFormField, before, raw json.RawMessage, values map[string]json.RawMessage) error {
	if RecordFormFieldWritable(field, values) {
		return nil
	}
	if validate.JSONValuesEqual(before, raw) || (len(before) == 0 && RecordValueCleared(raw)) {
		return nil
	}
	if !RecordFormFieldVisible(field, values) {
		return WithFieldIssue(errs.Invalid("form_field_hidden", "当前表单条件下该字段已隐藏，不能修改"), field.FieldID)
	}
	return WithFieldIssue(errs.Invalid("form_field_read_only", "当前表单条件下该字段为只读，不能修改"), field.FieldID)
}

// Full-form clients can echo an unchanged value even when the edit hides it.
func ValidateRecordFormWrites(form *configmodel.ProjectForm, before, values, submitted map[string]json.RawMessage) error {
	if form == nil || len(submitted) == 0 {
		return nil
	}
	var hidden, readOnly []string
	for _, field := range form.Fields {
		id := field.FieldID
		raw, sent := submitted[id]
		if !sent || RecordFormFieldWritable(field, values) {
			continue
		}
		if validate.JSONValuesEqual(before[id], raw) || (len(before[id]) == 0 && RecordValueCleared(raw)) {
			continue
		}
		if !RecordFormFieldVisible(field, values) {
			hidden = append(hidden, id)
		} else {
			readOnly = append(readOnly, id)
		}
	}
	if len(hidden) > 0 {
		return WithFieldIssue(errs.Invalid("form_field_hidden", "当前表单条件下该字段已隐藏，不能修改"), hidden...)
	}
	if len(readOnly) > 0 {
		return WithFieldIssue(errs.Invalid("form_field_read_only", "当前表单条件下该字段为只读，不能修改"), readOnly...)
	}
	return nil
}

// A pinned submission incompatible with the live field goes only to history.
func RecordFormEditValues(fields map[string]configmodel.Field, pinned *configmodel.RecordTransitionForm, before, edits, transition map[string]json.RawMessage) map[string]json.RawMessage {
	values := make(map[string]json.RawMessage, len(before)+len(edits))
	maps.Copy(values, before)
	for id, raw := range edits {
		ApplyRecordValue(values, id, raw)
	}
	if pinned != nil {
		for _, field := range pinned.Fields {
			raw, sent := transition[field.ID]
			current := fields[field.ID]
			if sent && current.Kind == field.Kind && (field.Kind == "boolean" || field.Kind == "select") &&
				ValidateRecordFieldValue(current, raw) == nil {
				ApplyRecordValue(values, field.ID, raw)
			}
		}
	}
	return values
}

// Pinned forms can be shared by multiple records in a batch.
func VisibleTransitionRequirements(form *configmodel.RecordTransitionForm, hidden map[string]bool) *configmodel.RecordTransitionForm {
	if form == nil || len(hidden) == 0 {
		return form
	}
	result := *form
	result.Fields = slices.Clone(form.Fields)
	for i, field := range result.Fields {
		if hidden[field.ID] {
			result.Fields[i].Required = false
		}
	}
	return &result
}

// A visibility change can expose a required field even if its own value was omitted.
func ValidateDetailFormEdit(form *configmodel.ProjectForm, fields map[string]configmodel.Field, before, values, submitted, transition map[string]json.RawMessage) error {
	if form == nil || len(submitted)+len(transition) == 0 {
		return nil
	}
	changed := func(id string, includeTransition bool) bool {
		_, sent := submitted[id]
		_, pinned := transition[id]
		return (sent || (includeTransition && pinned)) && !validate.JSONValuesEqual(before[id], values[id])
	}
	var missing []string
	for _, field := range form.Fields {
		conditional := field.VisibleWhen != nil || field.ReadOnlyWhen != nil
		triggerChanged := field.RequiredWhen != nil && changed(field.RequiredWhen.FieldID, conditional)
		visibilityChanged := field.VisibleWhen != nil && changed(field.VisibleWhen.FieldID, true)
		if !changed(field.FieldID, conditional) && !triggerChanged && !visibilityChanged {
			continue
		}
		bound := fields[field.FieldID]
		field.Required = field.Required || (visibilityChanged && bound.Required)
		bound.Required = true
		if RecordFormFieldRequired(field, values) && !RecordFormHasRequiredValue(bound, values[field.FieldID]) {
			missing = append(missing, field.FieldID)
		}
	}
	if len(missing) > 0 {
		return WithFieldIssue(errs.Invalid("detail_form_required_field", "请保留或补齐详情表单的必填字段"), missing...)
	}
	return nil
}

// Generated values and binding defaults are the initial state of the create form.
func RecordCreationValues(values, initial map[string]json.RawMessage, config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) (map[string]json.RawMessage, error) {
	return recordDefaults(values, initial, config, kind, nil)
}

// RecordDefaults validates values against kind and fills missing binding defaults.
func RecordDefaults(values map[string]json.RawMessage, config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) (map[string]json.RawMessage, error) {
	return RecordDefaultsWithInputs(values, config, kind, nil)
}

// RecordDefaultsWithInputs validates values against kind, fills missing binding
// defaults, and exempts runtimeInputs from required checks.
func RecordDefaultsWithInputs(values map[string]json.RawMessage, config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType, runtimeInputs []string) (map[string]json.RawMessage, error) {
	return recordDefaults(values, values, config, kind, runtimeInputs)
}

func recordDefaults(values, initial map[string]json.RawMessage, config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType, runtimeInputs []string) (map[string]json.RawMessage, error) {
	fields := ProjectTypeFields(config, kind)
	result := make(map[string]json.RawMessage, len(values))
	for id, value := range values {
		ApplyRecordValue(result, id, value)
	}
	ApplyRecordBindingDefaults(result, values, kind)
	form := RecordCreateForm(config, kind)
	hidden := HiddenRecordFormFields(form, result)
	if len(values) > 0 && HasRecordFormEditRules(form) {
		if err := ValidateRecordFormWrites(form, copyValuesWithDefaults(initial, kind), result, values); err != nil {
			return nil, err
		}
	}
	for _, id := range slices.Sorted(maps.Keys(values)) {
		value := values[id]
		field, exists := fields[id]
		if !exists {
			return nil, errs.Invalid("unknown_field", "字段不属于当前工作项类型")
		}
		if hidden[id] {
			field.Required = false
		}
		if err := ValidateRecordFieldValueChange(field, nil, value); err != nil {
			return nil, WithFieldIssue(err, id)
		}
	}
	var missing []string
	for _, binding := range kind.FieldBindings {
		if binding.Required && !hidden[binding.FieldID] && result[binding.FieldID] == nil && !slices.Contains(runtimeInputs, binding.FieldID) {
			missing = append(missing, binding.FieldID)
		}
	}
	if len(missing) > 0 {
		return nil, WithFieldIssue(errs.Invalid("required_field", "请填写所有必填字段"), missing...)
	}
	return result, nil
}

// Neither mapped values nor explicit clears should be replaced by defaults.
func ApplyRecordBindingDefaults(result, supplied map[string]json.RawMessage, kind configmodel.ProjectWorkItemType) {
	for _, binding := range kind.FieldBindings {
		if _, provided := supplied[binding.FieldID]; provided {
			continue
		}
		if _, set := result[binding.FieldID]; !set && len(binding.DefaultValue) > 0 && !RecordValueCleared(binding.DefaultValue) {
			result[binding.FieldID] = binding.DefaultValue
		}
	}
}

// ValidateRecordFieldValue validates a single field value including null-clear semantics.
func ValidateRecordFieldValue(field configmodel.Field, value json.RawMessage) error {
	if field.Kind == FormulaFieldKind {
		return readOnlyFormulaError()
	}
	if RecordValueCleared(value) {
		if field.Required {
			return errs.Invalid("required_field", "请填写所有必填字段")
		}
		return nil
	}
	return ValidateSnapshotFieldValue(field, value)
}

// ValidateRecordFieldValueChange validates a write to field from previous to next,
// rejecting newly added disabled or parent options while allowing retained values.
func ValidateRecordFieldValueChange(field configmodel.Field, previous, next json.RawMessage) error {
	if err := ValidateRecordFieldValue(field, next); err != nil {
		return err
	}
	if RecordValueCleared(next) {
		return nil
	}
	return ValidateFieldValueOptionAvailability(field, previous, next)
}

func fieldDisplayName(field configmodel.Field) string {
	if field.Name != "" {
		return field.Name
	}
	return field.ID
}

func compoundChildDisplayName(field configmodel.Field, child configmodel.CompoundFieldChild) string {
	parentName := fieldDisplayName(field)
	childName := child.Name
	if childName == "" {
		childName = child.ID
	}
	return parentName + " / " + childName
}

type compoundOptionReference struct {
	childID  string
	optionID string
}

func compoundFieldOptionCounts(field configmodel.Field, value json.RawMessage) map[compoundOptionReference]int {
	if len(value) == 0 || RecordValueCleared(value) {
		return nil
	}
	rows, err := ParseCompoundFieldRows(value)
	if err != nil {
		return nil
	}
	var counts map[compoundOptionReference]int
	for _, row := range rows {
		for _, child := range field.Children {
			if child.Kind != "select" && child.Kind != "multi_select" {
				continue
			}
			for _, id := range ChoiceFieldOptions(child.AsField(), row[child.ID]) {
				if counts == nil {
					counts = make(map[compoundOptionReference]int)
				}
				counts[compoundOptionReference{childID: child.ID, optionID: id}]++
			}
		}
	}
	return counts
}

// ValidateFieldValueOptionAvailability rejects newly selected disabled options
// (including options under a disabled ancestor) and parent options with children.
// Values already held in previous remain valid when other fields or options change.
func ValidateFieldValueOptionAvailability(field configmodel.Field, previous, next json.RawMessage) error {
	if len(next) == 0 || RecordValueCleared(next) {
		return nil
	}
	switch field.Kind {
	case "select", "multi_select":
		disabled := configmodel.OptionEffectivelyDisabled(field.Options)
		parents := configmodel.OptionHasChildren(field.Options)
		if len(disabled) == 0 && len(parents) == 0 {
			return nil
		}
		nextIDs := ChoiceFieldOptions(field, next)
		if len(nextIDs) == 0 {
			return nil
		}
		var prevSet map[string]bool
		if prevIDs := ChoiceFieldOptions(field, previous); len(prevIDs) > 0 {
			prevSet = make(map[string]bool, len(prevIDs))
			for _, id := range prevIDs {
				prevSet[id] = true
			}
		}
		for _, id := range nextIDs {
			if prevSet[id] {
				continue
			}
			if disabled[id] {
				return errs.Invalid("field_option_disabled", "字段「"+fieldDisplayName(field)+"」所选选项已停用")
			}
			if parents[id] {
				return errs.Invalid("field_option_has_children", "字段「"+fieldDisplayName(field)+"」只能选择最末级选项")
			}
		}
		return nil
	case CompoundFieldKind:
		hasCheckedChild := slices.ContainsFunc(field.Children, func(child configmodel.CompoundFieldChild) bool {
			return (child.Kind == "select" || child.Kind == "multi_select") &&
				slices.ContainsFunc(child.Options, func(opt configmodel.Option) bool { return opt.Disabled || opt.ParentID != "" })
		})
		if !hasCheckedChild {
			return nil
		}
		nextRows, err := ParseCompoundFieldRows(next)
		if err != nil || len(nextRows) == 0 {
			return nil
		}
		prevCounts := compoundFieldOptionCounts(field, previous)
		nextCounts := compoundFieldOptionCounts(field, next)
		for _, child := range field.Children {
			if child.Kind != "select" && child.Kind != "multi_select" {
				continue
			}
			disabled := configmodel.OptionEffectivelyDisabled(child.Options)
			parents := configmodel.OptionHasChildren(child.Options)
			if len(disabled) == 0 && len(parents) == 0 {
				continue
			}
			childField := child.AsField()
			name := compoundChildDisplayName(field, child)
			for _, row := range nextRows {
				for _, optID := range ChoiceFieldOptions(childField, row[child.ID]) {
					ref := compoundOptionReference{childID: child.ID, optionID: optID}
					if nextCounts[ref] <= prevCounts[ref] {
						continue
					}
					if disabled[optID] {
						return errs.Invalid("field_option_disabled", "字段「"+name+"」所选选项已停用")
					}
					if parents[optID] {
						return errs.Invalid("field_option_has_children", "字段「"+name+"」只能选择最末级选项")
					}
				}
			}
		}
		return nil
	default:
		return nil
	}
}

// ApplyRecordValue sets or deletes id in values according to null-clear semantics.
func ApplyRecordValue(values map[string]json.RawMessage, id string, value json.RawMessage) {
	if RecordValueCleared(value) {
		delete(values, id)
	} else {
		values[id] = value
	}
}

// RecordTransitionBranchValues overlays submission-only values onto values for branch evaluation.
func RecordTransitionBranchValues(values map[string]json.RawMessage, submissionOnly []RecordHistoryChange) map[string]json.RawMessage {
	if len(submissionOnly) == 0 {
		return values
	}
	branchValues := maps.Clone(values)
	for _, change := range submissionOnly {
		ApplyRecordValue(branchValues, change.FieldID, change.After)
	}
	return branchValues
}

// ChangedRecordFields returns sorted field IDs whose semantic JSON values differ between before and after.
func ChangedRecordFields(before, after map[string]json.RawMessage) []string {
	return validate.ChangedRecordFields(before, after)
}

// RecordFormHasRequiredValue reports whether raw satisfies a required form field.
func RecordFormHasRequiredValue(field configmodel.Field, raw json.RawMessage) bool {
	return len(raw) > 0 && !RecordValueCleared(raw) && ValidateRecordFieldValue(field, raw) == nil
}

// ParseAttachmentFieldIDs parses and validates an attachment ID array.
func ParseAttachmentFieldIDs(raw json.RawMessage) ([]string, error) {
	ids, err := ParseFieldIDList(raw)
	if err != nil || len(ids) > MaxRecordAttachments {
		return nil, errs.Invalid("invalid_field_value", "附件字段须为最多 20 个不同附件标识组成的数组")
	}
	for _, id := range ids {
		if !platformid.IsValidUUIDv7(id) {
			return nil, InvalidAttachmentReference()
		}
	}
	return ids, nil
}

// ValidateFieldValue validates raw against field.Kind and returns the selected option for select fields.
func ValidateFieldValue(field configmodel.Field, raw json.RawMessage) (string, error) {
	if field.Kind == FormulaFieldKind {
		return "", readOnlyFormulaError()
	}
	if field.Kind == CompoundFieldKind {
		return "", ValidateCompoundFieldValue(field, raw)
	}
	if field.Kind == AttachmentFieldKind {
		if !ValidFieldJSON(raw) {
			return "", errs.Invalid("invalid_field_value", "附件字段需要有效的附件标识数组")
		}
		ids, err := ParseAttachmentFieldIDs(raw)
		if err == nil && field.Required && len(ids) == 0 {
			err = errs.Invalid("required_field", "请填写所有必填字段")
		}
		return "", err
	}
	if field.Kind == "tags" {
		tags, err := ParseTagList(raw)
		if err == nil && field.Required && len(tags) == 0 {
			err = errs.Invalid("required_field", "请填写所有必填字段")
		}
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if !ValidFieldJSON(raw) || decoder.Decode(&value) != nil {
		return "", errs.Invalid("invalid_field_value", "字段值不是有效的 JSON")
	}
	str, isString := value.(string)
	switch field.Kind {
	case "text":
		if !isString || strings.ContainsRune(str, 0) {
			return "", errs.Invalid("invalid_field_value", "文本字段需要文本值")
		}
		if field.Required && strings.TrimSpace(str) == "" {
			return "", errs.Invalid("required_field", "请填写所有必填字段")
		}
	case "rich_text":
		if !isString || len(str) > MaxRichTextBytes || strings.ContainsFunc(str, func(r rune) bool {
			return unicode.IsControl(r) && r != '\r' && r != '\n' && r != '\t'
		}) {
			return "", errs.Invalid("invalid_field_value", "Markdown 源文本最多 32768 字节，仅允许换行、回车和制表控制字符")
		}
		if field.Required && strings.TrimSpace(str) == "" {
			return "", errs.Invalid("required_field", "请填写所有必填字段")
		}
	case "number", "percentage":
		number, ok := value.(json.Number)
		if !ok {
			return "", errs.Invalid("invalid_field_value", "数字字段需要数字")
		}
		if !ValidFieldDecimal(number, field.Kind == "percentage") {
			if field.Kind == "percentage" {
				return "", errs.Invalid("invalid_field_value", "百分比须为 0 至 100 的有效数字")
			}
			return "", errs.Invalid("invalid_field_value", "数字超出支持范围")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return "", errs.Invalid("invalid_field_value", "开关字段需要布尔值")
		}
	case "select":
		if !isString || strings.ContainsRune(str, 0) {
			return "", errs.Invalid("invalid_field_value", "选择字段需要选项标识")
		}
		return str, nil
	case "member":
		if !isString || !validate.ConfigIdentifier(str) {
			return "", errs.Invalid("invalid_field_value", "成员字段需要有效的成员标识")
		}
	case "multi_select", "multi_member":
		ids, err := ParseFieldIDList(raw)
		if err != nil {
			return "", err
		}
		if field.Required && len(ids) == 0 {
			return "", errs.Invalid("required_field", "请填写所有必填字段")
		}
	case "date":
		if !isString || !validate.ValidRequiredDate(str) {
			return "", errs.Invalid("invalid_field_value", "日期字段需要有效的 YYYY-MM-DD 日期")
		}
	case "date_range":
		if _, err := ParseFieldDateRange(raw); err != nil {
			return "", err
		}
	case "url":
		if !isString || !ValidFieldURL(str) {
			return "", errs.Invalid("invalid_field_value", "链接字段需要有效的 HTTP 或 HTTPS 绝对链接")
		}
	default:
		return "", errs.Invalid("invalid_field_kind", "字段类型无效")
	}
	return "", nil
}

// ValidFieldJSON checks UTF-8, JSON validity, and surrogate escape safety for PostgreSQL JSONB.
func ValidFieldJSON(raw []byte) bool {
	return validate.ValidFieldJSON(raw)
}

// ValidTagLabel checks one tag string.
func ValidTagLabel(value string) bool {
	return validate.ValidTagLabel(value)
}

// ParseTagList parses and validates a tags field value.
func ParseTagList(raw json.RawMessage) ([]string, error) {
	badTags := errs.Invalid("invalid_field_value", "标签须为不重复的文本数组，最多 50 个，每个 1 至 64 字且首尾无空白或控制字符")
	var tags []string
	if !ValidFieldJSON(raw) || json.Unmarshal(raw, &tags) != nil || tags == nil || len(tags) > 50 {
		return nil, badTags
	}
	seen := make(map[string]bool, len(tags))
	for _, tag := range tags {
		if !ValidTagLabel(tag) || seen[tag] {
			return nil, badTags
		}
		seen[tag] = true
	}
	return tags, nil
}

// ValidFieldJSONEscapes rejects lone UTF-16 surrogates that PostgreSQL JSONB rejects.
func ValidFieldJSONEscapes(raw []byte) bool {
	return validate.ValidFieldJSONEscapes(raw)
}

// ValidateSnapshotFieldValue validates value against field and its inline options.
func ValidateSnapshotFieldValue(field configmodel.Field, value json.RawMessage) error {
	if _, err := ValidateFieldValue(field, value); err != nil {
		return err
	}
	for _, id := range ChoiceFieldOptions(field, value) {
		if !slices.ContainsFunc(field.Options, func(option configmodel.Option) bool { return option.ID == id }) {
			return errs.Invalid("invalid_field_option", "字段选项无效")
		}
	}
	return nil
}

// ChoiceFieldOptions extracts selected option IDs from a select/multi_select value.
func ChoiceFieldOptions(field configmodel.Field, value json.RawMessage) []string {
	return FieldReferenceValues(field, value, "select", "multi_select")
}

// MemberFieldValues extracts referenced member IDs from a member/multi_member value.
func MemberFieldValues(field configmodel.Field, value json.RawMessage) []string {
	return FieldReferenceValues(field, value, "member", "multi_member")
}

// FieldReferenceValues extracts scalar or array string IDs for single/multiple reference kinds.
func FieldReferenceValues(field configmodel.Field, value json.RawMessage, single, multiple string) []string {
	if RecordValueCleared(value) {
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

// ParseFieldIDList parses a JSON array of up to 100 distinct config identifiers.
func ParseFieldIDList(raw json.RawMessage) ([]string, error) {
	var ids []string
	if json.Unmarshal(raw, &ids) != nil || ids == nil || !validate.ValidDefinitionIDs(ids, 100) {
		return nil, errs.Invalid("invalid_field_value", "多值字段需要由最多 100 个不同标识组成的数组")
	}
	return ids, nil
}

// FieldDateRange is the JSON representation of a date_range field value.
type FieldDateRange = validate.FieldDateRange

// ParseFieldDateRange parses and validates a date_range JSON object.
func ParseFieldDateRange(raw json.RawMessage) (FieldDateRange, error) {
	return validate.ParseFieldDateRange(raw)
}

// ValidFieldDecimal checks numeric range and PostgreSQL JSONB decimal bounds.
func ValidFieldDecimal(value json.Number, percentage bool) bool {
	return validate.ValidFieldDecimal(value, percentage)
}

// ValidFieldURL validates an absolute HTTP(S) URL for url fields and help links.
func ValidFieldURL(value string) bool {
	return validate.ValidFieldURL(value)
}

// ParseCompoundGroupCells decodes one compound group JSON object without
// duplicate keys. When dropNulls is true, explicit null cells are omitted so
// comparisons match storage where empty optional cells are absent.
func ParseCompoundGroupCells(raw json.RawMessage, dropNulls bool) (map[string]json.RawMessage, error) {
	badGroup := errs.Invalid("invalid_record_field_group", "复合字段分组须为键不重复的 JSON 对象")
	if !ValidFieldJSON(raw) {
		return nil, badGroup
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, badGroup
	}
	cells := make(map[string]json.RawMessage)
	seen := make(map[string]bool)
	for decoder.More() {
		key, err := decoder.Token()
		id, ok := key.(string)
		if err != nil || !ok || seen[id] {
			return nil, badGroup
		}
		seen[id] = true
		var cell json.RawMessage
		if err := decoder.Decode(&cell); err != nil {
			return nil, badGroup
		}
		if dropNulls && RecordValueCleared(cell) {
			continue
		}
		cells[id] = cell
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, badGroup
	}
	var extra any
	if !errors.Is(decoder.Decode(&extra), io.EOF) {
		return nil, badGroup
	}
	return cells, nil
}

// ParseCompoundFieldRows parses a compound field's JSON array of non-empty row objects.
func ParseCompoundFieldRows(value json.RawMessage) ([]map[string]json.RawMessage, error) {
	invalidRows := errs.Invalid("invalid_field_value", "复合字段须为最多 50 个非空对象的数组，每行子字段标识不能重复")
	var rows []json.RawMessage
	if !ValidFieldJSON(value) || json.Unmarshal(value, &rows) != nil || rows == nil || len(rows) > MaxCompoundFieldRows {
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
			if err != nil || !ok || cells[id] != nil || len(cells) == MaxCompoundChildren {
				return nil, invalidRows
			}
			var cell json.RawMessage
			if err := decoder.Decode(&cell); err != nil || RecordValueCleared(cell) {
				return nil, errs.Invalid("invalid_field_value", "复合字段单元格不能为空值，可省略可选子字段")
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

// ValidateCompoundFieldValue validates a compound field value against its child schema.
func ValidateCompoundFieldValue(field configmodel.Field, value json.RawMessage) error {
	rows, err := ParseCompoundFieldRows(value)
	if err != nil {
		return err
	}
	if field.Required && len(rows) == 0 {
		return errs.Invalid("required_field", "复合必填字段至少需要一行")
	}
	for _, row := range rows {
		known := 0
		for _, child := range field.Children {
			cell, provided := row[child.ID]
			if !provided {
				if child.Required {
					return errs.Invalid("required_field", "复合字段的每一行均须填写全部必填子字段")
				}
				continue
			}
			known++
			if err := ValidateSnapshotFieldValue(child.AsField(), cell); err != nil {
				return err
			}
		}
		if known != len(row) {
			return errs.Invalid("invalid_field_value", "复合字段包含未定义的子字段")
		}
	}
	return nil
}

type compoundMemberReference struct {
	childID  string
	memberID string
}

func compoundFieldMemberCounts(field configmodel.Field, value json.RawMessage) map[compoundMemberReference]int {
	if !slices.ContainsFunc(field.Children, func(child configmodel.CompoundFieldChild) bool { return IsMemberField(child.Kind) }) {
		return nil
	}
	rows, err := ParseCompoundFieldRows(value)
	if err != nil {
		return nil
	}
	var members map[compoundMemberReference]int
	for _, row := range rows {
		for _, child := range field.Children {
			for _, id := range MemberFieldValues(child.AsField(), row[child.ID]) {
				if members == nil {
					members = make(map[compoundMemberReference]int)
				}
				members[compoundMemberReference{childID: child.ID, memberID: id}]++
			}
		}
	}
	return members
}

// CollectNewFieldMembers records member IDs newly added to field between before and after.
func CollectNewFieldMembers(target map[string]struct{}, field configmodel.Field, before, after json.RawMessage) {
	if field.Kind == CompoundFieldKind {
		previous := compoundFieldMemberCounts(field, before)
		for reference, count := range compoundFieldMemberCounts(field, after) {
			if count > previous[reference] {
				target[reference.memberID] = struct{}{}
			}
		}
		return
	}
	newMembers := MemberFieldValues(field, after)
	if len(newMembers) == 0 {
		return
	}
	previousMembers := make(map[string]bool)
	for _, id := range MemberFieldValues(field, before) {
		previousMembers[id] = true
	}
	for _, id := range newMembers {
		if !previousMembers[id] {
			target[id] = struct{}{}
		}
	}
}

// ProjectPinnedCompoundValue strips cells incompatible with a pinned compound field schema.
func ProjectPinnedCompoundValue(pinned, current configmodel.Field, value json.RawMessage) json.RawMessage {
	if pinned.Kind != CompoundFieldKind || current.Kind != CompoundFieldKind {
		return value
	}
	rows, err := ParseCompoundFieldRows(value)
	if err != nil {
		return value
	}
	children := make(map[string]configmodel.CompoundFieldChild, len(pinned.Children))
	for _, child := range pinned.Children {
		children[child.ID] = child
	}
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

// PinnedCompoundWriteWouldReplaceCurrentData reports whether writing a pinned compound submission would clobber incompatible current data.
func PinnedCompoundWriteWouldReplaceCurrentData(pinned, current configmodel.Field, before, submitted json.RawMessage) bool {
	if pinned.Kind != CompoundFieldKind || current.Kind != CompoundFieldKind {
		return false
	}
	pinnedChildren := make(map[string]configmodel.CompoundFieldChild, len(pinned.Children))
	for _, child := range pinned.Children {
		pinnedChildren[child.ID] = child
	}
	currentChildren := make(map[string]configmodel.CompoundFieldChild, len(current.Children))
	for _, child := range current.Children {
		currentChildren[child.ID] = child
	}
	beforeRows, _ := ParseCompoundFieldRows(before)
	for _, row := range beforeRows {
		for id, cell := range row {
			if !pinnedCompoundCellFits(pinnedChildren[id], currentChildren[id], cell) {
				return true
			}
		}
	}
	submittedRows, _ := ParseCompoundFieldRows(submitted)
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
	return pinned.Kind == current.Kind && pinned.Kind != "" && ValidateSnapshotFieldValue(pinned.AsField(), value) == nil
}

// ApplyRecordTransitionForm validates and merges transition/node form submissions into values.
func ApplyRecordTransitionForm(values map[string]json.RawMessage, currentFields map[string]configmodel.Field, input map[string]json.RawMessage, form *configmodel.RecordTransitionForm, members map[string]struct{}) ([]RecordHistoryChange, error) {
	if form == nil {
		if len(input) != 0 {
			return nil, errs.Invalid("unexpected_transition_values", "当前流转未配置表单")
		}
		return nil, nil
	}
	fields := make(map[string]configmodel.Field, len(form.Fields))
	for _, field := range form.Fields {
		fields[field.ID] = field
	}
	for id := range input {
		if _, exists := fields[id]; !exists {
			return nil, errs.Invalid("unknown_transition_field", "请选择该流转表单中的字段")
		}
	}
	var submissionOnly []RecordHistoryChange
	for _, field := range form.Fields {
		current, bound := currentFields[field.ID]
		var previousMemberValue json.RawMessage
		if bound && current.Kind == field.Kind {
			previousMemberValue = ProjectPinnedCompoundValue(field, current, values[field.ID])
		}
		value, submitted := input[field.ID]
		if !submitted {
			if field.Required {
				value := ProjectPinnedCompoundValue(field, current, values[field.ID])
				if !RecordFormHasRequiredValue(field, value) {
					return nil, errs.Invalid("transition_required_field", "请填写流转表单的必填字段")
				}
				if members != nil {
					CollectNewFieldMembers(members, field, previousMemberValue, value)
				}
			}
			continue
		}
		if err := ValidateRecordFieldValueChange(field, previousMemberValue, value); err != nil {
			return nil, err
		}
		if bound && current.Kind == field.Kind {
			if err := ValidateFieldValueOptionAvailability(current, values[field.ID], value); err != nil {
				return nil, err
			}
		}
		if members != nil {
			CollectNewFieldMembers(members, field, previousMemberValue, value)
		}
		if bound && (current.Kind != field.Kind || ValidateRecordFieldValue(current, value) != nil ||
			PinnedCompoundWriteWouldReplaceCurrentData(field, current, values[field.ID], value)) {
			submissionOnly = append(submissionOnly, RecordHistoryChange{Field: "value", FieldID: field.ID, After: value})
			continue
		}
		ApplyRecordValue(values, field.ID, value)
	}
	return submissionOnly, nil
}
