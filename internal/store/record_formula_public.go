package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"ones.local/backend/internal/definitionkit/configengine"
)

type publicFormulaFieldProof struct {
	fields    map[metricSnapshotField]bool
	relations map[metricSnapshotRelation]bool
	rollups   bool
}

// Public outputs admit ordinary scalar formulas where already supported and
// require a separate path proof for every rollup dependency.
func loadPublicFormulaFieldProofs(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string,
	requested []string,
) ([]Field, map[string]publicFormulaFieldProof, error) {
	fields, err := queryRows(ctx, tx, scanPublicFormulaField, `SELECT id,kind,formula,to_jsonb(read_role_ids),to_jsonb(read_group_ids)
		FROM field_defs WHERE (tenant_id,project_id,type_id)=($1,$2,$3)`, tenantID, projectID, typeID)
	if err != nil {
		return nil, nil, err
	}
	byID := indexBy(fields, func(field Field) string { return field.ID })
	publicField := func(id string) bool { return !byID[id].HasReadRestrictions() }
	refs := readableFormulaRollupRefs(fields, &requested, publicField)
	rollupProofs, err := loadPublicFormulaRollupProofs(ctx, tx, tenantID, projectID, typeID, refs)
	if err != nil {
		return nil, nil, err
	}
	readable := formulaReadabilityWithRollups(byID, publicField, func(ref formulaRollupRef) bool {
		_, exists := rollupProofs[ref.ID]
		return exists
	})
	proofs := make(map[string]publicFormulaFieldProof, len(requested))
	for _, id := range requested {
		if readable(id) {
			proofs[id] = publicFormulaProof(id, projectID, typeID, byID, rollupProofs)
		}
	}
	return fields, proofs, nil
}

func scanPublicFormulaField(row scanner) (Field, error) {
	var field Field
	var formula, roles, groups []byte
	if err := row.Scan(&field.ID, &field.Kind, &formula, &roles, &groups); err != nil {
		return Field{}, err
	}
	if len(formula) != 0 {
		if err := json.Unmarshal(formula, &field.Formula); err != nil {
			return Field{}, err
		}
	}
	if err := json.Unmarshal(roles, &field.ReadRoleIDs); err != nil {
		return Field{}, err
	}
	return field, json.Unmarshal(groups, &field.ReadGroupIDs)
}

func publicFormulaProof(id, projectID, typeID string, fields map[string]Field,
	rollups map[string]publicFormulaFieldProof,
) publicFormulaFieldProof {
	proof := publicFormulaFieldProof{fields: make(map[metricSnapshotField]bool), relations: make(map[metricSnapshotRelation]bool)}
	var register func(string) bool
	register = func(id string) bool {
		key := metricSnapshotField{ProjectID: projectID, TypeID: typeID, FieldID: id}
		if proof.fields[key] {
			return true
		}
		proof.fields[key] = true
		if formula := fields[id].Formula; formula != nil {
			walkFormulaFields(formula.Expression, register)
			walkFormulaRollups(formula.Expression, func(ref formulaRollupRef) bool {
				evidence := rollups[ref.ID]
				proof.rollups = true
				maps.Copy(proof.fields, evidence.fields)
				maps.Copy(proof.relations, evidence.relations)
				return true
			})
		}
		return true
	}
	register(id)
	return proof
}

func loadPublicFormulaRollupProofs(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string,
	refs map[formulaRollupRef]bool,
) (map[string]publicFormulaFieldProof, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision,0) FROM active_projects WHERE (tenant_id,id)=($1,$2)`,
		tenantID, projectID).Scan(&revision)
	if err != nil {
		return nil, err
	}
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
	if err != nil {
		return nil, err
	}
	wanted := make(map[string]bool, len(refs))
	for ref := range refs {
		wanted[ref.ID] = true
	}
	types := indexBy(definition.Types, func(kind ProjectWorkItemType) string { return kind.ID })
	relations := indexBy(definition.Relations, func(relation Relation) string { return relation.ID })
	result := make(map[string]publicFormulaFieldProof, len(wanted))
	for _, rollup := range definition.Rollups {
		if !wanted[rollup.ID] || rollup.SourceTypeID != typeID {
			continue
		}
		proof, ok := publicFormulaRollupProof(projectID, rollup, types, relations)
		if !ok {
			continue
		}
		allowed, err := validateMetricSnapshotFields(ctx, tx, tenantID, slices.Collect(maps.Keys(proof.fields)))
		if err != nil {
			return nil, err
		}
		if allowed {
			result[rollup.ID] = proof
		}
	}
	return result, nil
}

func publicFormulaRollupProof(projectID string, rollup ProjectRollup, types map[string]ProjectWorkItemType,
	relations map[string]Relation,
) (publicFormulaFieldProof, bool) {
	if !slices.ContainsFunc(rollup.Path, func(hop ProjectRollupHop) bool { return hop.Kind == rollupDescendantsHop }) ||
		slices.ContainsFunc(rollup.Path, func(hop ProjectRollupHop) bool { return hop.Kind == rollupChildrenHop }) {
		return publicFormulaFieldProof{}, false
	}
	terminal, err := configengine.RollupTerminalTypes(rollup, types, relations)
	if err != nil {
		return publicFormulaFieldProof{}, false
	}
	proof := publicFormulaFieldProof{fields: make(map[metricSnapshotField]bool), relations: make(map[metricSnapshotRelation]bool)}
	for _, hop := range rollup.Path {
		if hop.Kind == rollupDescendantsHop {
			continue
		}
		relation := relations[hop.RelationID]
		proof.relations[metricSnapshotRelation{ProjectID: projectID, RelationID: relation.ID, SourceTypeID: relation.SourceTypeID,
			TargetTypeID: relation.TargetTypeID, SelectorFieldID: relation.TargetFieldID}] = true
		if relation.TargetFieldID != "" {
			proof.fields[metricSnapshotField{ProjectID: projectID, TypeID: relation.TargetTypeID, FieldID: relation.TargetFieldID}] = true
		}
	}
	if rollup.Operation == rollupSum {
		for id := range terminal {
			proof.fields[metricSnapshotField{ProjectID: projectID, TypeID: id, FieldID: rollup.FieldID}] = true
		}
	}
	return proof, true
}
