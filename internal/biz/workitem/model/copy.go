package model

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const projectBusinessLineCreateHidden = "hidden"

type CopyFieldAccess struct {
	Readable bool
	Writable bool
}

type RecordCopyContext struct {
	Definition          configmodel.ProjectDefinition
	Kind                configmodel.ProjectWorkItemType
	Admin               bool
	FieldAccess         map[string]CopyFieldAccess
	ActiveMembers       map[string]bool
	ActiveBusinessLines map[string]string
	OwnerID             string
	TitleOverride       *string
}

type RecordCopyPlan struct {
	Input           CreateWorkItemInput
	DroppedFieldIDs []string
}

func (cfg RecordCopyContext) businessLine(sourceID string) (string, string) {
	policy := cfg.Kind.BusinessLineForm
	if routing, active := cfg.ActiveBusinessLines[sourceID]; sourceID != "" && active &&
		(policy == nil || policy.CreateMode != projectBusinessLineCreateHidden) {
		return sourceID, routing
	}
	if policy != nil {
		return "", policy.DefaultRoutingKey
	}
	return "", ""
}

func activeRoleMembers(members []string, multiple bool, activeMembers map[string]bool) []string {
	var kept []string
	for _, id := range members {
		if activeMembers[id] {
			kept = append(kept, id)
			if !multiple {
				break
			}
		}
	}
	return kept
}

func copyRecordHeader(source Record, typeID string, activeMembers map[string]bool) CreateWorkItemInput {
	input := CreateWorkItemInput{
		TypeID:       typeID,
		Title:        source.Title,
		TaskTemplate: &CreateRecordTaskTemplateInput{Skip: true},
	}
	if source.Schedule != nil {
		copied := *source.Schedule
		if source.Schedule.EstimateMinutes != nil {
			minutes := *source.Schedule.EstimateMinutes
			copied.EstimateMinutes = &minutes
		}
		input.Schedule = &copied
	}
	for _, memberID := range source.AssigneeIDs {
		if activeMembers[memberID] {
			input.AssigneeIDs = append(input.AssigneeIDs, memberID)
		}
	}
	return input
}

func PlanRecordCopy(source Record, cfg RecordCopyContext) RecordCopyPlan {
	input := copyRecordHeader(source, source.TypeID, cfg.ActiveMembers)
	input.OwnerID = cfg.OwnerID
	if cfg.TitleOverride != nil {
		input.Title = *cfg.TitleOverride
	}
	lineID, routing := cfg.businessLine(source.BusinessLineID)
	input.BusinessLineID = lineID
	if len(cfg.Kind.WorkflowSelectionRules) == 0 && source.WorkflowID != "" && slices.Contains(cfg.Kind.WorkflowIDs, source.WorkflowID) {
		input.WorkflowID = source.WorkflowID
	}

	values, dropped := cfg.copyFields(source.Values, false)
	if len(values) > 0 {
		input.Values = values
	}
	cfg.copyRoles(&input, source.RoleAssignments, routing)
	return RecordCopyPlan{Input: input, DroppedFieldIDs: dropped}
}

// Saved values age under the same constraints as a record copied today.
func (cfg RecordCopyContext) copyFields(source map[string]json.RawMessage, keepEmpty bool) (map[string]json.RawMessage, []string) {
	currentFields := ProjectTypeFields(cfg.Definition, cfg.Kind)
	values := make(map[string]json.RawMessage)
	var dropped []string

	for _, fieldID := range slices.Sorted(maps.Keys(source)) {
		raw := source[fieldID]
		if len(raw) == 0 || RecordValueCleared(raw) {
			continue
		}
		access := cfg.FieldAccess[fieldID]
		if !cfg.Admin && !access.Readable {
			continue
		}
		field, bound := currentFields[fieldID]
		if !bound {
			dropped = append(dropped, fieldID)
			continue
		}
		if field.Kind == FormulaFieldKind {
			continue
		}
		if !cfg.Admin && !access.Writable {
			continue
		}
		if field.Kind == AttachmentFieldKind {
			// A file can only be bound to one work item.
			if ids, err := ParseAttachmentFieldIDs(raw); err != nil || len(ids) > 0 {
				dropped = append(dropped, fieldID)
			}
			continue
		}
		sanitized, keep, wasDropped := sanitizeCopyFieldValue(field, raw, cfg.ActiveMembers)
		if keep {
			values[fieldID] = sanitized
		} else if keepEmpty && !wasDropped && !field.Required {
			// An explicitly saved empty list takes precedence over a binding default.
			values[fieldID] = raw
		}
		if wasDropped {
			dropped = append(dropped, fieldID)
		}
	}
	return values, dropped
}

func copyValuesWithDefaults(values map[string]json.RawMessage, kind configmodel.ProjectWorkItemType) map[string]json.RawMessage {
	result := make(map[string]json.RawMessage, len(values))
	maps.Copy(result, values)
	ApplyRecordBindingDefaults(result, nil, kind)
	return result
}

func (cfg RecordCopyContext) copyRoles(input *CreateWorkItemInput, byRole map[string][]string, routing string) {
	// Only administrators may set roles at creation.
	if !cfg.Admin || len(byRole) == 0 {
		return
	}
	effectiveValues := copyValuesWithDefaults(input.Values, cfg.Kind)
	roleDefs := validate.IndexBy(ProjectWorkflowRoleDefinitions(cfg.Definition, cfg.Kind), func(r configmodel.ProjectRoleDefinition) string { return r.ID })
	roleAssignments := make(map[string][]string)
	var roleOverrides map[string]bool
	for _, roleID := range cfg.Kind.RoleIDs {
		active := activeRoleMembers(byRole[roleID], roleDefs[roleID].Multiple, cfg.ActiveMembers)
		if len(active) == 0 {
			continue
		}
		policy := cfg.Kind.RoleAppearancePolicies[roleID]
		if !RoleAppearsByDefault(policy, routing, effectiveValues) {
			if !CanOverrideRecordRoleAppearance(policy) {
				continue
			}
			if roleOverrides == nil {
				roleOverrides = make(map[string]bool)
			}
			roleOverrides[roleID] = true
		}
		roleAssignments[roleID] = active
	}
	if len(roleAssignments) > 0 {
		input.RoleAssignments = roleAssignments
	}
	if len(roleOverrides) > 0 {
		input.RoleAppearanceOverrides = roleOverrides
	}
}

func selectableCopyOptions(options []configmodel.Option) map[string]bool {
	disabled := configmodel.OptionEffectivelyDisabled(options)
	parents := configmodel.OptionHasChildren(options)
	selectable := make(map[string]bool, len(options))
	for _, opt := range options {
		if !disabled[opt.ID] && !parents[opt.ID] {
			selectable[opt.ID] = true
		}
	}
	return selectable
}

func sanitizeCopyFieldValue(field configmodel.Field, raw json.RawMessage, activeMembers map[string]bool) (json.RawMessage, bool, bool) {
	switch field.Kind {
	case "select":
		var id string
		if json.Unmarshal(raw, &id) != nil {
			return nil, false, true
		}
		if selectableCopyOptions(field.Options)[id] {
			return raw, true, false
		}
		return nil, false, true

	case "multi_select":
		ids, err := ParseFieldIDList(raw)
		if err != nil {
			return nil, false, true
		}
		if len(ids) == 0 {
			return nil, false, false
		}
		selectable := selectableCopyOptions(field.Options)
		valid := make([]string, 0, len(ids))
		for _, id := range ids {
			if selectable[id] {
				valid = append(valid, id)
			}
		}
		if len(valid) == len(ids) {
			return raw, true, false
		}
		if len(valid) == 0 {
			return nil, false, true
		}
		encoded, _ := json.Marshal(valid)
		return encoded, true, true

	case "member":
		var id string
		if json.Unmarshal(raw, &id) != nil || !fieldConfigIdentifier.MatchString(id) || !activeMembers[id] {
			return nil, false, true
		}
		return raw, true, false

	case "multi_member":
		ids, err := ParseFieldIDList(raw)
		if err != nil {
			return nil, false, true
		}
		if len(ids) == 0 {
			return nil, false, false
		}
		valid := make([]string, 0, len(ids))
		for _, id := range ids {
			if activeMembers[id] {
				valid = append(valid, id)
			}
		}
		if len(valid) == len(ids) {
			return raw, true, false
		}
		if len(valid) == 0 {
			return nil, false, true
		}
		encoded, _ := json.Marshal(valid)
		return encoded, true, true

	case CompoundFieldKind:
		rows, err := ParseCompoundFieldRows(raw)
		if err != nil {
			return nil, false, true
		}
		if len(rows) == 0 {
			return nil, false, false
		}
		children := validate.IndexBy(field.Children, func(c configmodel.CompoundFieldChild) string { return c.ID })
		dropped := false
		out := make([]map[string]json.RawMessage, 0, len(rows))
		for _, row := range rows {
			nextRow := make(map[string]json.RawMessage, len(row))
			for _, childID := range slices.Sorted(maps.Keys(row)) {
				child, exists := children[childID]
				if !exists {
					dropped = true
					continue
				}
				cell, keepCell, cellDropped := sanitizeCopyFieldValue(child.AsField(), row[childID], activeMembers)
				if cellDropped {
					dropped = true
				}
				if keepCell {
					nextRow[childID] = cell
				}
			}
			rowValid := len(nextRow) > 0
			for _, child := range field.Children {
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
		if !dropped {
			return raw, true, false
		}
		encoded, _ := json.Marshal(out)
		return encoded, true, true

	case AttachmentFieldKind:
		return nil, false, true

	default:
		relaxed := field
		relaxed.Required = false
		if ValidateSnapshotFieldValue(relaxed, raw) != nil {
			return nil, false, true
		}
		if field.Required && ValidateSnapshotFieldValue(field, raw) != nil {
			return nil, false, false
		}
		return raw, true, false
	}
}
