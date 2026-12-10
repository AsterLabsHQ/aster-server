package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/platform/validate"
)

// Refresh callers use one repeatable-read transaction for the public plan,
// aggregate rows and evidence. The evidence and aggregate share the same
// candidate parts, including the chart's global predicate.
func capturePublicMetricResult(ctx context.Context, tx *sql.Tx, plan panoramaMetricPlan) (metricResult[int64], metricSnapshotProof, error) {
	bound := plan.publicMetricScope
	if bound == nil || !bound.prepared {
		return metricResult[int64]{}, metricSnapshotProof{}, metricSnapshotRequiresPublicQuery()
	}
	objects, err := plan.loadMetricCandidateObjects(ctx, tx, Principal{TenantID: bound.tenantID})
	if err != nil {
		return metricResult[int64]{}, metricSnapshotProof{}, err
	}
	result, err := queryMetricCandidateBuckets(ctx, tx, int64(0), plan, objects)
	if err != nil {
		return metricResult[int64]{}, metricSnapshotProof{}, err
	}
	proof, err := captureMetricSnapshotProof(ctx, tx, plan, objects)
	if err != nil {
		return metricResult[int64]{}, metricSnapshotProof{}, err
	}
	return result, proof, nil
}

type metricSnapshotCandidate struct {
	record      metricSnapshotRecord
	parentID    string
	nodeID      string
	sourceIndex int
}

type metricSnapshotRollupRecord struct {
	projectID string
	recordID  string
}

func (scope *metricSnapshotPlanScope) captureRollupRecords(projectID string, result calculatedRecordRollup) error {
	if result.overflow || result.evidenceOverflow {
		return metricSnapshotProofLimit()
	}
	if result.withheld || result.traversedIDs == nil {
		return metricSnapshotRequiresPublicQuery()
	}
	// The origin is evidence even when the rollup is empty or the resulting
	// formula excludes it from the chart.
	scope.rollupRecords[metricSnapshotRollupRecord{projectID, result.id}] = true
	for _, id := range result.traversedIDs {
		scope.rollupRecords[metricSnapshotRollupRecord{projectID, id}] = true
	}
	if len(scope.rollupRecords) > maxMetricSnapshotRecords {
		return metricSnapshotProofLimit()
	}
	return nil
}

func readMetricSnapshotRollupRecords(ctx context.Context, tx *sql.Tx, scope *metricSnapshotPlanScope) ([]metricSnapshotRecord, error) {
	if len(scope.rollupRecords) == 0 {
		return nil, nil
	}
	projects, ids := make([]string, 0, len(scope.rollupRecords)), make([]string, 0, len(scope.rollupRecords))
	for record := range scope.rollupRecords {
		projects, ids = append(projects, record.projectID), append(ids, record.recordID)
	}
	records, err := queryRows(ctx, tx, func(row scanner) (metricSnapshotRecord, error) {
		var record metricSnapshotRecord
		err := row.Scan(&record.ProjectID, &record.TypeID, &record.RecordID)
		return record, err
	}, `SELECT r.project_id,r.type_id,r.id FROM unnest($2::text[],$3::uuid[]) picked(project_id,record_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,picked.project_id,picked.record_id)
		WHERE `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active), scope.tenantID, projects, ids)
	if err == nil && len(records) != len(scope.rollupRecords) {
		return nil, metricSnapshotRequiresPublicQuery()
	}
	return records, err
}

func captureMetricSnapshotProof(ctx context.Context, tx *sql.Tx, plan panoramaMetricPlan, objects []panoramaMetricObjectRow) (metricSnapshotProof, error) {
	bound := plan.publicMetricScope
	proof := bound.proof
	records := make(map[metricSnapshotRecord]bool, len(proof.Records))
	for _, record := range proof.Records {
		records[record] = true
	}
	var nodes []metricSnapshotNode
	fixed := metricSnapshotFixedViewID(plan) != ""
	members := make(map[PanoramaViewRecordRef]bool)
	if len(plan.sources) != 0 {
		candidates, err := readMetricSnapshotCandidates(ctx, tx, plan, objects)
		if err != nil {
			return metricSnapshotProof{}, err
		}
		for _, item := range candidates {
			records[item.record] = true
			if fixed {
				rootID := item.record.RecordID
				if item.parentID != "" {
					rootID = item.parentID
				}
				members[PanoramaViewRecordRef{ProjectID: item.record.ProjectID, RecordID: rootID}] = true
			}
			if item.parentID != "" {
				parent := plan.sources[item.sourceIndex].source
				records[metricSnapshotRecord{ProjectID: parent.ProjectID, TypeID: parent.TypeID, RecordID: item.parentID}] = true
			}
			if item.nodeID != "" {
				nodes = append(nodes, metricSnapshotNode{ProjectID: item.record.ProjectID, RecordID: item.record.RecordID, NodeID: item.nodeID})
			}
		}
	}
	// Candidate expansion and aggregation can both prepare formula operands.
	// Read the collected coordinates only after both queries have finished.
	rollupRecords, err := readMetricSnapshotRollupRecords(ctx, tx, bound)
	if err != nil {
		return metricSnapshotProof{}, err
	}
	for _, record := range rollupRecords {
		records[record] = true
	}
	if len(records) > maxMetricSnapshotRecords {
		return metricSnapshotProof{}, metricSnapshotProofLimit()
	}
	nodes, err = pinMetricSnapshotNodes(ctx, tx, bound.tenantID, nodes)
	if err != nil {
		return metricSnapshotProof{}, err
	}
	proof.Records = validate.SliceOrEmpty(slices.SortedFunc(maps.Keys(records), func(a, b metricSnapshotRecord) int {
		return slices.Compare([]string{a.ProjectID, a.TypeID, a.RecordID}, []string{b.ProjectID, b.TypeID, b.RecordID})
	}))
	if fixed {
		proof.FixedMembers = validate.SliceOrEmpty(slices.SortedFunc(maps.Keys(members), func(a, b PanoramaViewRecordRef) int {
			return slices.Compare([]string{a.ProjectID, a.RecordID}, []string{b.ProjectID, b.RecordID})
		}))
	}
	proof.Nodes = validate.SliceOrEmpty(append(slices.Clone(proof.Nodes), nodes...))
	slices.SortFunc(proof.Nodes, func(a, b metricSnapshotNode) int {
		return slices.Compare([]string{a.ProjectID, a.RecordID, a.NodeID}, []string{b.ProjectID, b.RecordID, b.NodeID})
	})
	proof.Nodes = slices.Compact(proof.Nodes)
	return proof, nil
}

func readMetricSnapshotCandidates(ctx context.Context, tx *sql.Tx, plan panoramaMetricPlan, objects []panoramaMetricObjectRow) ([]metricSnapshotCandidate, error) {
	projection := `SELECT r.project_id,r.id,r.type_id,''::text AS parent_id,''::text AS node_id,0 AS source_index `
	if plan.input.Object != "" {
		projection = `SELECT r.project_id,r.record_id,r.record_type_id,COALESCE(r.parent_record_id,''),COALESCE(r.node_id,''),r.source_index `
	}
	parts, args, err := plan.metricCandidateParts(ctx, objects, projection, 0)
	if err != nil {
		return nil, err
	}
	bounded := &recordQueryStatement{args: args}
	statement := `SELECT DISTINCT * FROM (` + strings.Join(parts, ` UNION ALL `) + `) AS evidence LIMIT ` + bounded.bind(maxMetricSnapshotRecords+1)
	items, err := queryRows(ctx, tx, func(row scanner) (metricSnapshotCandidate, error) {
		var item metricSnapshotCandidate
		err := row.Scan(&item.record.ProjectID, &item.record.RecordID, &item.record.TypeID, &item.parentID, &item.nodeID, &item.sourceIndex)
		return item, err
	}, statement, bounded.args...)
	if err == nil && len(items) > maxMetricSnapshotRecords {
		err = metricSnapshotProofLimit()
	}
	return items, err
}

func pinMetricSnapshotNodes(ctx context.Context, tx *sql.Tx, tenantID string, nodes []metricSnapshotNode) ([]metricSnapshotNode, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	projectIDs := make([]string, len(nodes))
	recordIDs := make([]string, len(nodes))
	nodeIDs := make([]string, len(nodes))
	for i, node := range nodes {
		projectIDs[i], recordIDs[i], nodeIDs[i] = node.ProjectID, node.RecordID, node.NodeID
	}
	pinned, err := queryRows(ctx, tx, func(row scanner) (metricSnapshotNode, error) {
		var node metricSnapshotNode
		err := row.Scan(&node.ProjectID, &node.RecordID, &node.FlowRevision, &node.FlowKey, &node.WorkflowEpoch, &node.NodeID)
		return node, err
	}, `SELECT r.project_id,r.id,r.flow_config_revision,r.flow_key,`+recordWorkflowEpochForRecordSQL+`,picked.node_id
		FROM unnest($2::text[],$3::uuid[],$4::text[]) picked(project_id,record_id,node_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,picked.project_id,picked.record_id)
		WHERE `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active), tenantID, projectIDs, recordIDs, nodeIDs)
	if err == nil && len(pinned) != len(nodes) {
		err = metricSnapshotRequiresPublicQuery()
	}
	return pinned, err
}

func metricSnapshotFixedViewID(plan panoramaMetricPlan) string {
	if len(plan.sources) == 0 {
		return ""
	}
	return plan.sources[0].fixedViewID
}

func validateMetricSnapshotFixedMembers(ctx context.Context, tx *sql.Tx, tenantID, viewID string,
	members []PanoramaViewRecordRef,
) (bool, error) {
	if members == nil || len(members) > maxMetricSnapshotRecords {
		return false, nil
	}
	if len(members) == 0 {
		return true, nil
	}
	projectIDs, recordIDs := make([]string, 0, len(members)), make([]string, 0, len(members))
	for _, member := range members {
		projectIDs, recordIDs = append(projectIDs, member.ProjectID), append(recordIDs, member.RecordID)
	}
	var complete bool
	err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS (
		SELECT 1 FROM unnest($3::text[], $4::uuid[]) picked(project_id, record_id)
		WHERE NOT EXISTS (
			SELECT 1 FROM panorama_view_records member
			WHERE (member.tenant_id,member.view_id,member.project_id,member.record_id)=($1,$2,picked.project_id,picked.record_id)
		))`, tenantID, viewID, projectIDs, recordIDs).Scan(&complete)
	return complete, err
}

func validateMetricSnapshotPublicProof(ctx context.Context, tx *sql.Tx, tenantID string, proof metricSnapshotProof) (bool, error) {
	if len(proof.Records) > maxMetricSnapshotRecords || len(proof.Nodes) > maxPanoramaMetricObjects+1 {
		return false, nil
	}
	if len(proof.Fields) != 0 {
		allowed, err := validateMetricSnapshotFields(ctx, tx, tenantID, proof.Fields)
		if !allowed || err != nil {
			return false, err
		}
	}
	if len(proof.Relations) != 0 {
		allowed, err := validateMetricSnapshotRelations(ctx, tx, tenantID, proof.Relations)
		if !allowed || err != nil {
			return false, err
		}
	}
	if len(proof.Records) != 0 {
		allowed, err := validateMetricSnapshotRecords(ctx, tx, tenantID, proof.Records)
		if !allowed || err != nil {
			return false, err
		}
	}
	if len(proof.Nodes) != 0 {
		return validateMetricSnapshotNodes(ctx, tx, tenantID, proof.Nodes)
	}
	return true, nil
}

func validateMetricSnapshotRelations(ctx context.Context, tx *sql.Tx, tenantID string, relations []metricSnapshotRelation) (bool, error) {
	projects := make([]string, len(relations))
	ids := make([]string, len(relations))
	sources := make([]string, len(relations))
	targets := make([]string, len(relations))
	selectors := make([]string, len(relations))
	for i, relation := range relations {
		projects[i], ids[i] = relation.ProjectID, relation.RelationID
		sources[i], targets[i], selectors[i] = relation.SourceTypeID, relation.TargetTypeID, relation.SelectorFieldID
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT count(*)=cardinality($3::text[])
		FROM unnest($2::text[],$3::text[],$4::text[],$5::text[],$6::text[]) picked(project_id,id,source_type_id,target_type_id,selector_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=($1,picked.project_id)
		JOIN relation_defs relation ON (relation.tenant_id,relation.project_id,relation.id)=(p.tenant_id,p.id,picked.id)
		WHERE (relation.source_type_id,relation.target_type_id,COALESCE(relation.target_field_id,''))=
			(picked.source_type_id,picked.target_type_id,picked.selector_id)`, tenantID, projects, ids, sources, targets, selectors).Scan(&allowed)
	return allowed, err
}

func validateMetricSnapshotFields(ctx context.Context, tx *sql.Tx, tenantID string, fields []metricSnapshotField) (bool, error) {
	if len(fields) == 0 {
		return true, nil
	}
	projects := make([]string, len(fields))
	types := make([]string, len(fields))
	ids := make([]string, len(fields))
	for i, field := range fields {
		projects[i], types[i], ids[i] = field.ProjectID, field.TypeID, field.FieldID
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT count(*)=cardinality($4::text[])
		FROM unnest($2::text[],$3::text[],$4::text[]) picked(project_id,type_id,field_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=($1,picked.project_id)
		JOIN field_defs f ON (f.tenant_id,f.project_id,f.type_id,f.id)=(p.tenant_id,p.id,picked.type_id,picked.field_id)
		WHERE project_public_field_allows(f.read_role_ids, f.read_group_ids)`, tenantID, projects, types, ids).Scan(&allowed)
	return allowed, err
}

func validateMetricSnapshotRecords(ctx context.Context, tx *sql.Tx, tenantID string, records []metricSnapshotRecord) (bool, error) {
	projects := make([]string, len(records))
	types := make([]string, len(records))
	ids := make([]string, len(records))
	for i, record := range records {
		projects[i], types[i], ids[i] = record.ProjectID, record.TypeID, record.RecordID
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT count(*)=cardinality($4::uuid[])
		FROM unnest($2::text[],$3::text[],$4::uuid[]) picked(project_id,type_id,record_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=($1,picked.project_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.type_id,r.id)=(p.tenant_id,p.id,picked.type_id,picked.record_id)
		WHERE `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.NotDeleted), tenantID, projects, types, ids).Scan(&allowed)
	return allowed, err
}

func validateMetricSnapshotNodes(ctx context.Context, tx *sql.Tx, tenantID string, nodes []metricSnapshotNode) (bool, error) {
	projects := make([]string, len(nodes))
	records := make([]string, len(nodes))
	flows := make([]string, len(nodes))
	revisions := make([]int64, len(nodes))
	epochs := make([]int64, len(nodes))
	ids := make([]string, len(nodes))
	for i, node := range nodes {
		projects[i], records[i], flows[i], revisions[i], epochs[i], ids[i] = node.ProjectID, node.RecordID, node.FlowKey, node.FlowRevision, node.WorkflowEpoch, node.NodeID
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT count(*)=cardinality($7::text[])
		FROM unnest($2::text[],$3::uuid[],$4::text[],$5::bigint[],$6::bigint[],$7::text[])
			picked(project_id,record_id,flow_key,flow_revision,workflow_epoch,node_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=($1,picked.project_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id,r.flow_key,r.flow_config_revision)=
			(p.tenant_id,p.id,picked.record_id,picked.flow_key,picked.flow_revision)
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)=
			(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE picked.workflow_epoch=`+recordWorkflowEpochForRecordSQL+`
		AND `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.NotDeleted)+` AND EXISTS (
			SELECT 1 FROM jsonb_array_elements(flow.snapshot#>'{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=picked.node_id AND COALESCE(item->'restricted','false'::jsonb)='false'::jsonb)`,
		tenantID, projects, records, flows, revisions, epochs, ids).Scan(&allowed)
	return allowed, err
}
