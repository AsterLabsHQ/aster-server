package store

import (
	"cmp"
	"context"
	"database/sql"
	"maps"
	"slices"
)

type crossSpaceSyncCatalog struct {
	revision  int64
	fields    []CrossSpaceSyncField
	workflows []CrossSpaceSyncWorkflow
}

func crossSpaceSyncFieldKind(kind string) bool {
	switch kind {
	case "text", "number", "date", "boolean", "url", "percentage", "select", "multi_select":
		return true
	default:
		return false
	}
}

func loadCrossSpaceSyncCatalog(ctx context.Context, tx *sql.Tx, tenantID string, endpoint CrossSpaceRelationEndpoint) (crossSpaceSyncCatalog, error) {
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, tenantID, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) || (err == nil && kind.Disabled) {
		return crossSpaceSyncCatalog{}, nil
	}
	if err != nil {
		return crossSpaceSyncCatalog{}, err
	}
	catalog := crossSpaceSyncCatalog{revision: revision}
	workflows := indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	for _, id := range kind.WorkflowIDs {
		if len(endpoint.WorkflowIDs) > 0 && !slices.Contains(endpoint.WorkflowIDs, id) {
			continue
		}
		if workflow, ok := workflows[id]; ok {
			catalog.workflows = append(catalog.workflows, CrossSpaceSyncWorkflow{ID: id, Name: workflow.Name})
		}
	}
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	for _, binding := range kind.FieldBindings {
		if binding.hasReadRestrictions() || len(binding.WriteRoleIDs) > 0 || len(binding.WriteGroupIDs) > 0 {
			continue
		}
		field := fields[binding.FieldID]
		if crossSpaceSyncFieldKind(field.Kind) {
			catalog.fields = append(catalog.fields, CrossSpaceSyncField{ID: field.ID, Name: field.Name, Kind: field.Kind, Options: field.Options})
		}
	}
	return catalog, nil
}

func resolveCrossSpaceSyncGrant(input CrossSpaceSyncGrantInput, catalog crossSpaceSyncCatalog) ([]string, []CrossSpaceSyncField, error) {
	invalidGrant := invalid("invalid_cross_space_sync_grant", "请选择关系范围内的流程和本空间可同步的字段")
	if len(input.WorkflowIDs) == 0 || !validDefinitionIDs(input.WorkflowIDs, 80) || len(input.FieldIDs) == 0 || !validDefinitionIDs(input.FieldIDs, 80) {
		return nil, nil, invalidGrant
	}
	for _, id := range input.WorkflowIDs {
		if !slices.ContainsFunc(catalog.workflows, func(workflow CrossSpaceSyncWorkflow) bool { return workflow.ID == id }) {
			return nil, nil, invalidGrant
		}
	}
	workflows := slices.Clone(input.WorkflowIDs)
	slices.Sort(workflows)
	byID := indexBy(catalog.fields, func(field CrossSpaceSyncField) string { return field.ID })
	fields := make([]CrossSpaceSyncField, 0, len(input.FieldIDs))
	for _, id := range input.FieldIDs {
		field, ok := byID[id]
		if !ok {
			return nil, nil, invalidGrant
		}
		field.Options = slices.Clone(field.Options)
		slices.SortFunc(field.Options, func(a, b Option) int { return cmp.Compare(a.ID, b.ID) })
		fields = append(fields, field)
	}
	slices.SortFunc(fields, func(a, b CrossSpaceSyncField) int { return cmp.Compare(a.ID, b.ID) })
	return workflows, fields, nil
}

func crossSpaceSyncGrantCurrent(grant CrossSpaceSyncGrant, catalog crossSpaceSyncCatalog) bool {
	if !grant.Enabled || len(grant.WorkflowIDs) == 0 || len(grant.Fields) == 0 {
		return false
	}
	for _, id := range grant.WorkflowIDs {
		if !slices.ContainsFunc(catalog.workflows, func(workflow CrossSpaceSyncWorkflow) bool { return workflow.ID == id }) {
			return false
		}
	}
	byID := indexBy(catalog.fields, func(field CrossSpaceSyncField) string { return field.ID })
	for _, consented := range grant.Fields {
		current, ok := byID[consented.ID]
		if !ok || current.Kind != consented.Kind {
			return false
		}
		for _, option := range consented.Options {
			if !slices.ContainsFunc(current.Options, func(candidate Option) bool { return candidate.ID == option.ID }) {
				return false
			}
		}
	}
	return true
}

func normalizeCrossSpaceSyncMappings(input []CrossSpaceSyncFieldMapping) ([]CrossSpaceSyncFieldMapping, error) {
	if len(input) == 0 {
		return nil, nil
	}
	invalidMappings := invalid("invalid_cross_space_sync_mappings", "请提供有效且不重复的同步映射和选项标识")
	if len(input) > 80 {
		return nil, invalidMappings
	}
	sourceIDs, targetIDs := make(map[string]bool, len(input)), make(map[string]bool, len(input))
	result := make([]CrossSpaceSyncFieldMapping, 0, len(input))
	for _, mapping := range input {
		if !configIdentifier.MatchString(mapping.SourceFieldID) || !configIdentifier.MatchString(mapping.TargetFieldID) ||
			sourceIDs[mapping.SourceFieldID] || targetIDs[mapping.TargetFieldID] {
			return nil, invalidMappings
		}
		for source, target := range mapping.Options {
			if !configIdentifier.MatchString(source) || !configIdentifier.MatchString(target) {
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

func crossSpaceSyncMappingsValid(mappings []CrossSpaceSyncFieldMapping, sourceFields, targetFields []CrossSpaceSyncField) bool {
	sources := indexBy(sourceFields, func(field CrossSpaceSyncField) string { return field.ID })
	targets := indexBy(targetFields, func(field CrossSpaceSyncField) string { return field.ID })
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
				if !ok || !slices.ContainsFunc(target.Options, func(candidate Option) bool { return candidate.ID == targetOption }) {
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
func projectCrossSpaceSyncMappings(mappings []CrossSpaceSyncFieldMapping, sourceFields []CrossSpaceSyncField) []CrossSpaceSyncFieldMapping {
	sources := indexBy(sourceFields, func(field CrossSpaceSyncField) string { return field.ID })
	var result []CrossSpaceSyncFieldMapping
	for _, mapping := range mappings {
		source, ok := sources[mapping.SourceFieldID]
		if !ok {
			continue
		}
		authorized := true
		for sourceOption := range mapping.Options {
			if !slices.ContainsFunc(source.Options, func(option Option) bool { return option.ID == sourceOption }) {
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
