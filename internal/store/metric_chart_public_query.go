package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

const maxMetricSnapshotRecords = 10000

type metricSnapshotProof struct {
	ProjectIDs   []string                 `json:"projectIds"`
	Fields       []metricSnapshotField    `json:"fields"`
	Relations    []metricSnapshotRelation `json:"relations,omitempty"`
	Records      []metricSnapshotRecord   `json:"records"`
	Nodes        []metricSnapshotNode     `json:"nodes"`
	FixedMembers []PanoramaViewRecordRef  `json:"fixedMembers"`
}

type metricSnapshotField struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
	FieldID   string `json:"fieldId"`
}

type metricSnapshotRelation struct {
	ProjectID       string `json:"projectId"`
	RelationID      string `json:"relationId"`
	SourceTypeID    string `json:"sourceTypeId"`
	TargetTypeID    string `json:"targetTypeId"`
	SelectorFieldID string `json:"selectorFieldId"`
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
	tenantID      string
	proof         metricSnapshotProof
	rollupRecords map[metricSnapshotRollupRecord]bool
	prepared      bool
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
	return publicRecordVisibilitySQL(record, recordLifecycleActive)
}

// A historical result can still use an archived item while its public read
// access holds. Removing an item from ordinary reads invalidates that proof.
func metricSnapshotRecordVisibilitySQL(record string) string {
	return publicRecordVisibilitySQL(record, recordLifecycleNotDeleted)
}

func preparePublicMetricPlan(ctx context.Context, tx *sql.Tx, authorized panoramaMetricPlan, captureProof bool) (panoramaMetricPlan, error) {
	bound := authorized.publicMetricScope
	input := authorized.input
	if bound == nil || bound.tenantID == "" || authorized.projectViewCriteriaAudience == projectViewCriteriaAdmins ||
		(input.Object != "" && input.Object != panoramaMetricObjectNode && input.Object != panoramaMetricObjectSubtask) ||
		len(input.TeamIDs) != 0 || input.ActualDateRange != nil ||
		(input.Object != "" && slices.Contains(authorized.columnIDs, panoramaMetricActualMinutes)) {
		return panoramaMetricPlan{}, metricSnapshotRequiresPublicQuery()
	}
	actor := Principal{TenantID: bound.tenantID}
	scope := &metricSnapshotPlanScope{tenantID: actor.TenantID, proof: metricSnapshotProof{ProjectIDs: slices.Clone(bound.proof.ProjectIDs)}}
	if captureProof {
		scope.rollupRecords = make(map[metricSnapshotRollupRecord]bool)
	}
	fields := make(map[metricSnapshotField]bool)
	relations := make(map[metricSnapshotRelation]bool)
	plan := authorized
	plan.sources = slices.Clone(authorized.sources)
	for i := range plan.sources {
		source := &plan.sources[i]
		projectID := source.source.ProjectID
		if source.access.actor.TenantID != actor.TenantID || !slices.Contains(scope.proof.ProjectIDs, projectID) {
			return panoramaMetricPlan{}, metricSnapshotRequiresPublicQuery()
		}
		if err := provePublicMetricSourceFields(ctx, tx, actor.TenantID, *source, plan, fields, relations); err != nil {
			return panoramaMetricPlan{}, err
		}
		source.access = newRecordAccess(tx, actor, projectID)
		source.access.publicMetricRead = true
		if captureProof {
			source.access.rollupProof = func(_ ProjectRollup, result calculatedRecordRollup) error {
				return scope.captureRollupRecords(projectID, result)
			}
		}
	}
	if err := provePublicMetricDetailScope(ctx, tx, actor.TenantID, plan.detailMetricScope, &scope.proof, fields, relations); err != nil {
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
	scope.proof.Fields = sortedMetricSnapshotFields(fields)
	scope.proof.Relations = slices.SortedFunc(maps.Keys(relations), func(a, b metricSnapshotRelation) int {
		return slices.Compare([]string{a.ProjectID, a.RelationID}, []string{b.ProjectID, b.RelationID})
	})
	scope.prepared = true
	plan.publicMetricScope = scope
	plan.permissionFiltered = true
	return plan, nil
}

func provePublicMetricSourceFields(ctx context.Context, tx *sql.Tx, tenantID string, source panoramaQuerySource,
	plan panoramaMetricPlan, fields map[metricSnapshotField]bool, relations map[metricSnapshotRelation]bool,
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
	return provePublicMetricFields(ctx, tx, tenantID, source.source.ProjectID, source.source.TypeID, requested, viewSearch, fields, relations)
}

func provePublicMetricFields(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, requested []string,
	viewSearch bool, fieldEvidence map[metricSnapshotField]bool, relationEvidence map[metricSnapshotRelation]bool,
) error {
	fields, proofs, err := loadPublicFormulaFieldProofs(ctx, tx, tenantID, projectID, typeID, requested)
	if err != nil {
		return err
	}
	for _, id := range requested {
		proof, allowed := proofs[id]
		if !allowed {
			return metricSnapshotRequiresPublicQuery()
		}
		maps.Copy(fieldEvidence, proof.fields)
		maps.Copy(relationEvidence, proof.relations)
	}
	if viewSearch {
		// A native view search examines all otherwise-readable stored fields.
		// Keep their access proofs so a later ACL change cannot expose the old search result.
		for _, field := range fields {
			if !field.hasReadRestrictions() && field.Kind != "attachment" && field.Kind != formulaFieldKind {
				fieldEvidence[metricSnapshotField{ProjectID: projectID, TypeID: typeID, FieldID: field.ID}] = true
			}
		}
	}
	return nil
}

func provePublicMetricDetailScope(ctx context.Context, tx *sql.Tx, tenantID string, scope *recordDetailMetricScope,
	proof *metricSnapshotProof, fields map[metricSnapshotField]bool, relations map[metricSnapshotRelation]bool,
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
			if err := provePublicMetricFields(ctx, tx, tenantID, scope.ProjectID, typeID, []string{fieldID}, false, fields, relations); err != nil {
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
