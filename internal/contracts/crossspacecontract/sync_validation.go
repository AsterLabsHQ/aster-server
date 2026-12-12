package crossspacecontract

import (
	"cmp"
	"maps"
	"ones.local/backend/internal/platform/errs"
	"slices"
)

func ResolveCrossSpaceSyncGrant(input CrossSpaceSyncGrantInput, catalog SyncCatalog) ([]string, []CrossSpaceSyncField, error) {
	invalidGrant := errs.Invalid("invalid_cross_space_sync_grant", "请选择关系范围内的流程和本空间可同步的字段")
	if len(input.WorkflowIDs) == 0 || !validSyncIDs(input.WorkflowIDs, 80) || len(input.FieldIDs) == 0 || !validSyncIDs(input.FieldIDs, 80) {
		return nil, nil, invalidGrant
	}
	for _, id := range input.WorkflowIDs {
		if !slices.ContainsFunc(catalog.Workflows, func(workflow CrossSpaceSyncWorkflow) bool { return workflow.ID == id }) {
			return nil, nil, invalidGrant
		}
	}
	workflows := slices.Clone(input.WorkflowIDs)
	slices.Sort(workflows)
	byID := indexSyncValues(catalog.Fields, func(field CrossSpaceSyncField) string { return field.ID })
	fields := make([]CrossSpaceSyncField, 0, len(input.FieldIDs))
	for _, id := range input.FieldIDs {
		field, ok := byID[id]
		if !ok {
			return nil, nil, invalidGrant
		}
		field.Options = slices.Clone(field.Options)
		slices.SortFunc(field.Options, func(a, b CrossSpaceSyncOption) int { return cmp.Compare(a.ID, b.ID) })
		fields = append(fields, field)
	}
	slices.SortFunc(fields, func(a, b CrossSpaceSyncField) int { return cmp.Compare(a.ID, b.ID) })
	return workflows, fields, nil
}

func CrossSpaceSyncGrantCurrent(grant CrossSpaceSyncGrant, catalog SyncCatalog) bool {
	if !grant.Enabled || len(grant.WorkflowIDs) == 0 || len(grant.Fields) == 0 {
		return false
	}
	for _, id := range grant.WorkflowIDs {
		if !slices.ContainsFunc(catalog.Workflows, func(workflow CrossSpaceSyncWorkflow) bool { return workflow.ID == id }) {
			return false
		}
	}
	byID := indexSyncValues(catalog.Fields, func(field CrossSpaceSyncField) string { return field.ID })
	for _, consented := range grant.Fields {
		current, ok := byID[consented.ID]
		if !ok || current.Kind != consented.Kind {
			return false
		}
		for _, option := range consented.Options {
			if !slices.ContainsFunc(current.Options, func(candidate CrossSpaceSyncOption) bool { return candidate.ID == option.ID }) {
				return false
			}
		}
	}
	return true
}

func NormalizeCrossSpaceSyncMappings(input []CrossSpaceSyncFieldMapping) ([]CrossSpaceSyncFieldMapping, error) {
	if len(input) == 0 {
		return nil, nil
	}
	invalidMappings := errs.Invalid("invalid_cross_space_sync_mappings", "请提供有效且不重复的同步映射和选项标识")
	if len(input) > 80 {
		return nil, invalidMappings
	}
	sourceIDs, targetIDs := make(map[string]bool, len(input)), make(map[string]bool, len(input))
	result := make([]CrossSpaceSyncFieldMapping, 0, len(input))
	for _, mapping := range input {
		if !ValidIdentifier(mapping.SourceFieldID) || !ValidIdentifier(mapping.TargetFieldID) ||
			sourceIDs[mapping.SourceFieldID] || targetIDs[mapping.TargetFieldID] {
			return nil, invalidMappings
		}
		for source, target := range mapping.Options {
			if !ValidIdentifier(source) || !ValidIdentifier(target) {
				return nil, invalidMappings
			}
		}
		sourceIDs[mapping.SourceFieldID], targetIDs[mapping.TargetFieldID] = true, true
		if len(mapping.Options) > 0 {
			mapping.Options = maps.Clone(mapping.Options)
		} else {
			mapping.Options = nil
		}
		result = append(result, mapping)
	}
	slices.SortFunc(result, func(a, b CrossSpaceSyncFieldMapping) int { return cmp.Compare(a.SourceFieldID, b.SourceFieldID) })
	return result, nil
}

func CrossSpaceSyncMappingsValid(mappings []CrossSpaceSyncFieldMapping, sourceFields, targetFields []CrossSpaceSyncField) bool {
	sources := indexSyncValues(sourceFields, func(field CrossSpaceSyncField) string { return field.ID })
	targets := indexSyncValues(targetFields, func(field CrossSpaceSyncField) string { return field.ID })
	for _, mapping := range mappings {
		source, sourceOK := sources[mapping.SourceFieldID]
		target, targetOK := targets[mapping.TargetFieldID]
		if !sourceOK || !targetOK || source.Kind != target.Kind {
			return false
		}
		if source.Kind == "select" || source.Kind == "multi_select" {
			if len(source.Options) == 0 || len(source.Options) != len(mapping.Options) {
				return false
			}
			for _, option := range source.Options {
				targetOption, ok := mapping.Options[option.ID]
				if !ok || !slices.ContainsFunc(target.Options, func(candidate CrossSpaceSyncOption) bool { return candidate.ID == targetOption }) {
					return false
				}
			}
		} else if len(mapping.Options) > 0 {
			return false
		}
	}
	return true
}

// Saved mappings can outlive consent. Project only those still confined to the
// authorized source field and its explicitly consented option IDs.
func ProjectCrossSpaceSyncMappings(mappings []CrossSpaceSyncFieldMapping, sourceFields []CrossSpaceSyncField) []CrossSpaceSyncFieldMapping {
	sources := indexSyncValues(sourceFields, func(field CrossSpaceSyncField) string { return field.ID })
	var result []CrossSpaceSyncFieldMapping
	for _, mapping := range mappings {
		source, ok := sources[mapping.SourceFieldID]
		if !ok {
			continue
		}
		authorized := true
		for sourceOption := range mapping.Options {
			if !slices.ContainsFunc(source.Options, func(option CrossSpaceSyncOption) bool { return option.ID == sourceOption }) {
				authorized = false
				break
			}
		}
		if authorized {
			result = append(result, mapping)
		}
	}
	return result
}

func validSyncIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !ValidIdentifier(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func indexSyncValues[T any](items []T, key func(T) string) map[string]T {
	values := make(map[string]T, len(items))
	for _, item := range items {
		values[key(item)] = item
	}
	return values
}
