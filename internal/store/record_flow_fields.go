package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
)

func configuredProjectType(config ProjectDefinition, typeID string) (ProjectWorkItemType, error) {
	index := slices.IndexFunc(config.Types, func(kind ProjectWorkItemType) bool { return kind.ID == typeID })
	if index < 0 {
		return ProjectWorkItemType{}, invalid("unknown_type", "请选择项目采用的工作项类型")
	}
	return config.Types[index], nil
}

func projectTypeFields(config ProjectDefinition, kind ProjectWorkItemType) map[string]Field {
	fields := indexBy(config.Fields, func(field ProjectField) string { return field.ID })
	result := make(map[string]Field, len(kind.FieldBindings))
	for _, binding := range kind.FieldBindings {
		result[binding.FieldID] = binding.asProjectField(fields[binding.FieldID])
	}
	return result
}

func recordDefaults(values map[string]json.RawMessage, config ProjectDefinition, kind ProjectWorkItemType) (map[string]json.RawMessage, error) {
	return recordDefaultsWithInputs(values, config, kind, nil)
}

func recordDefaultsWithInputs(values map[string]json.RawMessage, config ProjectDefinition, kind ProjectWorkItemType, runtimeInputs []string) (map[string]json.RawMessage, error) {
	fields := projectTypeFields(config, kind)
	result := make(map[string]json.RawMessage, len(values))
	for id, value := range values {
		field, exists := fields[id]
		if !exists {
			return nil, invalid("unknown_field", "字段不属于当前工作项类型")
		}
		if err := validateRecordFieldValue(field, value); err != nil {
			return nil, err
		}
		if !recordValueCleared(value) {
			result[id] = value
		}
	}
	for _, binding := range kind.FieldBindings {
		if _, provided := values[binding.FieldID]; !provided && binding.DefaultValue != nil {
			result[binding.FieldID] = binding.DefaultValue
		}
		if binding.Required && result[binding.FieldID] == nil && !slices.Contains(runtimeInputs, binding.FieldID) {
			return nil, invalid("required_field", "请填写所有必填字段")
		}
	}
	return result, nil
}

func recordValueCleared(value json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(value), []byte("null"))
}

func validateRecordFieldValue(field Field, value json.RawMessage) error {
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

func applyRecordValue(values map[string]json.RawMessage, id string, value json.RawMessage) {
	if recordValueCleared(value) {
		delete(values, id)
	} else {
		values[id] = value
	}
}

func recordTransitionBranchValues(values map[string]json.RawMessage, submissionOnly []RecordHistoryChange) map[string]json.RawMessage {
	if len(submissionOnly) == 0 {
		return values
	}
	branchValues := maps.Clone(values)
	for _, change := range submissionOnly {
		applyRecordValue(branchValues, change.FieldID, change.After)
	}
	return branchValues
}

func prepareRecordValues(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64, memberID string,
	before Record, input UpdateRecordInput, form *RecordTransitionForm, removedLinks []Link) (map[string]json.RawMessage, []RecordHistoryChange, error) {
	if input.Values == nil && input.TransitionValues == nil && form == nil {
		return before.Values, nil, nil
	}
	values := maps.Clone(before.Values)
	members := make(map[string]struct{})
	var currentFields map[string]Field
	var detailConfig *ProjectDefinition
	var detailType ProjectWorkItemType
	if input.Values != nil || form != nil {
		definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
		if err != nil {
			return nil, nil, err
		}
		kind, err := configuredProjectType(definition, before.TypeID)
		if err != nil {
			return nil, nil, err
		}
		currentFields = projectTypeFields(definition, kind)
		detailConfig, detailType = &definition, kind
	}
	scope := configScope{tx: tx, tenant: tenantID, project: projectID}
	if err := scope.checkUnavailableAttachmentSubmission(ctx, before, currentFields, input, form); err != nil {
		return nil, nil, err
	}
	for id, value := range input.Values {
		if _, exists := input.TransitionValues[id]; exists {
			return nil, nil, invalid("duplicate_transition_field", "同一字段请仅在普通编辑或流转表单中提交一次")
		}
		if currentFields != nil {
			field, exists := currentFields[id]
			if !exists {
				return nil, nil, invalid("unknown_field", "字段不属于当前工作项类型")
			}
			if err := validateRecordFieldValue(field, value); err != nil {
				return nil, nil, err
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
	if err := validateNewFieldMembers(ctx, tx, tenantID, projectID, members); err != nil {
		return nil, nil, err
	}
	if input.Values != nil && currentFields == nil {
		if err := validateFields(ctx, tx, tenantID, projectID, before.TypeID, values, before.Values); err != nil {
			return nil, nil, err
		}
	}
	if input.Values != nil && currentFields != nil {
		for id, field := range currentFields {
			if field.Required && (values[id] == nil || validateRecordFieldValue(field, values[id]) != nil) {
				return nil, nil, invalid("required_field", "请填写所有必填字段")
			}
		}
	}
	if detailConfig != nil && len(input.Values) > 0 {
		formID, err := readRecordDetailFormID(ctx, tx, tenantID, projectID, detailType, memberID, before)
		if err != nil {
			return nil, nil, err
		}
		if err := validateDetailFormEdit(*detailConfig, detailType, formID, before, input.Values, values); err != nil {
			return nil, nil, err
		}
	}
	if input.Values != nil || !maps.EqualFunc(before.Values, values, func(left, right json.RawMessage) bool { return bytes.Equal(left, right) }) {
		if err := validateIncomingLinkFilters(ctx, tx, tenantID, projectID, before.ID, values, removedLinks); err != nil {
			return nil, nil, err
		}
	}
	return values, submitted, nil
}

func applyRecordTransitionForm(values map[string]json.RawMessage, currentFields map[string]Field, input map[string]json.RawMessage, form *RecordTransitionForm, members map[string]struct{}) ([]RecordHistoryChange, error) {
	if form == nil {
		if len(input) != 0 {
			return nil, invalid("unexpected_transition_values", "当前流转未配置表单")
		}
		return nil, nil
	}
	fields := indexBy(form.Fields, func(field Field) string { return field.ID })
	for id := range input {
		if _, exists := fields[id]; !exists {
			return nil, invalid("unknown_transition_field", "请选择该流转表单中的字段")
		}
	}
	var submissionOnly []RecordHistoryChange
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
					return nil, invalid("transition_required_field", "请填写流转表单的必填字段")
				}
				collectNewFieldMembers(members, field, previousMemberValue, value)
			}
			continue
		}
		if err := validateRecordFieldValue(field, value); err != nil {
			return nil, err
		}
		collectNewFieldMembers(members, field, previousMemberValue, value)
		if bound && (current.Kind != field.Kind || validateRecordFieldValue(current, value) != nil ||
			pinnedCompoundWriteWouldReplaceCurrentData(field, current, values[field.ID], value)) {
			// A historical form can complete without changing incompatible current data.
			submissionOnly = append(submissionOnly, RecordHistoryChange{Field: "value", FieldID: field.ID, After: value})
			continue
		}
		applyRecordValue(values, field.ID, value)
	}
	return submissionOnly, nil
}

func changedRecordFields(before, after map[string]json.RawMessage) []string {
	changed := []string{}
	for id, value := range before {
		if !bytes.Equal(value, after[id]) {
			changed = append(changed, id)
		}
	}
	for id := range after {
		if _, exists := before[id]; !exists {
			changed = append(changed, id)
		}
	}
	slices.Sort(changed)
	return changed
}
