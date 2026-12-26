package model

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	maxRecordFieldMappings            = 200
	typeChangeInvalidFieldMappingCode = "invalid_type_change_field_mapping"
	invalidFieldMappingMessage        = "映射的来源字段和目标字段必须存在且可写"
)

func ValidateTypeChangeInput(recordID string, input RecordTypeChangeInput) error {
	if !ValidWorkItemID(recordID) {
		return errs.Invalid("invalid_record_id", "请提供有效的工作项标识")
	}
	if !fieldConfigIdentifier.MatchString(input.TargetTypeID) {
		return errs.Invalid("invalid_identifier", "请提供有效的目标工作项类型标识")
	}
	if !input.ExpectedRevision.Valid() {
		return errs.Invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	if input.TargetWorkflowID != "" && !fieldConfigIdentifier.MatchString(input.TargetWorkflowID) {
		return errs.Invalid("invalid_identifier", "请提供有效的目标流程标识")
	}
	if input.TargetStatusID != "" && !fieldConfigIdentifier.MatchString(input.TargetStatusID) {
		return errs.Invalid("invalid_identifier", "请提供有效的目标状态标识")
	}
	if err := validateFieldMappingInput(input.FieldMappings, typeChangeInvalidFieldMappingCode); err != nil {
		return err
	}
	for fieldID := range input.Values {
		if !fieldConfigIdentifier.MatchString(fieldID) {
			return errs.Invalid("invalid_identifier", "字段标识无效")
		}
	}
	return nil
}

func validateFieldMappingInput(mappings []RecordTypeChangeFieldMapping, code string) error {
	if len(mappings) > maxRecordFieldMappings {
		return errs.Invalid(code, "字段映射数量超出限制")
	}
	seenSource := make(map[string]bool, len(mappings))
	seenTarget := make(map[string]bool, len(mappings))
	for _, mapping := range mappings {
		if !fieldConfigIdentifier.MatchString(mapping.SourceFieldID) ||
			!fieldConfigIdentifier.MatchString(mapping.TargetFieldID) ||
			seenSource[mapping.SourceFieldID] || seenTarget[mapping.TargetFieldID] {
			return errs.Invalid(code, "字段映射须为一一对应的有效字段标识")
		}
		seenSource[mapping.SourceFieldID] = true
		seenTarget[mapping.TargetFieldID] = true
	}
	return nil
}

// Unknown and inaccessible targets must yield the same error.
func InvalidTypeChangeFieldMapping() error {
	return errs.Invalid(typeChangeInvalidFieldMappingCode, invalidFieldMappingMessage)
}

func TypeChangeBlockers(before Record, deleted bool, targetID string, kinds map[string]configmodel.ProjectWorkItemType) []*errs.Error {
	var blockers []*errs.Error
	if deleted {
		blockers = append(blockers, errs.Conflict("record_type_change_deleted", "回收站中的工作项无法变更类型，请先恢复"))
	}
	if before.ArchivedAt != nil {
		blockers = append(blockers, errs.Conflict("record_type_change_archived", "已归档的工作项无法变更类型，请先恢复"))
	}
	target, ok := kinds[targetID]
	if !ok {
		return append(blockers, errs.Conflict("record_type_change_target_type_missing", "目标工作项类型不存在"))
	}
	if target.Disabled {
		blockers = append(blockers, errs.Conflict("record_type_change_target_type_disabled", "目标工作项类型已停用，无法变更为此类型"))
	}
	if targetID == before.TypeID {
		blockers = append(blockers, errs.Conflict("record_type_change_same_type", "目标类型与当前工作项类型相同"))
	}
	if source, ok := kinds[before.TypeID]; ok && source.IsTask != target.IsTask {
		blockers = append(blockers, errs.Conflict("record_type_change_task_kind_mismatch", "普通工作项与任务类型之间无法直接变更"))
	}
	return blockers
}

func (flow RecordFlowSnapshot) WorkTimeCompatible(mode string) bool {
	if mode == "" || mode == "all" || mode == "node" || flow.NodeFlow == nil {
		return true
	}
	return !slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return node.RequireActualWorkTime
	})
}

func TypeChangeWorkflowID(input RecordTypeChangeInput, targetKind configmodel.ProjectWorkItemType) string {
	workflowID := input.TargetWorkflowID
	if workflowID == "" {
		workflowID = targetKind.DefaultWorkflowID
		if workflowID == "" && len(targetKind.WorkflowIDs) > 0 {
			workflowID = targetKind.WorkflowIDs[0]
		}
	}
	return workflowID
}

func ResolveTypeChangeStatus(current string, targetFlow RecordFlowSnapshot, requested string) (string, *errs.Error) {
	if targetFlow.NodeFlow != nil {
		if requested != "" && requested != targetFlow.InitialStatusID {
			return "", errs.Conflict("record_type_change_status_from_nodes", "节点流程的状态由初始节点决定")
		}
		return targetFlow.InitialStatusID, nil
	}
	if requested != "" {
		if slices.ContainsFunc(targetFlow.Statuses, func(status configmodel.WorkflowStatus) bool { return status.ID == requested }) {
			return requested, nil
		}
		return "", errs.Conflict("invalid_status", "目标流程不包含所选状态")
	}
	if slices.ContainsFunc(targetFlow.Statuses, func(status configmodel.WorkflowStatus) bool { return status.ID == current }) {
		return current, nil
	}
	return targetFlow.InitialStatusID, nil
}

func InactiveRolesForTargetType(target configmodel.ProjectWorkItemType, source *RecordFlowSnapshot, before Record,
	routingKey string, values map[string]json.RawMessage,
) []string {
	var sourceRoles []configmodel.ProjectRoleDefinition
	if source != nil {
		sourceRoles = source.Roles
	}
	previousRoles := validate.IndexBy(sourceRoles, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
	beforeInactive := before.InactiveRoleIDs()
	var inactive []string
	for _, id := range target.RoleIDs {
		if previousRoles[id].ID != "" {
			if slices.Contains(beforeInactive, id) {
				inactive = append(inactive, id)
			}
		} else if !RoleAppearsByDefault(target.RoleAppearancePolicies[id], routingKey, values) {
			inactive = append(inactive, id)
		}
	}
	return inactive
}

func RetainedTypeChangeRoles(before Record, activeTargetRoles []configmodel.ProjectRoleDefinition, activeMembers map[string]bool) map[string][]string {
	keptRoles := make(map[string][]string)
	for _, role := range activeTargetRoles {
		if kept := activeRoleMembers(before.RoleAssignments[role.ID], role.Multiple, activeMembers); len(kept) > 0 {
			keptRoles[role.ID] = kept
		}
	}
	return keptRoles
}

type fieldKeyKind struct {
	key  string
	kind string
}

func resolveFieldTargets(
	sourceKind, targetKind configmodel.ProjectWorkItemType,
	sourceFields, targetFields map[string]configmodel.Field,
	sourceValues map[string]json.RawMessage,
	mappings []RecordTypeChangeFieldMapping, code string,
) (map[string]string, error) {
	explicit := make(map[string]string, len(mappings))
	for _, mapping := range mappings {
		src, srcOK := sourceFields[mapping.SourceFieldID]
		dst, dstOK := targetFields[mapping.TargetFieldID]
		if !srcOK || !dstOK || src.Kind == FormulaFieldKind || dst.Kind == FormulaFieldKind {
			return nil, errs.Invalid(code, invalidFieldMappingMessage)
		}
		if src.Kind != dst.Kind {
			return nil, errs.Invalid(code, "仅支持将相同类型的字段进行映射")
		}
		explicit[mapping.SourceFieldID] = mapping.TargetFieldID
	}
	// Reserve explicit targets before matching by key and kind.
	claimedTargets := make(map[string]bool, len(explicit))
	for _, dstID := range explicit {
		claimedTargets[dstID] = true
	}
	targetByKeyKind := make(map[fieldKeyKind]string, len(targetKind.FieldBindings))
	for _, binding := range targetKind.FieldBindings {
		field, ok := targetFields[binding.FieldID]
		if !ok || field.Kind == FormulaFieldKind || claimedTargets[field.ID] {
			continue
		}
		kk := fieldKeyKind{key: field.Key, kind: field.Kind}
		if _, exists := targetByKeyKind[kk]; !exists {
			targetByKeyKind[kk] = field.ID
		}
	}
	targets := make(map[string]string, len(sourceFields))
	for _, binding := range sourceKind.FieldBindings {
		src, ok := sourceFields[binding.FieldID]
		if !ok || src.Kind == FormulaFieldKind {
			continue
		}
		if dstID, mapped := explicit[src.ID]; mapped {
			targets[src.ID] = dstID
			continue
		}
		if dstID, matched := targetByKeyKind[fieldKeyKind{key: src.Key, kind: src.Kind}]; matched && !claimedTargets[dstID] {
			targets[src.ID] = dstID
			claimedTargets[dstID] = true
		}
	}
	for id := range sourceValues {
		if _, exists := targets[id]; !exists {
			if _, bound := sourceFields[id]; !bound {
				targets[id] = ""
			}
		}
	}
	return targets, nil
}

func orderedFieldSources(sourceKind configmodel.ProjectWorkItemType, sourceFields map[string]configmodel.Field, values map[string]json.RawMessage) []string {
	ordered := make([]string, 0, len(sourceKind.FieldBindings)+len(values))
	seen := make(map[string]bool)
	for _, binding := range sourceKind.FieldBindings {
		if field, ok := sourceFields[binding.FieldID]; ok && field.Kind != FormulaFieldKind {
			ordered = append(ordered, binding.FieldID)
			seen[binding.FieldID] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(values)) {
		if !seen[id] && sourceFields[id].Kind != FormulaFieldKind {
			ordered = append(ordered, id)
		}
	}
	return ordered
}

type TypeChangeFieldPlan struct {
	Targets             map[string]string
	Values              map[string]json.RawMessage
	InitialValues       map[string]json.RawMessage
	Previews            []RecordTypeChangeFieldMappingPreview
	DroppedFieldIDs     []string
	RetainedAttachments map[string]map[string]bool
}

func PlanTypeChangeFields(
	before Record,
	input RecordTypeChangeInput,
	sourceKind, targetKind configmodel.ProjectWorkItemType,
	sourceFields, targetFields map[string]configmodel.Field,
	activeMembers map[string]bool,
) (TypeChangeFieldPlan, error) {
	fieldTargets, err := resolveFieldTargets(sourceKind, targetKind, sourceFields, targetFields, before.Values, input.FieldMappings, typeChangeInvalidFieldMappingCode)
	if err != nil {
		return TypeChangeFieldPlan{}, err
	}
	finalValues := make(map[string]json.RawMessage)
	attachmentRetained := make(map[string]map[string]bool)

	orderedSources := orderedFieldSources(sourceKind, sourceFields, before.Values)
	droppedSet := make(map[string]bool)
	previews := make([]RecordTypeChangeFieldMappingPreview, 0, len(orderedSources))

	for _, srcID := range orderedSources {
		dstID := fieldTargets[srcID]
		raw := before.Values[srcID]
		hasValue := len(raw) > 0 && !RecordValueCleared(raw)

		if dstID == "" {
			previews = append(previews, RecordTypeChangeFieldMappingPreview{SourceFieldID: srcID, TargetFieldID: nil})
			if hasValue {
				droppedSet[srcID] = true
			}
			continue
		}

		dstField := targetFields[dstID]
		if !hasValue {
			id := dstID
			previews = append(previews, RecordTypeChangeFieldMappingPreview{SourceFieldID: srcID, TargetFieldID: &id})
			continue
		}

		converted, keep, wasDropped := convertMappedFieldValue(sourceFields[srcID], dstField, raw, activeMembers, fieldConversion{})
		if keep {
			finalValues[dstID] = converted
			if dstField.Kind == AttachmentFieldKind {
				if ids, parseErr := ParseAttachmentFieldIDs(converted); parseErr == nil {
					if attachmentRetained[dstID] == nil {
						attachmentRetained[dstID] = make(map[string]bool, len(ids))
					}
					for _, fileID := range ids {
						attachmentRetained[dstID][fileID] = true
					}
				}
			}
			id := dstID
			previews = append(previews, RecordTypeChangeFieldMappingPreview{SourceFieldID: srcID, TargetFieldID: &id})
		} else {
			previews = append(previews, RecordTypeChangeFieldMappingPreview{SourceFieldID: srcID, TargetFieldID: nil})
		}
		if wasDropped {
			droppedSet[srcID] = true
		}
	}

	ApplyRecordBindingDefaults(finalValues, nil, targetKind)
	var initialValues map[string]json.RawMessage
	if len(input.Values) != 0 {
		initialValues = maps.Clone(finalValues)
	}

	for _, fieldID := range slices.Sorted(maps.Keys(input.Values)) {
		raw := input.Values[fieldID]
		field, exists := targetFields[fieldID]
		if !exists {
			return TypeChangeFieldPlan{}, errs.Invalid("unknown_field", "字段不属于当前工作项类型")
		}
		if field.Kind == FormulaFieldKind {
			return TypeChangeFieldPlan{}, errs.Invalid("formula_field_read_only", "公式字段由系统计算，不能写入、设为必填或设置默认值和写权限")
		}
		if RecordValueCleared(raw) {
			delete(finalValues, fieldID)
			continue
		}
		relaxed := field
		relaxed.Required = false
		if validateErr := ValidateRecordFieldValueChange(relaxed, nil, raw); validateErr != nil {
			return TypeChangeFieldPlan{}, WithFieldIssue(validateErr, fieldID)
		}
		finalValues[fieldID] = raw
	}

	droppedFieldIDs := slices.Sorted(maps.Keys(droppedSet))
	if droppedFieldIDs == nil {
		droppedFieldIDs = []string{}
	}
	return TypeChangeFieldPlan{
		Targets:             fieldTargets,
		Values:              finalValues,
		InitialValues:       initialValues,
		Previews:            previews,
		DroppedFieldIDs:     droppedFieldIDs,
		RetainedAttachments: attachmentRetained,
	}, nil
}

type fieldConversion struct {
	optionOverrides map[string]string
	onDroppedOption func(id, label string)
	droppedMembers  map[string]bool
	dropAttachments bool
}

func (cfg fieldConversion) matchOption(sourceOptions, targetOptions []configmodel.Option, sourceID string) (string, bool) {
	if targetID, ok := cfg.optionOverrides[sourceID]; ok {
		return targetID, true
	}
	if matched, ok := matchFieldOption(sourceOptions, targetOptions, sourceID); ok {
		return matched, true
	}
	if cfg.onDroppedOption != nil {
		var label string
		for _, option := range sourceOptions {
			if option.ID == sourceID {
				label = option.Label
				break
			}
		}
		cfg.onDroppedOption(sourceID, label)
	}
	return "", false
}

// A disabled or parent option with the same ID prevents a fallback by label.
func matchFieldOption(sourceOptions, targetOptions []configmodel.Option, sourceID string) (string, bool) {
	selectable := selectableCopyOptions(targetOptions)
	for _, opt := range targetOptions {
		if opt.ID == sourceID {
			if selectable[opt.ID] {
				return opt.ID, true
			}
			return "", false
		}
	}
	var label string
	var foundSource bool
	for _, opt := range sourceOptions {
		if opt.ID == sourceID {
			label, foundSource = opt.Label, true
			break
		}
	}
	if !foundSource {
		return "", false
	}
	for _, opt := range targetOptions {
		if opt.Label == label && selectable[opt.ID] {
			return opt.ID, true
		}
	}
	return "", false
}

func convertMappedFieldValue(srcField, dstField configmodel.Field, raw json.RawMessage, activeMembers map[string]bool, cfg fieldConversion) (json.RawMessage, bool, bool) {
	switch dstField.Kind {
	case "select":
		var id string
		if json.Unmarshal(raw, &id) != nil {
			return nil, false, true
		}
		matched, ok := cfg.matchOption(srcField.Options, dstField.Options, id)
		if !ok {
			return nil, false, true
		}
		encoded, _ := json.Marshal(matched)
		return encoded, true, false

	case "multi_select":
		ids, err := ParseFieldIDList(raw)
		if err != nil {
			return nil, false, true
		}
		if len(ids) == 0 {
			return nil, false, false
		}
		valid := make([]string, 0, len(ids))
		seen := make(map[string]bool, len(ids))
		dropped := false
		for _, id := range ids {
			matched, ok := cfg.matchOption(srcField.Options, dstField.Options, id)
			if !ok {
				dropped = true
				continue
			}
			if !seen[matched] {
				seen[matched] = true
				valid = append(valid, matched)
			}
		}
		if len(valid) == 0 {
			return nil, false, true
		}
		encoded, _ := json.Marshal(valid)
		return encoded, true, dropped

	case AttachmentFieldKind:
		if cfg.dropAttachments {
			return nil, false, true
		}
		ids, err := ParseAttachmentFieldIDs(raw)
		if err != nil || len(ids) == 0 {
			return nil, false, err != nil
		}
		return raw, true, false

	case CompoundFieldKind:
		rows, err := ParseCompoundFieldRows(raw)
		if err != nil {
			return nil, false, true
		}
		if len(rows) == 0 {
			return nil, false, false
		}
		srcChildren := validate.IndexBy(srcField.Children, func(c configmodel.CompoundFieldChild) string { return c.ID })
		dstChildren := validate.IndexBy(dstField.Children, func(c configmodel.CompoundFieldChild) string { return c.ID })
		// Compound columns have names but no keys.
		dstByNameKind := make(map[fieldKeyKind]configmodel.CompoundFieldChild, len(dstField.Children))
		for _, child := range dstField.Children {
			kk := fieldKeyKind{key: child.Name, kind: child.Kind}
			if _, exists := dstByNameKind[kk]; !exists {
				dstByNameKind[kk] = child
			}
		}
		// Option mappings name top-level fields only.
		childConfig := fieldConversion{dropAttachments: cfg.dropAttachments, droppedMembers: cfg.droppedMembers}
		dropped := false
		out := make([]map[string]json.RawMessage, 0, len(rows))
		for _, row := range rows {
			nextRow := make(map[string]json.RawMessage, len(row))
			for _, childID := range slices.Sorted(maps.Keys(row)) {
				srcChild, srcOK := srcChildren[childID]
				if !srcOK {
					dropped = true
					continue
				}
				dstChild, dstOK := dstChildren[childID]
				if !dstOK || dstChild.Kind != srcChild.Kind {
					dstChild, dstOK = dstByNameKind[fieldKeyKind{key: srcChild.Name, kind: srcChild.Kind}]
				}
				if !dstOK {
					dropped = true
					continue
				}
				if _, taken := nextRow[dstChild.ID]; taken {
					dropped = true
					continue
				}
				cell, keepCell, cellDropped := convertMappedFieldValue(srcChild.AsField(), dstChild.AsField(), row[childID], activeMembers, childConfig)
				if cellDropped {
					dropped = true
				}
				if keepCell {
					nextRow[dstChild.ID] = cell
				}
			}
			rowValid := len(nextRow) > 0
			for _, child := range dstField.Children {
				if child.Required && nextRow[child.ID] == nil {
					rowValid = false
					break
				}
			}
			if !rowValid {
				dropped = true
				continue
			}
			out = append(out, nextRow)
		}
		if len(out) == 0 {
			return nil, false, true
		}
		encoded, _ := json.Marshal(out)
		return encoded, true, dropped

	default:
		value, keep, dropped := sanitizeCopyFieldValue(dstField, raw, activeMembers)
		if dropped && cfg.droppedMembers != nil && IsMemberField(dstField.Kind) {
			for _, id := range MemberFieldValues(dstField, raw) {
				if fieldConfigIdentifier.MatchString(id) && !activeMembers[id] {
					cfg.droppedMembers[id] = true
				}
			}
		}
		return value, keep, dropped
	}
}

func MissingTypeChangeFields(
	form *configmodel.ProjectForm,
	targetKind configmodel.ProjectWorkItemType,
	targetFields map[string]configmodel.Field,
	values map[string]json.RawMessage,
) []string {
	missingSet := make(map[string]bool)
	hidden := HiddenRecordFormFields(form, values)
	for _, binding := range targetKind.FieldBindings {
		field, ok := targetFields[binding.FieldID]
		if !ok || field.Kind == FormulaFieldKind {
			continue
		}
		field.Required = true
		if binding.Required && !hidden[binding.FieldID] && !RecordFormHasRequiredValue(field, values[binding.FieldID]) {
			missingSet[binding.FieldID] = true
		}
	}
	if form != nil {
		for _, ff := range form.Fields {
			field, ok := targetFields[ff.FieldID]
			if !ok || field.Kind == FormulaFieldKind {
				continue
			}
			field.Required = true
			if RecordFormFieldRequired(ff, values) &&
				!RecordFormHasRequiredValue(field, values[ff.FieldID]) {
				missingSet[ff.FieldID] = true
			}
		}
	}
	missing := slices.Sorted(maps.Keys(missingSet))
	if missing == nil {
		missing = []string{}
	}
	return missing
}
