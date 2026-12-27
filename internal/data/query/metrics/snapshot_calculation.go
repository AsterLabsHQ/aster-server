package metrics

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
)

// SnapshotCalculator captures results and their public visibility evidence in
// the same repeatable-read transaction as host authorization and persistence.
func SnapshotCalculator(holidays querypanorama.RegionalHolidayReader,
	authorizeDetail func(context.Context, *sql.Tx, authz.Subject, string) error,
) viewstx.SnapshotCalculatorFunc {
	return func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, input viewsmodel.MetricChartSnapshotRefreshInput) (viewsmodel.SnapshotCalculation, error) {
		if input.Chart.Kind == metricChartDetailOwner {
			if err := authorizeDetail(ctx, tx, actor.Subject, input.Chart.ProjectID); err != nil {
				return viewsmodel.SnapshotCalculation{}, err
			}
		}
		caller := metricCommandCaller(actor)
		caller.regionalHolidays = holidays
		chart, err := resolveMetricSnapshotChart(ctx, tx, caller, input.Chart)
		if err != nil {
			return viewsmodel.SnapshotCalculation{}, err
		}
		if chart.chart.Revision != input.ChartRevision {
			return viewsmodel.SnapshotCalculation{}, staleMetricChartRevision()
		}
		if chart.chart.UpdateMode != metricChartSnapshotMode {
			return viewsmodel.SnapshotCalculation{}, errs.Conflict("metric_chart_snapshot_mode_required", "请先将图表设置为快照模式")
		}
		if chart.sourceError != nil {
			return viewsmodel.SnapshotCalculation{}, chart.sourceError
		}
		capture := newMetricPublicCapture(chart.plan.snapshotProjectIDs)
		chart.plan.publicCapture = capture
		plan, err := preparePublicNotificationMetricPlan(ctx, tx, caller, chart.plan)
		if err != nil {
			return viewsmodel.SnapshotCalculation{}, err
		}
		if err := capture.proveDetailAnchor(ctx, tx, caller.tenantID(), plan.detailScope); err != nil {
			return viewsmodel.SnapshotCalculation{}, err
		}
		result, err := queryPreparedMetrics(ctx, tx, caller, int64(0), plan)
		if err != nil {
			return viewsmodel.SnapshotCalculation{}, err
		}
		if err := capture.addCandidates(ctx, tx, caller, plan); err != nil {
			return viewsmodel.SnapshotCalculation{}, err
		}
		display, err := normalizeMetricChartDisplay(*chart.chart.Display, plan.input)
		if err != nil {
			return viewsmodel.SnapshotCalculation{}, err
		}
		if err := applyMetricChartDisplay(display, &result); err != nil {
			return viewsmodel.SnapshotCalculation{}, err
		}
		proof, err := json.Marshal(capture.evidence())
		if err != nil {
			return viewsmodel.SnapshotCalculation{}, err
		}
		return viewsmodel.SnapshotCalculation{
			Scope: viewsmodel.SnapshotScope(chart.scope), ChartRevision: chart.chart.Revision,
			SourceScope: chart.sourceScope, QueryScope: chart.queryScope,
			Result:    viewsmodel.MetricChartSnapshotResult{Buckets: result.Buckets, Pivot: result.Pivot, Display: display},
			ProofJSON: proof,
		}, nil
	}
}

type metricPublicCapture struct {
	projects  []string
	fields    map[metricSnapshotField]bool
	relations map[metricSnapshotRelation]bool
	keys      map[metricSnapshotKey]bool
	records   map[metricSnapshotRecord]bool
	nodes     map[metricSnapshotNode]bool
	members   map[PanoramaViewRecordRef]bool
	traversed map[PanoramaViewRecordRef]bool
	objects   []querypanorama.MetricObjectRow
}

func newMetricPublicCapture(projects []string) *metricPublicCapture {
	return &metricPublicCapture{
		projects:  sliceOrEmpty(slices.Clone(projects)),
		fields:    make(map[metricSnapshotField]bool),
		relations: make(map[metricSnapshotRelation]bool),
		keys:      make(map[metricSnapshotKey]bool),
		records:   make(map[metricSnapshotRecord]bool),
		nodes:     make(map[metricSnapshotNode]bool),
		traversed: make(map[PanoramaViewRecordRef]bool),
	}
}

func (capture *metricPublicCapture) addFormulaEvidence(projectID, typeID string, proof authzread.PublicFormulaProof) {
	for fieldID := range proof.Fields {
		capture.fields[metricSnapshotField{ProjectID: projectID, TypeID: typeID, FieldID: fieldID}] = true
	}
	for _, field := range proof.RollupFields {
		capture.fields[metricSnapshotField{ProjectID: projectID, TypeID: field.TypeID, FieldID: field.FieldID}] = true
	}
	for _, relation := range proof.Relations {
		capture.relations[metricSnapshotRelation{ProjectID: projectID, RelationID: relation.RelationID, SourceTypeID: relation.SourceTypeID,
			TargetTypeID: relation.TargetTypeID, SelectorFieldID: relation.SelectorFieldID}] = true
	}
}

func (capture *metricPublicCapture) proveSearchFields(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM field_defs
		WHERE (tenant_id,project_id,type_id)=($1,$2,$3)
		AND kind NOT IN ('attachment','formula') AND project_public_field_allows(read_role_ids,read_group_ids)`,
		tenantID, projectID, typeID)
	if err != nil {
		return err
	}
	fields, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	for _, id := range fields {
		capture.fields[metricSnapshotField{ProjectID: projectID, TypeID: typeID, FieldID: id}] = true
	}
	return err
}

func (capture *metricPublicCapture) proveDetailAnchor(ctx context.Context, tx *sql.Tx, tenantID string, scope *recordDetailMetricScope) error {
	if scope == nil {
		return nil
	}
	if !slices.Contains(capture.projects, scope.ProjectID) {
		return publicMetricQueryRequired()
	}
	anchor := metricSnapshotRecord{ProjectID: scope.ProjectID, TypeID: scope.TypeID, RecordID: scope.RecordID}
	capture.records[anchor] = true
	switch scope.Source.Kind {
	case projectDetailMetricRelation:
		var targetTypeID, selectorID string
		err := tx.QueryRowContext(ctx, `SELECT target_type_id,COALESCE(target_field_id,'') FROM relation_defs
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, tenantID, scope.ProjectID, scope.Source.RelationID).Scan(&targetTypeID, &selectorID)
		if err != nil {
			return err
		}
		if selectorID != "" {
			_, proofs, _, err := authzread.ProvePublicFormulaFields(ctx, tx, tenantID, scope.ProjectID, targetTypeID, []string{selectorID})
			if err != nil {
				return err
			}
			proof, allowed := proofs[selectorID]
			if !allowed {
				return publicMetricQueryRequired()
			}
			capture.addFormulaEvidence(scope.ProjectID, targetTypeID, proof)
		}
	case projectDetailMetricNodeSubtasks:
		capture.nodes[metricSnapshotNode{ProjectID: scope.ProjectID, RecordID: scope.RecordID, FlowRevision: scope.FlowRevision,
			FlowKey: scope.Source.WorkflowID, WorkflowEpoch: scope.WorkflowEpoch, NodeID: scope.Source.NodeID}] = true
	}
	allowed, err := validateMetricSnapshotPublicProof(ctx, tx, tenantID, capture.evidence())
	if err == nil && !allowed {
		return publicMetricQueryRequired()
	}
	return err
}

func (capture *metricPublicCapture) rollupRecorder(projectID string) func(string, []string, bool, bool, bool) error {
	return func(origin string, ids []string, withheld, overflow, evidenceOverflow bool) error {
		if overflow || evidenceOverflow {
			return metricSnapshotProofLimit()
		}
		if withheld || ids == nil {
			return publicMetricQueryRequired()
		}
		capture.traversed[PanoramaViewRecordRef{ProjectID: projectID, RecordID: origin}] = true
		for _, id := range ids {
			capture.traversed[PanoramaViewRecordRef{ProjectID: projectID, RecordID: id}] = true
		}
		if len(capture.traversed) > maxMetricSnapshotRecords {
			return metricSnapshotProofLimit()
		}
		return nil
	}
}

func metricSnapshotProofLimit() error {
	return errs.Invalid("metric_snapshot_proof_limit", "快照最多记录 10000 条参与统计的工作项，请缩小查询范围")
}

func (capture *metricPublicCapture) addCandidates(ctx context.Context, tx *sql.Tx, caller queryCaller, plan metricPlan) error {
	if metricSnapshotFixedViewID(plan) != "" {
		capture.members = make(map[PanoramaViewRecordRef]bool)
	}
	rows, err := capture.candidateRows(ctx, tx, caller, plan)
	if err != nil {
		return err
	}
	type candidate struct {
		record           metricSnapshotRecord
		parentID, nodeID string
		source           int
	}
	// Resolve each mapped option field once per source. Record evidence uses
	// the same distinct key sets as aggregation, before their Cartesian product.
	optionFields := make([][4]string, len(plan.sources))
	for i, dim := range plan.input.Dimensions {
		if kind := plan.kinds[dim.ColumnID]; kind == "select" || kind == "multi_select" {
			for j, source := range plan.sources {
				optionFields[j][i], _, _ = source.ColumnFieldSpec(dim.ColumnID)
			}
		}
	}
	var matches []candidate
	if rows != nil {
		matches, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (candidate, error) {
			var item candidate
			dest := []any{&item.record.ProjectID, &item.record.TypeID, &item.record.RecordID, &item.parentID, &item.nodeID, &item.source}
			if plan.input.Object != panoramaMetricObjectWorkItem {
				err := row.Scan(dest...)
				return item, err
			}
			var revision int64
			var flow string
			var raw []byte
			if err := row.Scan(append(dest, &revision, &flow, &raw)...); err != nil {
				return item, err
			}
			var sets [4][]string
			if err := json.Unmarshal(raw, &sets); err != nil {
				return item, err
			}
			for i, dim := range plan.input.Dimensions {
				kind := plan.kinds[dim.ColumnID]
				switch {
				case dim.Property == "status" || dim.Property == "statusCategory":
					capture.keys[metricSnapshotKey{ProjectID: item.record.ProjectID, RecordID: item.record.RecordID, FlowRevision: revision, FlowKey: flow}] = true
				case dim.Property == "assignee" || kind == "member" || kind == "multi_member":
					for _, value := range sets[i] {
						capture.keys[metricSnapshotKey{ProjectID: item.record.ProjectID, Value: value}] = true
					}
				case kind == "select" || kind == "multi_select":
					for _, value := range sets[i] {
						capture.keys[metricSnapshotKey{ProjectID: item.record.ProjectID, TypeID: item.record.TypeID, FieldID: optionFields[item.source][i], Value: value}] = true
					}
				}
			}
			return item, nil
		})
		if err != nil {
			return err
		}
	}
	if len(matches) > maxMetricSnapshotRecords {
		return metricSnapshotProofLimit()
	}
	var nodes []metricSnapshotNode
	for _, match := range matches {
		rootID := match.record.RecordID
		capture.records[match.record] = true
		if match.parentID != "" {
			source := plan.sources[match.source]
			rootID = match.parentID
			capture.records[metricSnapshotRecord{ProjectID: source.ProjectID(), TypeID: source.TypeID(), RecordID: rootID}] = true
		}
		if capture.members != nil {
			capture.members[PanoramaViewRecordRef{ProjectID: match.record.ProjectID, RecordID: rootID}] = true
		}
		if match.nodeID != "" {
			nodes = append(nodes, metricSnapshotNode{ProjectID: match.record.ProjectID, RecordID: match.record.RecordID, NodeID: match.nodeID})
		}
	}
	nodes, err = pinPublicMetricSnapshotNodes(ctx, tx, caller.tenantID(), nodes)
	if err != nil {
		return err
	}
	for _, node := range nodes {
		capture.nodes[node] = true
	}
	if err := capture.addTraversedRecords(ctx, tx, caller.tenantID()); err != nil {
		return err
	}
	if len(capture.records) > maxMetricSnapshotRecords {
		return metricSnapshotProofLimit()
	}
	return nil
}

func (capture *metricPublicCapture) candidateRows(ctx context.Context, tx *sql.Tx, caller queryCaller, plan metricPlan) (*sql.Rows, error) {
	if plan.input.Object == panoramaMetricObjectWorkItem {
		specs, _, err := buildRecordSourceSpecs(plan)
		if err != nil || len(specs) == 0 {
			return nil, err
		}
		return queryGeneralRecordBucketsRowsTx(ctx, tx, caller, plan, specs, true)
	}
	return queryObjectBucketsRowsTx(ctx, tx, plan, capture.objects, true)
}

func pinPublicMetricSnapshotNodes(ctx context.Context, tx *sql.Tx, tenantID string, nodes []metricSnapshotNode) ([]metricSnapshotNode, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	projects, records, ids := make([]string, len(nodes)), make([]string, len(nodes)), make([]string, len(nodes))
	for i, node := range nodes {
		projects[i], records[i], ids[i] = node.ProjectID, node.RecordID, node.NodeID
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.project_id,r.id,r.flow_config_revision,r.flow_key,`+recordWorkflowEpochSQL+`,picked.node_id
		FROM unnest($2::text[],$3::uuid[],$4::text[]) picked(project_id,record_id,node_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,picked.project_id,picked.record_id)
		WHERE `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active), tenantID, projects, records, ids)
	if err != nil {
		return nil, err
	}
	pinned, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (metricSnapshotNode, error) {
		var node metricSnapshotNode
		err := row.Scan(&node.ProjectID, &node.RecordID, &node.FlowRevision, &node.FlowKey, &node.WorkflowEpoch, &node.NodeID)
		return node, err
	})
	if err == nil && len(pinned) != len(nodes) {
		return nil, publicMetricQueryRequired()
	}
	return pinned, err
}

func (capture *metricPublicCapture) addTraversedRecords(ctx context.Context, tx *sql.Tx, tenantID string) error {
	if len(capture.traversed) == 0 {
		return nil
	}
	projects, ids := make([]string, 0, len(capture.traversed)), make([]string, 0, len(capture.traversed))
	for record := range capture.traversed {
		projects, ids = append(projects, record.ProjectID), append(ids, record.RecordID)
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.project_id,r.type_id,r.id FROM unnest($2::text[],$3::uuid[]) picked(project_id,record_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,picked.project_id,picked.record_id)
		WHERE `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active), tenantID, projects, ids)
	if err != nil {
		return err
	}
	evidence, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (metricSnapshotRecord, error) {
		var record metricSnapshotRecord
		err := row.Scan(&record.ProjectID, &record.TypeID, &record.RecordID)
		return record, err
	})
	if err != nil {
		return err
	}
	if len(evidence) != len(capture.traversed) {
		return publicMetricQueryRequired()
	}
	for _, record := range evidence {
		capture.records[record] = true
	}
	return nil
}

func (capture *metricPublicCapture) evidence() metricSnapshotProof {
	proof := metricSnapshotProof{
		ProjectIDs: capture.projects,
		Keys: sliceOrEmpty(slices.SortedFunc(maps.Keys(capture.keys), func(a, b metricSnapshotKey) int {
			return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.RecordID, b.RecordID), cmp.Compare(a.TypeID, b.TypeID),
				cmp.Compare(a.FieldID, b.FieldID), cmp.Compare(a.Value, b.Value))
		})),
		Fields: sliceOrEmpty(slices.SortedFunc(maps.Keys(capture.fields), func(a, b metricSnapshotField) int {
			return slices.Compare([]string{a.ProjectID, a.TypeID, a.FieldID}, []string{b.ProjectID, b.TypeID, b.FieldID})
		})),
		Relations: slices.SortedFunc(maps.Keys(capture.relations), func(a, b metricSnapshotRelation) int {
			return slices.Compare([]string{a.ProjectID, a.RelationID}, []string{b.ProjectID, b.RelationID})
		}),
		Records: sliceOrEmpty(slices.SortedFunc(maps.Keys(capture.records), func(a, b metricSnapshotRecord) int {
			return slices.Compare([]string{a.ProjectID, a.TypeID, a.RecordID}, []string{b.ProjectID, b.TypeID, b.RecordID})
		})),
		Nodes: sliceOrEmpty(slices.SortedFunc(maps.Keys(capture.nodes), func(a, b metricSnapshotNode) int {
			return slices.Compare([]string{a.ProjectID, a.RecordID, a.NodeID}, []string{b.ProjectID, b.RecordID, b.NodeID})
		})),
	}
	if capture.members != nil {
		proof.FixedMembers = sliceOrEmpty(slices.SortedFunc(maps.Keys(capture.members), func(a, b PanoramaViewRecordRef) int {
			return slices.Compare([]string{a.ProjectID, a.RecordID}, []string{b.ProjectID, b.RecordID})
		}))
	}
	return proof
}
