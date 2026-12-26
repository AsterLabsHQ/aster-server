package model

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type MoveFieldPlan struct {
	Values           map[string]json.RawMessage
	Previews         []RecordTypeChangeFieldMappingPreview
	DroppedFieldIDs  []string
	DroppedOptions   []RecordMoveDroppedOption
	DroppedMemberIDs []string
}

func PlanMoveFields(
	sourceKind, targetKind configmodel.ProjectWorkItemType,
	sourceFields, targetFields map[string]configmodel.Field,
	sourceValues map[string]json.RawMessage,
	input RecordMoveInput,
	activeMembers map[string]bool,
) (MoveFieldPlan, error) {
	targets, err := resolveFieldTargets(sourceKind, targetKind, sourceFields, targetFields, sourceValues, input.FieldMapping, moveInvalidFieldMappingCode)
	if err != nil {
		return MoveFieldPlan{}, err
	}
	overrides, err := moveOptionOverrides(sourceFields, targetFields, targets, input.OptionMapping)
	if err != nil {
		return MoveFieldPlan{}, err
	}

	plan := MoveFieldPlan{
		Values:           make(map[string]json.RawMessage),
		Previews:         []RecordTypeChangeFieldMappingPreview{},
		DroppedFieldIDs:  []string{},
		DroppedOptions:   []RecordMoveDroppedOption{},
		DroppedMemberIDs: []string{},
	}
	droppedMembers := make(map[string]bool)
	for _, srcID := range orderedFieldSources(sourceKind, sourceFields, sourceValues) {
		src, readable := sourceFields[srcID]
		raw := bytes.TrimSpace(sourceValues[srcID])
		if !readable || len(raw) == 0 || RecordValueCleared(raw) {
			continue
		}
		// An empty collection neither loses data nor overrides a creation default.
		if len(raw) >= 2 && raw[0] == '[' && raw[len(raw)-1] == ']' && len(bytes.TrimSpace(raw[1:len(raw)-1])) == 0 {
			continue
		}
		dstID := targets[srcID]
		if dstID == "" || src.Kind == AttachmentFieldKind {
			plan.DroppedFieldIDs = append(plan.DroppedFieldIDs, srcID)
			continue
		}
		cfg := fieldConversion{
			optionOverrides: overrides[srcID],
			droppedMembers:  droppedMembers,
			dropAttachments: true,
			onDroppedOption: func(id, label string) {
				plan.DroppedOptions = append(plan.DroppedOptions, RecordMoveDroppedOption{
					SourceFieldID: srcID, TargetFieldID: dstID, SourceOptionID: id, Label: label,
				})
			},
		}
		value, keep, _ := convertMappedFieldValue(src, targetFields[dstID], raw, activeMembers, cfg)
		if !keep {
			plan.DroppedFieldIDs = append(plan.DroppedFieldIDs, srcID)
			continue
		}
		plan.Values[dstID] = value
		plan.Previews = append(plan.Previews, RecordTypeChangeFieldMappingPreview{SourceFieldID: srcID, TargetFieldID: &dstID})
	}
	for id := range droppedMembers {
		plan.DroppedMemberIDs = append(plan.DroppedMemberIDs, id)
	}
	slices.Sort(plan.DroppedMemberIDs)
	slices.Sort(plan.DroppedFieldIDs)
	return plan, nil
}

func moveOptionOverrides(
	sourceFields, targetFields map[string]configmodel.Field,
	targets map[string]string,
	mappings []RecordMoveOptionMapping,
) (map[string]map[string]string, error) {
	overrides := make(map[string]map[string]string)
	for _, mapping := range mappings {
		src, srcOK := sourceFields[mapping.SourceFieldID]
		dst, dstOK := targetFields[targets[mapping.SourceFieldID]]
		if !srcOK || !dstOK || (src.Kind != "select" && src.Kind != "multi_select") || src.Kind != dst.Kind {
			return nil, errs.Invalid(moveInvalidOptionMappingCode, "选项映射须指向已映射的选择字段")
		}
		if !slices.ContainsFunc(src.Options, func(opt configmodel.Option) bool { return opt.ID == mapping.SourceOptionID }) {
			return nil, errs.Invalid(moveInvalidOptionMappingCode, "来源选项不存在")
		}
		if !selectableCopyOptions(dst.Options)[mapping.TargetOptionID] {
			return nil, errs.Invalid(moveInvalidOptionMappingCode, "目标选项须为可用且可选的叶子选项")
		}
		if overrides[mapping.SourceFieldID] == nil {
			overrides[mapping.SourceFieldID] = make(map[string]string)
		}
		overrides[mapping.SourceFieldID][mapping.SourceOptionID] = mapping.TargetOptionID
	}
	return overrides, nil
}

// File bindings cannot cross project boundaries.
func CountMoveAttachmentFiles(fields map[string]configmodel.Field, values map[string]json.RawMessage) int {
	files := make(map[string]bool)
	collect := func(raw json.RawMessage) {
		if len(raw) == 0 {
			return
		}
		ids, err := ParseAttachmentFieldIDs(raw)
		if err != nil {
			return
		}
		for _, id := range ids {
			files[id] = true
		}
	}
	for fieldID, raw := range values {
		field := fields[fieldID]
		switch field.Kind {
		case AttachmentFieldKind:
			collect(raw)
		case CompoundFieldKind:
			rows, err := ParseCompoundFieldRows(raw)
			if err != nil {
				continue
			}
			for _, child := range field.Children {
				if child.Kind != AttachmentFieldKind {
					continue
				}
				for _, row := range rows {
					collect(row[child.ID])
				}
			}
		}
	}
	return len(files)
}
