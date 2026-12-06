package store

import (
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/crossspacekit"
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
			catalog.fields = append(catalog.fields, CrossSpaceSyncField{ID: field.ID, Name: field.Name, Kind: field.Kind, Options: crossSpaceSyncOptions(field.Options)})
		}
	}
	return catalog, nil
}

func crossSpaceSyncOptions(options []Option) []CrossSpaceSyncOption {
	if options == nil {
		return nil
	}
	result := make([]CrossSpaceSyncOption, 0, len(options))
	for _, option := range options {
		result = append(result, CrossSpaceSyncOption(option))
	}
	return result
}

func (catalog crossSpaceSyncCatalog) value() crossspacekit.SyncCatalog {
	return crossspacekit.SyncCatalog{Revision: catalog.revision, Fields: catalog.fields, Workflows: catalog.workflows}
}

func crossSpaceSyncGrantCurrent(grant CrossSpaceSyncGrant, catalog crossSpaceSyncCatalog) bool {
	return crossspacekit.CrossSpaceSyncGrantCurrent(grant, catalog.value())
}

func crossSpaceSyncMappingsValid(mappings []CrossSpaceSyncFieldMapping, sourceFields, targetFields []CrossSpaceSyncField) bool {
	return crossspacekit.CrossSpaceSyncMappingsValid(mappings, sourceFields, targetFields)
}
