package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/crossspacekit"
)

type ProjectCrossSpaceFieldBinding = crossspacekit.ProjectCrossSpaceFieldBinding
type ProjectCrossSpaceField = crossspacekit.ProjectCrossSpaceField
type ProjectCrossSpaceFieldBindingOption = crossspacekit.ProjectCrossSpaceFieldBindingOption
type ProjectCrossSpaceFieldBindings = crossspacekit.ProjectCrossSpaceFieldBindings
type ReplaceProjectCrossSpaceFieldBindingsInput = crossspacekit.ReplaceProjectCrossSpaceFieldBindingsInput

func (s *Store) ProjectCrossSpaceFieldBindings(ctx context.Context, actor Principal, projectID string) (ProjectCrossSpaceFieldBindings, error) {
	if s.crossSpaceConfiguration == nil {
		return ProjectCrossSpaceFieldBindings{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(actor), projectID)
}

func (s *Store) ReplaceProjectCrossSpaceFieldBindings(ctx context.Context, actor Principal, projectID string, input ReplaceProjectCrossSpaceFieldBindingsInput) (ProjectCrossSpaceFieldBindings, error) {
	if s.crossSpaceConfiguration == nil {
		return ProjectCrossSpaceFieldBindings{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(actor), projectID, input)
}

func projectCrossSpaceFields(definition *ProjectDefinition) []ProjectCrossSpaceField {
	fields := []ProjectCrossSpaceField{}
	for _, kind := range definition.Types {
		for _, field := range kind.CrossSpaceFields {
			fields = append(fields, ProjectCrossSpaceField{TypeID: kind.ID, FieldID: field.ID, TypeName: kind.Name, Name: field.Name})
		}
	}
	return fields
}

func crossSpaceFieldBindingOption(projectID string, kind ProjectWorkItemType, field ProjectCrossSpaceFieldDefinition, relation CrossSpaceRelation) (ProjectCrossSpaceFieldBindingOption, bool) {
	return crossspacekit.FieldBindingOption(projectID, kind.ID, kind.WorkflowIDs, field, relation)
}

func loadCrossSpaceFieldBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (ProjectCrossSpaceFieldBindings, error) {
	result := ProjectCrossSpaceFieldBindings{Fields: []ProjectCrossSpaceField{}, Options: []ProjectCrossSpaceFieldBindingOption{}}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_cross_space_field_binding_revisions
		WHERE tenant_id = $1 AND project_id = $2), 0)`, tenantID, projectID).Scan(&result.Revision); err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	bindings, err := queryRows(ctx, tx, func(row scanner) (ProjectCrossSpaceFieldBinding, error) {
		var binding ProjectCrossSpaceFieldBinding
		var scope []byte
		if err := row.Scan(&binding.TypeID, &binding.FieldID, &binding.RelationID, &scope); err != nil {
			return binding, err
		}
		if len(scope) != 0 {
			if err := json.Unmarshal(scope, &binding.CandidateScope); err != nil {
				return binding, err
			}
		}
		return binding, nil
	}, `SELECT type_id, field_id, relation_id, candidate_scope FROM project_cross_space_field_bindings
		WHERE tenant_id = $1 AND project_id = $2 ORDER BY type_id COLLATE "C", field_id COLLATE "C"`, tenantID, projectID)
	result.Bindings = bindings
	return result, err
}

func readCrossSpaceCandidateDefinition(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint) (ProjectDefinition, ProjectWorkItemType, error) {
	if _, _, err := projectAccess(ctx, tx, actor, endpoint.ProjectID, false); err != nil {
		return ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	// Binding writes already hold the relation lock when reading this catalog.
	_, definition, kind, err := readCrossSpaceRelationEndpoint(ctx, tx, actor, endpoint, false)
	return definition, kind, err
}

func unavailableCrossSpaceCandidateDefinition(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && (failure.Code == "space_not_found" || failure.Code == "project_not_found" || failure.Code == "cross_space_relation_definition_not_found" ||
		failure.Code == workItemTypeDisabledCode)
}

func publicCrossSpaceCandidateFields(fields map[string]ProjectField, kind ProjectWorkItemType) []CrossSpaceCandidateField {
	var catalog []CrossSpaceCandidateField
	for _, binding := range kind.FieldBindings {
		field := fields[binding.FieldID]
		if binding.hasReadRestrictions() || (field.Kind != "text" && field.Kind != "select" && field.Kind != "multi_select") {
			continue
		}
		catalog = append(catalog, CrossSpaceCandidateField{ID: field.ID, Name: field.Name, Kind: field.Kind, Options: field.Options})
	}
	return catalog
}

func persistCrossSpaceFieldBindings(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, result ProjectCrossSpaceFieldBindings) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_cross_space_field_binding_revisions (tenant_id, project_id, revision)
		VALUES ($1, $2, $3) ON CONFLICT (tenant_id, project_id) DO UPDATE SET revision = excluded.revision`,
		actor.TenantID, projectID, result.Revision); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_cross_space_field_bindings WHERE tenant_id = $1 AND project_id = $2`, actor.TenantID, projectID); err != nil {
		return err
	}
	payload, err := json.Marshal(result.Bindings)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_cross_space_field_bindings (tenant_id, project_id, type_id, field_id, relation_id, candidate_scope)
		SELECT $1, $2, item->>'typeId', item->>'fieldId', item->>'relationId', item->'candidateScope'
		FROM jsonb_array_elements($3::jsonb) item`, actor.TenantID, projectID, string(payload)); err != nil {
		return err
	}
	return appendEvent(ctx, tx, actor, projectID, "project.cross_space_field_bindings_updated",
		eventResource{Type: "project_cross_space_field_bindings", ID: projectID, Revision: result.Revision},
		map[string]int64{"revision": result.Revision})
}
