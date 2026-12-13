package definition

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

// CrossSpaceBindingAccess binds access to published definitions and space directories.
func CrossSpaceBindingAccess() crossspacetx.BindingCollaborators {
	return crossspacetx.BindingCollaborators{
		LockTenantDirectory:     lockCrossSpaceTenantDirectory,
		RequireConfigAdmin:      requireCrossSpaceConfigAdmin,
		LoadFieldBindingTypes:   loadProjectFieldBindingTypes,
		ReadPublicCandidateType: readPublicFieldCandidateType,
		ReadCandidateSpaceName: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, spaceID string) (string, error) {
			space, err := crossSpaceCandidateSpace(ctx, tx, actor, spaceID)
			return space.Name, err
		},
		ValidateBusinessLines: validateCrossSpaceCandidateBusinessLines,
	}
}

func loadProjectFieldBindingTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]crossspacemodel.FieldBindingType, error) {
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
	if err != nil {
		return nil, err
	}
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	types := make([]crossspacemodel.FieldBindingType, len(definition.Types))
	for i, kind := range definition.Types {
		types[i] = fieldBindingType(fields, kind)
	}
	return types, nil
}

func readPublicFieldCandidateType(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, endpoint crossspacemodel.CrossSpaceRelationEndpoint) (crossspacemodel.FieldBindingType, error) {
	subject, err := crossSpaceDefinitionActor(actor)
	if err != nil {
		return crossspacemodel.FieldBindingType{}, err
	}
	if _, _, err := projectAccess(ctx, tx, subject, endpoint.ProjectID, false); err != nil {
		return crossspacemodel.FieldBindingType{}, err
	}
	// Binding writes hold the relation lock when reading the peer catalog.
	_, definition, kind, err := readCrossSpaceRelationEndpoint(ctx, tx, actor, endpoint, false)
	if err != nil {
		return crossspacemodel.FieldBindingType{}, err
	}
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	return fieldBindingType(fields, kind), nil
}

func fieldBindingType(fields map[string]ProjectField, kind ProjectWorkItemType) crossspacemodel.FieldBindingType {
	result := crossspacemodel.FieldBindingType{
		ID: kind.ID, Name: kind.Name, Disabled: kind.Disabled, WorkflowIDs: kind.WorkflowIDs, Fields: kind.CrossSpaceFields,
	}
	for _, binding := range kind.FieldBindings {
		field := fields[binding.FieldID]
		if binding.HasReadRestrictions() || (field.Kind != "text" && field.Kind != "select" && field.Kind != "multi_select") {
			continue
		}
		result.PublicCandidateFields = append(result.PublicCandidateFields, crossspacemodel.CrossSpaceCandidateField{
			ID: field.ID, Name: field.Name, Kind: field.Kind, Options: field.Options,
		})
	}
	return result
}

func validateCrossSpaceCandidateBusinessLines(ctx context.Context, tx *sql.Tx, tenantID, projectID string, bindings []crossspacemodel.ProjectCrossSpaceFieldBinding) error {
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
		return crossspacemodel.InvalidCandidateScope("请选择所属空间的业务线")
	}
	return nil
}
