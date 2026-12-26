package model

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	MaxRecordPresetsPerProject = 200
	MaxRecordPresetNameRunes   = 100
	MaxRecordPresetDescRunes   = 1000
	MaxRecordPresetFields      = 80
	MaxRecordPresetValuesBytes = 1 << 18
)

// RecordPreset is one stored set of starting values for new work items of a type.
type RecordPreset struct {
	ID          string                     `json:"id"`
	TypeID      string                     `json:"typeId"`
	Name        string                     `json:"name"`
	Description string                     `json:"description,omitempty"`
	Title       string                     `json:"title,omitempty"`
	Values      map[string]json.RawMessage `json:"values"`
	Revision    int64                      `json:"revision"`
	CreatedBy   string                     `json:"createdBy"`
	CreatedAt   time.Time                  `json:"createdAt"`
	UpdatedAt   time.Time                  `json:"updatedAt"`
}

// CreateRecordPresetInput creates a preset either directly from values or from an existing work item.
type CreateRecordPresetInput struct {
	TypeID         string                     `json:"typeId,omitempty"`
	SourceRecordID string                     `json:"sourceRecordId,omitempty"`
	Name           string                     `json:"name"`
	Description    string                     `json:"description,omitempty"`
	Title          string                     `json:"title,omitempty"`
	Values         map[string]json.RawMessage `json:"values,omitzero"`
}

// UpdateRecordPresetInput modifies a preset under optimistic revision concurrency.
type UpdateRecordPresetInput struct {
	Revision    int64                      `json:"revision"`
	Name        *string                    `json:"name,omitempty"`
	Description *string                    `json:"description,omitempty"`
	Title       *string                    `json:"title,omitempty"`
	Values      map[string]json.RawMessage `json:"values,omitzero"`
}

func normalizePresetName(value string) (string, error) {
	name := strings.TrimSpace(value)
	if !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
		return "", errs.Invalid("invalid_preset_name", "预设名称应为 1 至 100 个字符")
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > MaxRecordPresetNameRunes {
		return "", errs.Invalid("invalid_preset_name", "预设名称应为 1 至 100 个字符")
	}
	return name, nil
}

func normalizePresetDescription(value string) (string, error) {
	desc := strings.TrimSpace(value)
	if !utf8.ValidString(desc) || strings.ContainsRune(desc, 0) {
		return "", errs.Invalid("invalid_preset_description", "预设说明最多 1000 个字符")
	}
	if utf8.RuneCountInString(desc) > MaxRecordPresetDescRunes {
		return "", errs.Invalid("invalid_preset_description", "预设说明最多 1000 个字符")
	}
	return desc, nil
}

func normalizePresetTitle(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", nil
	}
	return NormalizeTitle(trimmed)
}

func ValidatePresetRevision(revision int64) error {
	if revision < 1 {
		return errs.Invalid("invalid_revision", "修订号须为正整数")
	}
	return nil
}

func validatePresetFields(values map[string]json.RawMessage) error {
	if len(values) > MaxRecordPresetFields {
		return errs.Invalid("invalid_fields", "工作项预设最多保存 80 个字段")
	}
	for id, value := range values {
		if !validate.ConfigIdentifier(id) || len(value) == 0 || RecordValueCleared(value) {
			return errs.Invalid("invalid_fields", "请提供有效的预设字段标识和非空字段值")
		}
	}
	return nil
}

func (input CreateRecordPresetInput) Normalize() (CreateRecordPresetInput, error) {
	if (input.TypeID == "") == (input.SourceRecordID == "") {
		return CreateRecordPresetInput{}, errs.Invalid("invalid_preset", "创建工作项预设须指定工作项类型或来源工作项之一")
	}
	if input.SourceRecordID != "" {
		if !ValidWorkItemID(input.SourceRecordID) {
			return CreateRecordPresetInput{}, errs.Invalid("invalid_identifier", "来源工作项标识无效")
		}
		if input.Title != "" || input.Values != nil {
			return CreateRecordPresetInput{}, errs.Invalid("invalid_preset", "从现有工作项创建预设时不能同时提交标题或字段值")
		}
	} else if !validate.ConfigIdentifier(input.TypeID) {
		return CreateRecordPresetInput{}, errs.Invalid("invalid_identifier", "工作项类型标识无效")
	}
	var err error
	if input.Name, err = normalizePresetName(input.Name); err != nil {
		return CreateRecordPresetInput{}, err
	}
	if input.Description, err = normalizePresetDescription(input.Description); err != nil {
		return CreateRecordPresetInput{}, err
	}
	if input.Title, err = normalizePresetTitle(input.Title); err != nil {
		return CreateRecordPresetInput{}, err
	}
	if err := validatePresetFields(input.Values); err != nil {
		return CreateRecordPresetInput{}, err
	}
	return input, nil
}

func (input UpdateRecordPresetInput) Normalize() (UpdateRecordPresetInput, error) {
	if err := ValidatePresetRevision(input.Revision); err != nil {
		return UpdateRecordPresetInput{}, err
	}
	if input.Name == nil && input.Description == nil && input.Title == nil && input.Values == nil {
		return UpdateRecordPresetInput{}, errs.Invalid("invalid_update", "请至少提供一个要更新的预设字段")
	}
	if input.Name != nil {
		name, err := normalizePresetName(*input.Name)
		if err != nil {
			return UpdateRecordPresetInput{}, err
		}
		input.Name = &name
	}
	if input.Description != nil {
		description, err := normalizePresetDescription(*input.Description)
		if err != nil {
			return UpdateRecordPresetInput{}, err
		}
		input.Description = &description
	}
	if input.Title != nil {
		title, err := normalizePresetTitle(*input.Title)
		if err != nil {
			return UpdateRecordPresetInput{}, err
		}
		input.Title = &title
	}
	if err := validatePresetFields(input.Values); err != nil {
		return UpdateRecordPresetInput{}, err
	}
	return input, nil
}

func RequirePresetCapacity(count int) error {
	if count >= MaxRecordPresetsPerProject {
		return errs.Conflict("record_preset_limit_exceeded", "每个项目最多保存 200 个工作项预设")
	}
	return nil
}

func (preset RecordPreset) RequireMutation(memberID string, admin, canCreate bool, revision int64) error {
	if !admin {
		if !canCreate {
			return errs.Forbidden("record_action_forbidden", "当前身份没有此工作项类型的操作权限")
		}
		if memberID == "" || preset.CreatedBy != memberID {
			return errs.Forbidden("record_preset_forbidden", "仅预设创建者或项目管理员可修改或删除此预设")
		}
	}
	if preset.Revision != revision {
		return StalePresetRevision()
	}
	return nil
}

func StalePresetRevision() error {
	return errs.Conflict("stale_revision", "工作项预设已更新，请刷新后重试")
}

// A preset can be incomplete. Check required bindings when creating the work item.
func ValidatePresetValues(definition configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType, values map[string]json.RawMessage) (map[string]struct{}, error) {
	fields := ProjectTypeFields(definition, kind)
	members := make(map[string]struct{})
	for _, id := range slices.Sorted(maps.Keys(values)) {
		field, ok := fields[id]
		if !ok {
			return nil, errs.Invalid("unknown_field", "字段不属于当前工作项类型")
		}
		if field.Kind == AttachmentFieldKind {
			return nil, WithFieldIssue(errs.Invalid("invalid_preset", "预设不支持附件字段"), id)
		}
		field.Required = false
		if err := ValidateRecordFieldValueChange(field, nil, values[id]); err != nil {
			return nil, WithFieldIssue(err, id)
		}
		CollectNewFieldMembers(members, field, nil, values[id])
	}
	return members, nil
}

// Check the stored object, including any values hidden from the editor.
func (preset RecordPreset) EncodeValues() ([]byte, error) {
	if preset.Values == nil {
		return []byte("{}"), nil
	}
	if err := validatePresetFields(preset.Values); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(preset.Values)
	if err != nil {
		return nil, errs.Invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	if len(raw) > MaxRecordPresetValuesBytes {
		return nil, errs.Invalid("invalid_fields", "预设字段值总大小超出限制")
	}
	return raw, nil
}

func (input CreateRecordPresetInput) FromSource(source Record, cfg RecordCopyContext) RecordPreset {
	values, _ := cfg.copyFields(source.Values, false)
	return RecordPreset{
		Name: input.Name, Description: input.Description, TypeID: source.TypeID,
		Title: source.Title, Values: values,
	}
}

type RecordPresetUpdatePlan struct {
	Next        RecordPreset
	Assignments map[string]json.RawMessage
	Removals    map[string]json.RawMessage
	Changed     bool
}

func (preset RecordPreset) PlanUpdate(input UpdateRecordPresetInput, admin bool, readable map[string]bool) RecordPresetUpdatePlan {
	next := preset
	if input.Name != nil {
		next.Name = *input.Name
	}
	if input.Description != nil {
		next.Description = *input.Description
	}
	if input.Title != nil {
		next.Title = *input.Title
	}
	var assignments, removals map[string]json.RawMessage
	if input.Values != nil {
		next.Values = maps.Clone(input.Values)
		assignments = maps.Clone(input.Values)
		removals = make(map[string]json.RawMessage)
		for id, raw := range preset.Values {
			if !admin && !readable[id] {
				// A submitted hidden field still needs a permission check, even on a match.
				next.Values[id] = raw
				continue
			}
			if value, supplied := input.Values[id]; !supplied {
				removals[id] = raw
			} else if validate.JSONValuesEqual(value, raw) {
				// A read-only field can round-trip without granting permission to change it.
				next.Values[id] = raw
				delete(assignments, id)
			}
		}
	}
	return RecordPresetUpdatePlan{
		Next: next, Assignments: assignments, Removals: removals,
		Changed: next.Name != preset.Name || next.Description != preset.Description || next.Title != preset.Title ||
			len(assignments) != 0 || len(removals) != 0,
	}
}

func RequirePresetMember(actor Actor) error {
	if actor.Kind() != authz.Member {
		return errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	return nil
}

// Only members can defer title validation until the preset has been loaded.
func (input CreateWorkItemInput) CreationTitle(actor Actor) (string, error) {
	if input.PresetID != "" {
		if err := RequirePresetMember(actor); err != nil {
			return "", err
		}
		if input.Title == "" {
			return "", nil
		}
	}
	return NormalizeTitle(input.Title)
}

func (input CreateWorkItemInput) RequireResolvedPreset() error {
	if input.PresetID != "" {
		return errs.Invalid("invalid_preset", "此创建路径不支持使用工作项预设")
	}
	return nil
}

func (preset RecordPreset) ApplyTo(input CreateWorkItemInput, cfg RecordCopyContext) (CreateWorkItemInput, error) {
	applied, _, err := preset.ApplyToWithInitial(input, cfg)
	return applied, err
}

func (preset RecordPreset) ApplyToWithInitial(input CreateWorkItemInput, cfg RecordCopyContext) (CreateWorkItemInput, map[string]json.RawMessage, error) {
	if preset.TypeID != input.TypeID {
		return CreateWorkItemInput{}, nil, errs.Invalid("record_preset_type_mismatch", "所选预设不属于当前工作项类型")
	}
	if input.Title == "" {
		input.Title = preset.Title
	}
	title, err := NormalizeTitle(input.Title)
	if err != nil {
		return CreateWorkItemInput{}, nil, err
	}
	// Explicit nulls must also suppress the type defaults applied later.
	values, _ := cfg.copyFields(preset.Values, true)
	initial := maps.Clone(values)
	maps.Copy(values, input.Values)
	input.Values = values
	input.Title = title
	input.PresetID = ""
	return input, initial, nil
}
