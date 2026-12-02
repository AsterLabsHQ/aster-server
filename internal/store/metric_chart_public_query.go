package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
)

const maxMetricSnapshotRecords = 10000

type metricSnapshotProof struct {
	ProjectIDs   []string                `json:"projectIds"`
	Fields       []metricSnapshotField   `json:"fields"`
	Records      []metricSnapshotRecord  `json:"records"`
	Nodes        []metricSnapshotNode    `json:"nodes"`
	FixedMembers []PanoramaViewRecordRef `json:"fixedMembers"`
}

type metricSnapshotField struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
	FieldID   string `json:"fieldId"`
}

type metricSnapshotRecord struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
	RecordID  string `json:"recordId"`
}

type metricSnapshotNode struct {
	ProjectID     string `json:"projectId"`
	RecordID      string `json:"recordId"`
	FlowRevision  int64  `json:"flowRevision"`
	FlowKey       string `json:"flowKey"`
	WorkflowEpoch int64  `json:"workflowEpoch"`
	NodeID        string `json:"nodeId"`
}

type metricSnapshotPlanScope struct {
	tenantID string
	proof    metricSnapshotProof
	prepared bool
}

func authorizeMetricSnapshotPlan(plan *panoramaMetricPlan, tenantID string, projectIDs []string) {
	projects := slices.Clone(projectIDs)
	slices.Sort(projects)
	plan.publicMetricScope = &metricSnapshotPlanScope{tenantID: tenantID, proof: metricSnapshotProof{
		ProjectIDs: sliceOrEmpty(slices.Compact(projects)),
	}}
}

func metricSnapshotRequiresPublicQuery() error {
	return invalid("metric_snapshot_requires_public_query", "快照只支持公共可读的工作项、字段和节点指标")
}

func metricSnapshotProofLimit() error {
	return invalid("metric_snapshot_proof_limit", "快照最多记录 10000 条参与统计的工作项，请缩小查询范围")
}

// New public aggregates select active work items.
func metricPublicRecordVisibilitySQL(record string) string {
	return `(` + record + `.archived_at IS NULL AND ` + metricSnapshotRecordVisibilitySQL(record) + `)`
}

// A historical result can still use an archived item while its public read
// access holds. Removing an item from ordinary reads invalidates that proof.
func metricSnapshotRecordVisibilitySQL(record string) string {
	return `(` + record + `.deleted_at IS NULL
		AND EXISTS (SELECT 1 FROM entity_types snapshot_kind
			WHERE (snapshot_kind.tenant_id,snapshot_kind.project_id,snapshot_kind.id)=(` + record + `.tenant_id,` + record + `.project_id,` + record + `.type_id)
			AND snapshot_kind.visibility='project' AND cardinality(snapshot_kind.read_group_ids)=0
			AND ` + recordAudienceSQL(record, "snapshot_kind", "NULL::text") + `))`
}

func preparePublicMetricPlan(ctx context.Context, tx *sql.Tx, authorized panoramaMetricPlan) (panoramaMetricPlan, error) {
	bound := authorized.publicMetricScope
	input := authorized.input
	if bound == nil || bound.tenantID == "" ||
		(input.Object != "" && input.Object != panoramaMetricObjectNode && input.Object != panoramaMetricObjectSubtask) ||
		len(input.TeamIDs) != 0 || input.ActualDateRange != nil ||
		(input.Object != "" && slices.Contains(authorized.columnIDs, panoramaMetricActualMinutes)) {
		return panoramaMetricPlan{}, metricSnapshotRequiresPublicQuery()
	}
	actor := Principal{TenantID: bound.tenantID}
	proof := metricSnapshotProof{ProjectIDs: slices.Clone(bound.proof.ProjectIDs)}
	fields := make(map[metricSnapshotField]bool)
	plan := authorized
	plan.sources = slices.Clone(authorized.sources)
	for i := range plan.sources {
		source := &plan.sources[i]
		projectID := source.source.ProjectID
		if source.access.actor.TenantID != actor.TenantID || !slices.Contains(proof.ProjectIDs, projectID) {
			return panoramaMetricPlan{}, metricSnapshotRequiresPublicQuery()
		}
		if err := provePublicMetricSourceFields(ctx, tx, actor.TenantID, *source, plan, fields); err != nil {
			return panoramaMetricPlan{}, err
		}
		source.access = newRecordAccess(tx, actor, projectID)
		source.access.publicMetricRead = true
	}
	if err := provePublicMetricDetailScope(ctx, tx, actor.TenantID, plan.detailMetricScope, &proof, fields); err != nil {
		return panoramaMetricPlan{}, err
	}
	for i := range plan.sources {
		source := &plan.sources[i]
		if criteria := source.projectViewCriteria; criteria != nil {
			source.projectViewCriteria = &projectViewMetricCriteria{view: criteria.view}
			if _, err := plan.prepareProjectViewSourceCriteria(ctx, source, true); err != nil {
				return panoramaMetricPlan{}, err
			}
		}
	}
	proof.Fields = sortedMetricSnapshotFields(fields)
	plan.publicMetricScope = &metricSnapshotPlanScope{tenantID: actor.TenantID, proof: proof, prepared: true}
	plan.permissionFiltered = true
	return plan, nil
}

func provePublicMetricSourceFields(ctx context.Context, tx *sql.Tx, tenantID string, source panoramaQuerySource,
	plan panoramaMetricPlan, proof map[metricSnapshotField]bool,
) error {
	var requested []string
	if source.source.Filter != nil {
		requested = collectRecordFilterFields(*source.source.Filter, requested)
	}
	viewSearch := false
	if criteria := source.projectViewCriteria; criteria != nil {
		if criteria.view.Filter != nil {
			requested = collectRecordFilterFields(*criteria.view.Filter, requested)
		}
		viewSearch = criteria.view.Search != "" && criteria.view.Search != plan.input.Search
	}
	for _, mapping := range source.mappings {
		if (plan.input.Object == "" && slices.Contains(plan.columnIDs, mapping.id)) ||
			(source.mappedViewFilter != nil && slices.Contains(source.mappedViewFilter.ids, mapping.id)) {
			requested = append(requested, mapping.field.ID)
		}
	}
	if len(requested) == 0 && !viewSearch {
		return nil
	}
	return provePublicMetricFields(ctx, tx, tenantID, source.source.ProjectID, source.source.TypeID, requested, viewSearch, proof)
}

func provePublicMetricFields(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, requested []string,
	viewSearch bool, proof map[metricSnapshotField]bool,
) error {
	fields, err := queryRows(ctx, tx, func(row scanner) (Field, error) {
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
	}, `SELECT id,kind,formula,to_jsonb(read_role_ids),to_jsonb(read_group_ids) FROM field_defs
		WHERE (tenant_id,project_id,type_id)=($1,$2,$3)`, tenantID, projectID, typeID)
	if err != nil {
		return err
	}
	byID := indexBy(fields, func(field Field) string { return field.ID })
	readable := formulaReadabilityWithRollups(byID, func(id string) bool {
		return !byID[id].hasReadRestrictions()
	}, func(formulaRollupRef) bool { return false })
	for _, id := range requested {
		if !readable(id) {
			return metricSnapshotRequiresPublicQuery()
		}
	}
	var register func(string) bool
	register = func(id string) bool {
		key := metricSnapshotField{ProjectID: projectID, TypeID: typeID, FieldID: id}
		if proof[key] {
			return true
		}
		proof[key] = true
		field := byID[id]
		return field.Formula == nil || walkFormulaFields(field.Formula.Expression, register)
	}
	for _, id := range requested {
		register(id)
	}
	if viewSearch {
		// A native view search examines all otherwise-readable stored fields.
		// Keep their access proofs so a later ACL change cannot expose the old search result.
		for _, field := range fields {
			if !field.hasReadRestrictions() && field.Kind != "attachment" && field.Kind != formulaFieldKind {
				register(field.ID)
			}
		}
	}
	return nil
}

func provePublicMetricDetailScope(ctx context.Context, tx *sql.Tx, tenantID string, scope *recordDetailMetricScope,
	proof *metricSnapshotProof, fields map[metricSnapshotField]bool,
) error {
	if scope == nil {
		return nil
	}
	if !slices.Contains(proof.ProjectIDs, scope.ProjectID) {
		return metricSnapshotRequiresPublicQuery()
	}
	proof.Records = append(proof.Records, metricSnapshotRecord{ProjectID: scope.ProjectID, TypeID: scope.TypeID, RecordID: scope.RecordID})
	switch scope.Source.Kind {
	case projectDetailMetricRelation:
		var typeID, fieldID string
		err := tx.QueryRowContext(ctx, `SELECT target_type_id,COALESCE(target_field_id,'') FROM relation_defs
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, tenantID, scope.ProjectID, scope.Source.RelationID).Scan(&typeID, &fieldID)
		if err != nil {
			return err
		}
		if fieldID != "" {
			if err := provePublicMetricFields(ctx, tx, tenantID, scope.ProjectID, typeID, []string{fieldID}, false, fields); err != nil {
				return err
			}
		}
	case projectDetailMetricNodeSubtasks:
		proof.Nodes = append(proof.Nodes, metricSnapshotNode{ProjectID: scope.ProjectID, RecordID: scope.RecordID,
			FlowRevision: scope.FlowRevision, FlowKey: scope.Source.WorkflowID, WorkflowEpoch: scope.WorkflowEpoch, NodeID: scope.Source.NodeID})
	}
	public, err := validateMetricSnapshotPublicProof(ctx, tx, tenantID, *proof)
	if err != nil {
		return err
	}
	if !public {
		return metricSnapshotRequiresPublicQuery()
	}
	return nil
}

func sortedMetricSnapshotFields(fields map[metricSnapshotField]bool) []metricSnapshotField {
	return sliceOrEmpty(slices.SortedFunc(maps.Keys(fields), func(a, b metricSnapshotField) int {
		return slices.Compare([]string{a.ProjectID, a.TypeID, a.FieldID}, []string{b.ProjectID, b.TypeID, b.FieldID})
	}))
}
