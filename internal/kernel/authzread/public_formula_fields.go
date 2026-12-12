package authzread

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"ones.local/backend/internal/kernel/configengine"
	"ones.local/backend/internal/kernel/configmodel"
	kernelformula "ones.local/backend/internal/kernel/formula"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/validate"
)

type PublicFormulaProof struct {
	Fields       map[string]bool
	Rollups      map[kernelformula.RollupRef]bool
	RollupFields []PublicFormulaField
	Relations    []PublicFormulaRelation
}

type PublicFormulaField struct{ TypeID, FieldID string }

type PublicFormulaRelation struct{ RelationID, SourceTypeID, TargetTypeID, SelectorFieldID string }

type publicRollupProof struct {
	definition configmodel.ProjectRollup
	fields     []PublicFormulaField
	relations  []PublicFormulaRelation
}

type publicFormulaField struct {
	kernelformula.FieldSpec
	public bool
}

// ProvePublicFormulaFields verifies that a field and every formula, selector
// or descendant-rollup operand are publicly readable in the current project.
func ProvePublicFormulaFields(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, requested []string) ([]kernelformula.FieldSpec, map[string]PublicFormulaProof, map[string]configmodel.ProjectRollup, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,kind,formula,project_public_field_allows(read_role_ids,read_group_ids)
		FROM field_defs WHERE (tenant_id,project_id,type_id)=($1,$2,$3)`, tenantID, projectID, typeID)
	if err != nil {
		return nil, nil, nil, err
	}
	fields, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (publicFormulaField, error) {
		var field publicFormulaField
		var raw []byte
		if err := row.Scan(&field.ID, &field.Kind, &raw, &field.public); err != nil {
			return publicFormulaField{}, err
		}
		if len(raw) != 0 {
			if err := json.Unmarshal(raw, &field.Formula); err != nil {
				return publicFormulaField{}, err
			}
		}
		return field, nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	specs := make([]kernelformula.FieldSpec, len(fields))
	public := make(map[string]bool, len(fields))
	for i, field := range fields {
		specs[i], public[field.ID] = field.FieldSpec, field.public
	}
	byID := validate.IndexBy(specs, func(field kernelformula.FieldSpec) string { return field.ID })
	canRead := func(id string) bool { return public[id] }
	refs := kernelformula.ReadableRollupRefs(specs, canRead, &requested)
	evidence, err := provePublicFormulaRollups(ctx, tx, tenantID, projectID, typeID, refs)
	if err != nil {
		return nil, nil, nil, err
	}
	readable := kernelformula.ReadabilityWithRollups(byID, canRead, func(ref kernelformula.RollupRef) bool {
		_, allowed := evidence[ref.ID]
		return allowed
	})
	proofs := make(map[string]PublicFormulaProof, len(requested))
	rollups := make(map[string]configmodel.ProjectRollup, len(evidence))
	for _, id := range requested {
		if readable(id) {
			proof := tracePublicFormula(id, byID)
			for ref := range proof.Rollups {
				evidence := evidence[ref.ID]
				proof.RollupFields = append(proof.RollupFields, evidence.fields...)
				proof.Relations = append(proof.Relations, evidence.relations...)
				rollups[ref.ID] = evidence.definition
			}
			proofs[id] = proof
		}
	}
	return specs, proofs, rollups, nil
}

func tracePublicFormula(id string, fields map[string]kernelformula.FieldSpec) PublicFormulaProof {
	proof := PublicFormulaProof{Fields: make(map[string]bool), Rollups: make(map[kernelformula.RollupRef]bool)}
	var visit func(string) bool
	visit = func(id string) bool {
		if proof.Fields[id] {
			return true
		}
		proof.Fields[id] = true
		if formula := fields[id].Formula; formula != nil {
			kernelformula.WalkFields(formula.Expression, visit)
			kernelformula.WalkRollups(formula.Expression, func(ref kernelformula.RollupRef) bool {
				proof.Rollups[ref] = true
				return true
			})
		}
		return true
	}
	visit(id)
	return proof
}

func provePublicFormulaRollups(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, refs map[kernelformula.RollupRef]bool) (map[string]publicRollupProof, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT r.definition FROM active_projects p JOIN project_config_revisions r
		ON (r.tenant_id,r.project_id,r.revision)=(p.tenant_id,p.id,p.current_config_revision)
		WHERE (p.tenant_id,p.id)=($1,$2)`, tenantID, projectID).Scan(&raw); err != nil {
		return nil, err
	}
	var definition configmodel.ProjectDefinition
	if err := json.Unmarshal(raw, &definition); err != nil {
		return nil, err
	}
	wanted := make(map[string]bool, len(refs))
	for ref := range refs {
		wanted[ref.ID] = true
	}
	types := validate.IndexBy(definition.Types, func(kind configmodel.ProjectWorkItemType) string { return kind.ID })
	relations := validate.IndexBy(definition.Relations, func(relation configmodel.Relation) string { return relation.ID })
	result := make(map[string]publicRollupProof, len(wanted))
	for _, rollup := range definition.Rollups {
		if !wanted[rollup.ID] || rollup.SourceTypeID != typeID {
			continue
		}
		proof, ok := publicRollupCoordinates(rollup, types, relations)
		if !ok {
			continue
		}
		allowed, err := verifyPublicRollupFields(ctx, tx, tenantID, projectID, proof.fields)
		if err != nil {
			return nil, err
		}
		if allowed {
			result[rollup.ID] = proof
		}
	}
	return result, nil
}

func publicRollupCoordinates(rollup configmodel.ProjectRollup, types map[string]configmodel.ProjectWorkItemType, relations map[string]configmodel.Relation) (publicRollupProof, bool) {
	if !slices.ContainsFunc(rollup.Path, func(hop configmodel.ProjectRollupHop) bool { return hop.Kind == rollupDescendantsHop }) ||
		slices.ContainsFunc(rollup.Path, func(hop configmodel.ProjectRollupHop) bool { return hop.Kind == rollupChildrenHop }) {
		return publicRollupProof{}, false
	}
	terminal, err := configengine.RollupTerminalTypes(rollup, types, relations)
	if err != nil {
		return publicRollupProof{}, false
	}
	fields := make(map[PublicFormulaField]bool)
	proof := publicRollupProof{definition: rollup}
	for _, hop := range rollup.Path {
		if hop.Kind == rollupDescendantsHop {
			continue
		}
		relation := relations[hop.RelationID]
		proof.relations = append(proof.relations, PublicFormulaRelation{relation.ID, relation.SourceTypeID, relation.TargetTypeID, relation.TargetFieldID})
		if relation.TargetFieldID != "" {
			fields[PublicFormulaField{relation.TargetTypeID, relation.TargetFieldID}] = true
		}
	}
	if rollup.Operation == rollupSum {
		for id := range terminal {
			fields[PublicFormulaField{id, rollup.FieldID}] = true
		}
	}
	proof.fields = slices.Collect(maps.Keys(fields))
	return proof, true
}

func verifyPublicRollupFields(ctx context.Context, tx *sql.Tx, tenantID, projectID string, fields []PublicFormulaField) (bool, error) {
	if len(fields) == 0 {
		return true, nil
	}
	types, ids := make([]string, len(fields)), make([]string, len(fields))
	for i, field := range fields {
		types[i], ids[i] = field.TypeID, field.FieldID
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT count(*)=cardinality($4::text[])
		FROM unnest($3::text[],$4::text[]) picked(type_id,field_id)
		JOIN field_defs f ON (f.tenant_id,f.project_id,f.type_id,f.id)=($1,$2,picked.type_id,picked.field_id)
		WHERE project_public_field_allows(f.read_role_ids,f.read_group_ids)`, tenantID, projectID, types, ids).Scan(&allowed)
	return allowed, err
}
