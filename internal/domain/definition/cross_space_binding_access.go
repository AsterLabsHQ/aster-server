package definition

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"ones.local/backend/internal/contracts/crossspacecontract"
)

// CrossSpaceBindingAccess binds access to published definitions and space directories.
func CrossSpaceBindingAccess() crossspacecontract.BindingCollaborators {
	return crossspacecontract.BindingCollaborators{
		LockTenantDirectory:     lockCrossSpaceTenantDirectory,
		RequireConfigAdmin:      requireCrossSpaceConfigAdmin,
		LoadFieldBindingTypes:   loadProjectFieldBindingTypes,
		ReadPublicCandidateType: readPublicFieldCandidateType,
		ReadCandidateSpaceName: func(ctx context.Context, tx *sql.Tx, actor crossspacecontract.Actor, spaceID string) (string, error) {
			space, err := crossSpaceCandidateSpace(ctx, tx, actor, spaceID)
			return space.Name, err
		},
		ValidateBusinessLines: validateCrossSpaceCandidateBusinessLines,
	}
}

func loadProjectFieldBindingTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]crossspacecontract.FieldBindingType, error) {
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
	if err != nil {
		return nil, err
	}
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	types := make([]crossspacecontract.FieldBindingType, len(definition.Types))
	for i, kind := range definition.Types {
		types[i] = fieldBindingType(fields, kind)
	}
	return types, nil
}

func readPublicFieldCandidateType(ctx context.Context, tx *sql.Tx, actor crossspacecontract.Actor, endpoint crossspacecontract.CrossSpaceRelationEndpoint) (crossspacecontract.FieldBindingType, error) {
	subject, err := crossSpaceDefinitionActor(actor)
	if err != nil {
		return crossspacecontract.FieldBindingType{}, err
	}
	if _, _, err := projectAccess(ctx, tx, subject, endpoint.ProjectID, false); err != nil {
		return crossspacecontract.FieldBindingType{}, err
	}
	// Binding writes hold the relation lock when reading the peer catalog.
	_, definition, kind, err := readCrossSpaceRelationEndpoint(ctx, tx, actor, endpoint, false)
	if err != nil {
		return crossspacecontract.FieldBindingType{}, err
	}
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	return fieldBindingType(fields, kind), nil
}

func fieldBindingType(fields map[string]ProjectField, kind ProjectWorkItemType) crossspacecontract.FieldBindingType {
	result := crossspacecontract.FieldBindingType{
		ID: kind.ID, Name: kind.Name, Disabled: kind.Disabled, WorkflowIDs: kind.WorkflowIDs, Fields: kind.CrossSpaceFields,
	}
	for _, binding := range kind.FieldBindings {
		field := fields[binding.FieldID]
		if binding.HasReadRestrictions() || (field.Kind != "text" && field.Kind != "select" && field.Kind != "multi_select") {
			continue
		}
		result.PublicCandidateFields = append(result.PublicCandidateFields, crossspacecontract.CrossSpaceCandidateField{
			ID: field.ID, Name: field.Name, Kind: field.Kind, Options: field.Options,
		})
	}
	return result
}

func validateCrossSpaceCandidateBusinessLines(ctx context.Context, tx *sql.Tx, tenantID, projectID string, bindings []crossspacecontract.ProjectCrossSpaceFieldBinding) error {
	lineIDs := make(map[string]bool)
	for _, binding := range bindings {
		if binding.CandidateScope != nil {
			for _, rule := range binding.CandidateScope.ByBusinessLine {
				lineIDs[rule.BusinessLineID] = true
			}
		}
	}
	if len(lineIDs) == 0 {
		return nil
	}
	var count int
	// The directory retains inactive IDs that still identify historical work items.
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM active_projects p JOIN space_business_lines line
		ON (line.tenant_id, line.space_id) = (p.tenant_id, p.space_id)
		WHERE (p.tenant_id, p.id) = ($1, $2) AND line.id = ANY($3::text[])`,
		tenantID, projectID, slices.Collect(maps.Keys(lineIDs))).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(lineIDs) {
		return crossspacecontract.InvalidCandidateScope("请选择所属空间的业务线")
	}
	return nil
}
