package model

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const (
	MaxRecordPresetsPerProject = 200
	MaxRecordPresetNameRunes   = 100
	MaxRecordPresetDescRunes   = 1000
	maxRecordPresetFields      = 80
	maxRecordPresetValuesBytes = 1 << 18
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
	Values         map[string]json.RawMessage `json:"values,omitempty"`
}

// UpdateRecordPresetInput modifies a preset under optimistic revision concurrency.
type UpdateRecordPresetInput struct {
	Revision    int64                      `json:"revision"`
	Name        *string                    `json:"name,omitempty"`
	Description *string                    `json:"description,omitempty"`
	Title       *string                    `json:"title,omitempty"`
	Values      map[string]json.RawMessage `json:"values,omitempty"`
}

func normalizePresetName(value string) (string, error) {
	name := strings.TrimSpace(value)
	if name == "" || !utf8.ValidString(name) || strings.ContainsRune(name, 0) || utf8.RuneCountInString(name) > MaxRecordPresetNameRunes {
		return "", errs.Invalid("invalid_preset_name", "预设名称应为 1 至 100 个字符")
	}
	return name, nil
}

func normalizePresetDescription(value string) (string, error) {
	desc := strings.TrimSpace(value)
	if !utf8.ValidString(desc) || strings.ContainsRune(desc, 0) || utf8.RuneCountInString(desc) > MaxRecordPresetDescRunes {
		return "", errs.Invalid("invalid_preset_description", "预设说明最多 1000 个字符")
	}
	return desc, nil
}

func normalizePresetTitle(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", nil
	}
	return NormalizeTitle(value)
}

func (input CreateRecordPresetInput) Normalize() (CreateRecordPresetInput, error) {
	if (input.TypeID == "") == (input.SourceRecordID == "") {
		return input, errs.Invalid("invalid_preset", "创建工作项预设须指定工作项类型或来源工作项之一")
	}
	if input.SourceRecordID != "" {
		if !ValidWorkItemID(input.SourceRecordID) {
			return input, errs.Invalid("invalid_identifier", "来源工作项标识无效")
		}
		if input.Title != "" || input.Values != nil {
			return input, errs.Invalid("invalid_preset", "从现有工作项创建预设时不能同时提交标题或字段值")
		}
	} else if !fieldConfigIdentifier.MatchString(input.TypeID) {
		return input, errs.Invalid("invalid_identifier", "工作项类型标识无效")
	}
	var err error
	if input.Name, err = normalizePresetName(input.Name); err != nil {
		return input, err
	}
	if input.Description, err = normalizePresetDescription(input.Description); err != nil {
		return input, err
	}
	input.Title, err = normalizePresetTitle(input.Title)
	return input, err
}

func (input UpdateRecordPresetInput) Normalize() (UpdateRecordPresetInput, error) {
	if err := ValidatePositiveRevision(input.Revision); err != nil {
		return input, err
	}
	if input.Name == nil && input.Description == nil && input.Title == nil && input.Values == nil {
		return input, errs.Invalid("invalid_update", "请至少提供一个要更新的预设字段")
	}
	if input.Name != nil {
		name, err := normalizePresetName(*input.Name)
		if err != nil {
			return input, err
		}
		input.Name = &name
	}
	if input.Description != nil {
		description, err := normalizePresetDescription(*input.Description)
		if err != nil {
			return input, err
		}
		input.Description = &description
	}
	if input.Title != nil {
		title, err := normalizePresetTitle(*input.Title)
		if err != nil {
			return input, err
		}
		input.Title = &title
	}
	return input, nil
}

func RequireRecordPresetCapacity(count int) error {
	if count >= MaxRecordPresetsPerProject {
		return errs.Conflict("record_preset_limit_exceeded", "每个项目最多保存 200 个工作项预设")
	}
	return nil
}

func (p RecordPreset) RequireMutation(memberID string, admin bool, revision int64) error {
	if !admin && p.CreatedBy != memberID {
		return errs.Forbidden("record_preset_forbidden", "仅预设创建者或项目管理员可修改或删除此预设")
	}
	if p.Revision != revision {
		return StaleRecordPresetRevision()
	}
	return nil
}

func StaleRecordPresetRevision() error {
	return errs.Conflict("stale_revision", "工作项预设已更新，请刷新后重试")
}

func NormalizePresetValues(fields map[string]configmodel.Field, values map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if len(values) > maxRecordPresetFields {
		return nil, errs.Invalid("invalid_fields", "预设最多包含 80 个字段")
	}
	cleaned := make(map[string]json.RawMessage, len(values))
	for _, id := range slices.Sorted(maps.Keys(values)) {
		field, exists := fields[id]
		if !exists {
			return nil, errs.Invalid("unknown_field", "字段不属于当前工作项类型")
		}
		if field.Kind == AttachmentFieldKind {
			return nil, WithFieldIssue(errs.Invalid("preset_field_unsupported", "预设不支持附件字段"), id)
		}
		// Required fields are enforced when the work item is created.
		field.Required = false
		raw := values[id]
		if err := ValidateRecordFieldValueChange(field, nil, raw); err != nil {
			return nil, WithFieldIssue(err, id)
		}
		ApplyRecordValue(cleaned, id, raw)
	}
	return cleaned, nil
}

// A partial replacement can exceed the request limit after retaining hidden fields.
func EncodePresetValues(values map[string]json.RawMessage) ([]byte, error) {
	if values == nil {
		return []byte("{}"), nil
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	if len(values) > maxRecordPresetFields || len(raw) > maxRecordPresetValuesBytes {
		return nil, errs.Invalid("invalid_fields", "预设字段值总大小超出限制")
	}
	return raw, nil
}

func (input UpdateRecordPresetInput) Apply(current RecordPreset, admin bool, access map[string]CopyFieldAccess) (RecordPreset, bool) {
	next := current
	if input.Name != nil {
		next.Name = *input.Name
	}
	if input.Description != nil {
		next.Description = *input.Description
	}
	if input.Title != nil {
		next.Title = *input.Title
	}
	if input.Values != nil {
		next.Values = maps.Clone(input.Values)
		// Omitting a field must never bypass its write restrictions.
		if !admin {
			for id, raw := range current.Values {
				if field := access[id]; !field.Readable || !field.Writable {
					next.Values[id] = raw
				}
			}
		}
	}
	changed := current.Name != next.Name || current.Description != next.Description || current.Title != next.Title ||
		len(ChangedRecordFields(current.Values, next.Values)) != 0
	return next, changed
}

func (p RecordPreset) ApplyTo(input CreateWorkItemInput, cfg RecordCopyContext) (CreateWorkItemInput, error) {
	if p.TypeID != input.TypeID {
		return CreateWorkItemInput{}, errs.Invalid("record_preset_type_mismatch", "所选预设不属于当前工作项类型")
	}
	if input.Title == "" {
		input.Title = p.Title
	}
	title, err := NormalizeTitle(input.Title)
	if err != nil {
		return CreateWorkItemInput{}, err
	}
	input.Title, input.PresetID = title, ""
	source := Record{TypeID: p.TypeID, Values: p.Values}
	defaults := PlanRecordCopy(source, cfg).Input.Values
	// Explicit nulls suppress both the preset and binding defaults.
	merged := make(map[string]json.RawMessage, len(defaults)+len(input.Values))
	maps.Copy(merged, defaults)
	maps.Copy(merged, input.Values)
	input.Values = merged
	return input, nil
}
