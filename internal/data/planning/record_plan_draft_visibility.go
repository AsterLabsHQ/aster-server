package planning

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

type visibleRecordPlanDraftScope struct {
	rows      map[string]planningbiz.RecordPlanRow
	endpoints map[string]planningbiz.RecordPlanRow
	nodes     map[string]configmodel.ProjectWorkflowNode
	pin       *planningmodel.TaskTemplateOwnerNodeWorkflow
}

func (scope visibleRecordPlanDraftScope) rowIDs() []string {
	return sliceOrEmpty(slices.Sorted(maps.Keys(scope.rows)))
}

func (draft recordPlanDraftAccess) loadVisibleDraftScope(ctx context.Context) (visibleRecordPlanDraftScope, error) {
	access, root := draft.access, draft.root
	settings, err := loadRecordPlanSettings(ctx, access.tx, access.tenantID(), access.projectID, root.ID)
	if err != nil {
		return visibleRecordPlanDraftScope{}, err
	}
	records, _, err := selectRecordPlanRows(ctx, access, root.ID)
	if err != nil {
		return visibleRecordPlanDraftScope{}, err
	}
	activities, flow, err := projectRecordPlanActivities(ctx, access, root, settings)
	if err != nil {
		return visibleRecordPlanDraftScope{}, err
	}
	scope := visibleRecordPlanDraftScope{
		rows: make(map[string]planningbiz.RecordPlanRow), endpoints: make(map[string]planningbiz.RecordPlanRow),
	}
	if flow != nil && flow.NodeFlow != nil {
		scope.nodes = indexBy(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
		if err := projectRecordPlanNodeDateAccess(ctx, access, root, *flow, activities); err != nil {
			return visibleRecordPlanDraftScope{}, err
		}
	}
	rows := orderRecordPlanRows(root.ID, records, activities)
	if err := projectRecordPlanTaskEditAccess(ctx, access, rows, false); err != nil {
		return visibleRecordPlanDraftScope{}, err
	}
	if err := projectRecordPlanPlannedDurations(ctx, access.tx, access.tenantID(), access.projectID, rows); err != nil {
		return visibleRecordPlanDraftScope{}, err
	}
	for _, row := range rows {
		switch row.Kind {
		case "task":
			scope.endpoints[row.ID] = row
			if !row.CanEditTaskDependencies {
				continue
			}
		case "node":
			node, exists := scope.nodes[row.NodeID]
			if !exists || node.Restricted && (!row.CanEditActivityDependencies || node.Completion == workitemmodel.AutomaticNodeCompletion && !access.admin) {
				continue
			}
			scope.endpoints[row.ID] = row
			if scope.pin == nil {
				pin, err := loadTaskTemplateOwnerNodeWorkflow(ctx, access, root.ID)
				if err != nil {
					return visibleRecordPlanDraftScope{}, err
				}
				scope.pin = &pin
			}
			if row.IsMilestone {
				continue
			}
		default:
			continue
		}
		scope.rows[row.ID] = row
	}
	return scope, nil
}

func (scope visibleRecordPlanDraftScope) currentCell(cell recordPlanDraftCell) (planningbiz.RecordPlanRow, bool) {
	row, ok := scope.rows[cell.Edit.RowID]
	if !ok || row.Kind == "node" && (cell.Pin == nil || scope.pin == nil || *cell.Pin != *scope.pin) {
		return planningbiz.RecordPlanRow{}, false
	}
	return row, true
}

func (scope visibleRecordPlanDraftScope) durationAllowed(row planningbiz.RecordPlanRow) bool {
	return row.Kind != "node" || scope.nodes[row.NodeID].Completion != workitemmodel.AutomaticNodeCompletion
}

func (scope visibleRecordPlanDraftScope) visibleDependencyList(edges []planningbiz.PlanActivityDependency) []planningbiz.PlanActivityDependency {
	result := make([]planningbiz.PlanActivityDependency, 0, len(edges))
	for _, edge := range edges {
		if _, visible := scope.endpoints[edge.PredecessorID]; visible {
			result = append(result, edge)
		}
	}
	slices.SortFunc(result, func(a, b planningbiz.PlanActivityDependency) int {
		return cmp.Compare(a.PredecessorID, b.PredecessorID)
	})
	return result
}

func (scope visibleRecordPlanDraftScope) scopedDependencies(visible, prior []planningbiz.PlanActivityDependency) []planningbiz.PlanActivityDependency {
	result := append([]planningbiz.PlanActivityDependency{}, visible...)
	for _, edge := range prior {
		if _, canRead := scope.endpoints[edge.PredecessorID]; !canRead {
			result = append(result, edge)
		}
	}
	slices.SortFunc(result, func(a, b planningbiz.PlanActivityDependency) int {
		return cmp.Compare(a.PredecessorID, b.PredecessorID)
	})
	return result
}

func (scope visibleRecordPlanDraftScope) dependencyBaseForEdit(previous recordPlanDraftCell, current, desired []planningbiz.PlanActivityDependency,
	revert bool,
) *[]planningbiz.PlanActivityDependency {
	if previous.Base.Dependencies == nil || previous.Edit.Dependencies == nil {
		return nil
	}
	base := scope.visibleDependencyList(*previous.Base.Dependencies)
	staged := scope.visibleDependencyList(*previous.Edit.Dependencies)
	live := scope.visibleDependencyList(current)
	if !revert && !sameRecordPlanDraftDependencies(&base, &staged) && !sameRecordPlanDraftDependencies(&desired, &live) {
		return nil
	}
	rebased := scope.scopedDependencies(live, *previous.Base.Dependencies)
	return &rebased
}

type visibleDraftPort struct {
	anchor string
	configmodel.ProjectPlanDeliverableRelation
}

type visibleDraftValues struct {
	anchors map[string]planDeliverableAnchor
	fields  map[string]map[string]bool
	links   map[workitemmodel.Link]bool
	live    map[visibleDraftPort][]string
}

func (draft recordPlanDraftAccess) loadVisibleDraftValues(ctx context.Context, scope visibleRecordPlanDraftScope,
	edits []planningbiz.RecordPlanDraftEdit, includeLive bool,
) (visibleDraftValues, error) {
	values := visibleDraftValues{anchors: make(map[string]planDeliverableAnchor), fields: make(map[string]map[string]bool)}
	access := draft.access
	recordIDs := make(map[string]bool)
	for _, edit := range edits {
		if edit.Deliverables != nil {
			if row, ok := scope.rows[edit.RowID]; ok {
				recordIDs[row.RecordID] = true
			}
		}
	}
	if len(recordIDs) == 0 {
		return values, nil
	}
	definition, err := loadProjectDefinitionSnapshot(ctx, access.tx, access.tenantID(), access.projectID, draft.configRevision)
	if err != nil {
		return visibleDraftValues{}, err
	}
	delete(recordIDs, draft.root.ID)
	records := map[string]workitemmodel.Record{draft.root.ID: draft.root}
	if len(recordIDs) != 0 {
		qRows, qErr := access.tx.QueryContext(ctx, recordQuery+`
			WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active),
			access.tenantID(), access.projectID, slices.Collect(maps.Keys(recordIDs)), access.memberID(), access.admin)
		items, err := scanRows(qRows, qErr, scanRecord)
		if err != nil {
			return visibleDraftValues{}, err
		}
		maps.Copy(records, indexBy(items, func(r workitemmodel.Record) string { return r.ID }))
	}
	types := indexBy(definition.Types, func(kind configmodel.ProjectWorkItemType) string { return kind.ID })
	relations := indexBy(definition.Relations, func(relation configmodel.Relation) string { return relation.ID })
	typeFields := make(map[string]map[string]configmodel.Field)
	ports := make(map[visibleDraftPort]bool)
	candidates := make(map[workitemmodel.Link]bool)
	for _, edit := range edits {
		if edit.Deliverables == nil {
			continue
		}
		row, ok := scope.rows[edit.RowID]
		if !ok {
			continue
		}
		anchor, loaded := values.anchors[row.ID]
		if !loaded {
			record, exists := records[row.RecordID]
			kind, defined := types[record.TypeID]
			if !exists || !defined {
				continue
			}
			plan := kind.PlanDeliverables
			if row.Kind == "node" {
				node := scope.nodes[row.NodeID]
				plan = node.PlanDeliverables
				if node.Completion == workitemmodel.AutomaticNodeCompletion {
					continue
				}
			}
			if plan == nil {
				continue
			}
			fieldDefs, found := typeFields[kind.ID]
			if !found {
				fieldDefs = workitemmodel.ProjectTypeFields(definition, kind)
				typeFields[kind.ID] = fieldDefs
			}
			anchor = planDeliverableAnchor{record: record, config: plan, fieldDefs: fieldDefs, relationDefs: relations}
			values.anchors[row.ID] = anchor
			values.fields[row.ID] = make(map[string]bool)
		}
		if len(edit.Deliverables.Fields) != 0 {
			for id := range edit.Deliverables.Fields {
				if _, known := values.fields[row.ID][id]; known {
					continue
				}
				field, configured := anchor.field(id)
				if configured {
					allowed, err := access.allowsFieldWrite(ctx, anchor.record, fieldDefinitionAccess(field), false)
					if err != nil {
						return visibleDraftValues{}, err
					}
					values.fields[row.ID][id] = allowed
				} else {
					values.fields[row.ID][id] = false
				}
			}
		}
		for _, link := range edit.Deliverables.Links {
			port := link.ProjectPlanDeliverableRelation
			if _, configured := anchor.relation(port); configured {
				ports[visibleDraftPort{anchor: anchor.record.ID, ProjectPlanDeliverableRelation: port}] = true
				for _, id := range link.TargetIDs {
					if validWorkItemID(id) && id != anchor.record.ID {
						candidates[deliverableRelationLink(port, anchor.record.ID, id)] = true
					}
				}
			}
		}
	}
	if includeLive {
		values.live, err = draft.loadDraftLiveLinks(ctx, ports)
		if err != nil {
			return visibleDraftValues{}, err
		}
		for key, ids := range values.live {
			for _, id := range ids {
				candidates[deliverableRelationLink(key.ProjectPlanDeliverableRelation, key.anchor, id)] = true
			}
		}
	}
	values.links, err = draft.visibleDraftLinks(ctx, candidates)
	return values, err
}

func (draft recordPlanDraftAccess) loadDraftLiveLinks(ctx context.Context, ports map[visibleDraftPort]bool) (map[visibleDraftPort][]string, error) {
	result := make(map[visibleDraftPort][]string)
	if len(ports) == 0 {
		return result, nil
	}
	var anchors, relations, directions []string
	for port := range ports {
		anchors = append(anchors, port.anchor)
		relations = append(relations, port.RelationID)
		directions = append(directions, port.Direction)
	}
	type slotTarget struct {
		port visibleDraftPort
		id   string
	}
	access := draft.access
	qRows, qErr := access.tx.QueryContext(ctx, `WITH requested AS (SELECT * FROM unnest($3::uuid[],$4::text[],$5::text[]) AS port(anchor,relation_id,direction))
		SELECT port.anchor, port.relation_id,port.direction,l.target_id FROM requested port
		JOIN record_links l ON (l.tenant_id,l.project_id,l.relation_id,l.source_id)=($1,$2,port.relation_id,port.anchor)
		WHERE port.direction='outbound'
		UNION ALL
		SELECT port.anchor, port.relation_id,port.direction,l.source_id FROM requested port
		JOIN record_links l ON (l.tenant_id,l.project_id,l.relation_id,l.target_id)=($1,$2,port.relation_id,port.anchor)
		WHERE port.direction='inbound'`, access.tenantID(), access.projectID, anchors, relations, directions)
	links, err := scanRows(qRows, qErr, func(row scanner) (slotTarget, error) {
		var item slotTarget
		err := row.Scan(&item.port.anchor, &item.port.RelationID, &item.port.Direction, &item.id)
		return item, err
	})
	if err != nil {
		return nil, err
	}
	for _, link := range links {
		result[link.port] = append(result[link.port], link.id)
	}
	for key := range result {
		slices.Sort(result[key])
	}
	return result, nil
}

func scanWorkItemLink(row scanner) (workitemmodel.Link, error) {
	var link workitemmodel.Link
	err := row.Scan(&link.RelationID, &link.SourceID, &link.TargetID)
	return link, err
}

func (draft recordPlanDraftAccess) visibleDraftLinks(ctx context.Context, candidates map[workitemmodel.Link]bool) (map[workitemmodel.Link]bool, error) {
	allowed := make(map[workitemmodel.Link]bool, len(candidates))
	if len(candidates) == 0 {
		return allowed, nil
	}
	var relations, sources, targets []string
	for link := range candidates {
		relations = append(relations, link.RelationID)
		sources = append(sources, link.SourceID)
		targets = append(targets, link.TargetID)
	}
	access := draft.access
	qRows, qErr := access.tx.QueryContext(ctx, `SELECT requested.relation_id,src.id,dst.id
		FROM unnest($3::text[],$4::uuid[],$5::uuid[]) AS requested(relation_id,source_id,target_id)
		JOIN relation_defs definition ON (definition.tenant_id,definition.project_id,definition.id)=($1,$2,requested.relation_id)
		JOIN records src ON (src.tenant_id,src.project_id,src.id,src.type_id)=($1,$2,requested.source_id,definition.source_type_id)
		JOIN records dst ON (dst.tenant_id,dst.project_id,dst.id,dst.type_id)=($1,$2,requested.target_id,definition.target_type_id)
		WHERE `+authzsql.RowVisible(authzsql.Table("src"), authzsql.Param(6), authzsql.Param(7), authzsql.Active)+`
		AND `+authzsql.RowVisible(authzsql.Table("dst"), authzsql.Param(6), authzsql.Param(7), authzsql.Active)+`
		AND (definition.target_field_id IS NULL OR $7::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector
			WHERE (selector.tenant_id,selector.project_id,selector.type_id,selector.id)=(dst.tenant_id,dst.project_id,dst.type_id,definition.target_field_id)
			AND `+authzsql.FieldReadable(authzsql.Table("dst"), authzsql.Table("selector"), authzsql.Param(6), authzsql.Param(7))+`))`,
		access.tenantID(), access.projectID, relations, sources, targets, access.memberID(), access.admin)
	links, err := scanRows(qRows, qErr, scanWorkItemLink)
	if err != nil {
		return nil, err
	}
	for _, link := range links {
		allowed[link] = true
	}
	return allowed, nil
}

func (draft recordPlanDraftAccess) lockDraftRequestedLinkGroups(ctx context.Context, requested map[workitemmodel.Link]bool) error {
	access := draft.access
	if !access.writing || access.admin || access.actor.IsApplication() || len(requested) == 0 {
		return nil
	}
	var relations, targets []string
	for link := range requested {
		relations = append(relations, link.RelationID)
		targets = append(targets, link.TargetID)
	}
	qRows, qErr := access.tx.QueryContext(ctx, `SELECT DISTINCT groups.group_id FROM unnest($3::text[],$4::uuid[]) AS requested(relation_id,target_id)
		JOIN relation_defs definition ON (definition.tenant_id,definition.project_id,definition.id)=($1,$2,requested.relation_id)
		JOIN records target ON (target.tenant_id,target.project_id,target.id,target.type_id)=($1,$2,requested.target_id,definition.target_type_id)
		JOIN field_defs selector ON (selector.tenant_id,selector.project_id,selector.type_id,selector.id)
			=(target.tenant_id,target.project_id,target.type_id,definition.target_field_id)
		CROSS JOIN LATERAL unnest(selector.read_group_ids) AS groups(group_id)`,
		access.tenantID(), access.projectID, relations, targets)
	groups, err := scanRows(qRows, qErr, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return err
	}
	return access.lockRecordVisibilityGroups(ctx, groups)
}

func (values visibleDraftValues) visibleTargets(rowID string, port configmodel.ProjectPlanDeliverableRelation, ids []string) []string {
	result := make([]string, 0, len(ids))
	anchor := values.anchors[rowID].record.ID
	for _, id := range ids {
		if values.links[deliverableRelationLink(port, anchor, id)] {
			result = append(result, id)
		}
	}
	slices.Sort(result)
	return result
}

func (values visibleDraftValues) scopedTargets(rowID string, port configmodel.ProjectPlanDeliverableRelation, visible, prior []string) []string {
	result := append([]string{}, visible...)
	anchor := values.anchors[rowID].record.ID
	for _, id := range prior {
		if !values.links[deliverableRelationLink(port, anchor, id)] {
			result = append(result, id)
		}
	}
	slices.Sort(result)
	return result
}

func (values visibleDraftValues) projectDeliverableEdit(rowID string, edit, base *planningbiz.RecordPlanDraftDeliverables) *planningbiz.RecordPlanDraftDeliverables {
	if edit == nil {
		return nil
	}
	base = cloneDraftDeliverables(base)
	result := &planningbiz.RecordPlanDraftDeliverables{Fields: make(map[string]json.RawMessage)}
	for id, value := range edit.Fields {
		if values.fields[rowID][id] && !draftDeliverableJSONEqual(value, base.Fields[id]) {
			result.Fields[id] = value
		}
	}
	baseLinks := draftDeliverableLinks(base.Links)
	for _, link := range edit.Links {
		port := link.ProjectPlanDeliverableRelation
		before := values.visibleTargets(rowID, port, baseLinks[port].TargetIDs)
		after := values.visibleTargets(rowID, port, link.TargetIDs)
		if !slices.Equal(before, after) {
			result.Links = append(result.Links, planningbiz.RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: after})
		}
	}
	if len(result.Fields)+len(result.Links) == 0 {
		return nil
	}
	slices.SortFunc(result.Links, comparePlanDeliverableLinks)
	return result
}

func draftCurrentEdits(scope visibleRecordPlanDraftScope, cells []recordPlanDraftCell) []planningbiz.RecordPlanDraftEdit {
	edits := make([]planningbiz.RecordPlanDraftEdit, 0, 2*len(cells))
	for _, cell := range cells {
		if _, read := scope.currentCell(cell); read {
			edits = append(edits, cell.Edit)
			base := cell.Base
			base.RowID = cell.Edit.RowID
			edits = append(edits, base)
		}
	}
	return edits
}

func (draft recordPlanDraftAccess) projectVisibleDraftEdits(ctx context.Context, scope visibleRecordPlanDraftScope,
	cells []recordPlanDraftCell,
) ([]planningbiz.RecordPlanDraftEdit, error) {
	values, err := draft.loadVisibleDraftValues(ctx, scope, draftCurrentEdits(scope, cells), false)
	if err != nil {
		return nil, err
	}
	result := make([]planningbiz.RecordPlanDraftEdit, 0, len(cells))
	for _, cell := range cells {
		row, read := scope.currentCell(cell)
		if !read {
			continue
		}
		edit := cell.Edit
		edit.Revert = nil
		if !scope.durationAllowed(row) {
			edit.PlannedDuration = nil
		}
		if draft.access.actor.IsApplication() || row.Kind == "node" && !row.CanEditDraftAssignees {
			edit.Assignees = nil
		}
		if edit.Dependencies != nil {
			before := scope.visibleDependencyList(draftDependencyEntries(cell.Base.Dependencies))
			after := scope.visibleDependencyList(*edit.Dependencies)
			if sameRecordPlanDraftDependencies(&before, &after) {
				edit.Dependencies = nil
			} else {
				edit.Dependencies = &after
			}
		}
		edit.Deliverables = values.projectDeliverableEdit(row.ID, edit.Deliverables, cell.Base.Deliverables)
		if !edit.Empty() {
			result = append(result, edit)
		}
	}
	slices.SortFunc(result, func(a, b planningbiz.RecordPlanDraftEdit) int { return cmp.Compare(a.RowID, b.RowID) })
	return result, nil
}

func draftDependencyEntries(edges *[]planningbiz.PlanActivityDependency) []planningbiz.PlanActivityDependency {
	if edges == nil {
		return nil
	}
	return *edges
}

func (draft recordPlanDraftAccess) loadVisibleDraftLiveDependencies(ctx context.Context, scope visibleRecordPlanDraftScope,
	edits []planningbiz.RecordPlanDraftEdit,
) (map[string][]planningbiz.PlanActivityDependency, error) {
	var rowIDs, recordIDs, nodeIDs []string
	for _, edit := range edits {
		if edit.Dependencies != nil || slices.Contains(edit.Revert, planningbiz.PlanDraftDependencies) {
			rowIDs = append(rowIDs, edit.RowID)
			recordIDs = append(recordIDs, scope.rows[edit.RowID].RecordID)
			nodeIDs = append(nodeIDs, scope.rows[edit.RowID].NodeID)
		}
	}
	result := make(map[string][]planningbiz.PlanActivityDependency, len(rowIDs))
	if len(rowIDs) == 0 {
		return result, nil
	}
	type liveDependency struct {
		rowID string
		edge  planningbiz.PlanActivityDependency
	}
	access := draft.access
	qRows, qErr := access.tx.QueryContext(ctx, `WITH requested AS (SELECT * FROM unnest($3::text[],$4::uuid[],$5::text[]) AS target(row_id,record_id,node_id))
		SELECT target.row_id, d.predecessor_id, ''::text, d.kind, d.schedule_linked
		FROM requested target JOIN task_dependencies d
			ON (d.tenant_id,d.project_id,d.task_id)=($1,$2,target.record_id)
		WHERE target.node_id=''
		UNION ALL
		SELECT target.row_id, d.predecessor_record_id, d.predecessor_node_id, d.kind, d.schedule_linked
		FROM requested target JOIN record_plan_activity_dependencies d
			ON (d.tenant_id,d.project_id,d.target_record_id,d.target_node_id)=($1,$2,target.record_id,target.node_id)`,
		access.tenantID(), access.projectID, rowIDs, recordIDs, nodeIDs)
	entries, err := scanRows(qRows, qErr, func(row scanner) (liveDependency, error) {
		var item liveDependency
		var endpoint planningmodel.PlanActivityEndpoint
		err := row.Scan(&item.rowID, &endpoint.RecordID, &endpoint.NodeID, &item.edge.Kind, &item.edge.ScheduleLinked)
		item.edge.PredecessorID = endpoint.ID()
		item.edge.ScheduleLinked = normalizePresetScheduleLink(item.edge.ScheduleLinked)
		return item, err
	})
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		result[entry.rowID] = append(result[entry.rowID], entry.edge)
	}
	for id := range result {
		slices.SortFunc(result[id], func(a, b planningbiz.PlanActivityDependency) int {
			return cmp.Compare(a.PredecessorID, b.PredecessorID)
		})
	}
	return result, nil
}

func (scope visibleRecordPlanDraftScope) validateIncomingDependencies(row planningbiz.RecordPlanRow, desired []planningbiz.PlanActivityDependency) error {
	for _, edge := range desired {
		predecessor, found := scope.endpoints[edge.PredecessorID]
		if !found {
			return incompleteRecordPlanScheduleScope()
		}
		if row.Kind == "task" && predecessor.Kind == "node" && predecessor.RecordID == row.RecordID && edge.Kind == planningmodel.TaskDependencyFinishToStart {
			return planningbiz.Invalid("invalid_plan_activity_dependency", "任务开始不可依赖自身流程节点完成")
		}
	}
	return nil
}

func (scope visibleRecordPlanDraftScope) hiddenNodeClaims(row planningbiz.RecordPlanRow, fieldID string, port configmodel.ProjectPlanDeliverableRelation) bool {
	if row.Kind != "node" {
		return false
	}
	for _, node := range scope.nodes {
		if node.PlanDeliverables == nil {
			continue
		}
		other := (planningmodel.PlanActivityEndpoint{RecordID: row.RecordID, NodeID: node.ID}).ID()
		if _, visible := scope.rows[other]; visible {
			continue
		}
		if fieldID != "" && slices.Contains(node.PlanDeliverables.FieldIDs, fieldID) ||
			fieldID == "" && slices.Contains(node.PlanDeliverables.Relations, port) {
			return true
		}
	}
	return false
}

func (draft recordPlanDraftAccess) prepareVisibleDraftDeliverables(ctx context.Context, scope visibleRecordPlanDraftScope,
	values visibleDraftValues, row planningbiz.RecordPlanRow, prior recordPlanDraftCell, requested *planningbiz.RecordPlanDraftDeliverables, revert bool,
) (next, live *planningbiz.RecordPlanDraftDeliverables, err error) {
	if revert {
		requested = values.projectDeliverableEdit(row.ID, prior.Edit.Deliverables, prior.Base.Deliverables)
	}
	if requested == nil {
		return nil, nil, nil
	}
	anchor := values.anchors[row.ID]
	if anchor.config == nil {
		return nil, nil, incompleteRecordPlanScheduleScope()
	}
	next, live = cloneDraftDeliverables(nil), cloneDraftDeliverables(nil)
	for id, desired := range requested.Fields {
		field, _ := anchor.field(id)
		if !values.fields[row.ID][id] || !draft.access.admin && scope.hiddenNodeClaims(row, id, configmodel.ProjectPlanDeliverableRelation{}) {
			return nil, nil, incompleteRecordPlanScheduleScope()
		}
		if !revert {
			if err := workitemmodel.ValidateRecordFieldValueChange(field, anchor.record.Values[id], desired); err != nil {
				return nil, nil, err
			}
		}
		before := anchor.record.Values[id]
		if len(before) == 0 {
			before = json.RawMessage("null")
		}
		live.Fields[id] = before
		if revert {
			desired = before
		}
		next.Fields[id] = desired
	}
	if err := draft.access.checkFieldWrites(ctx, anchor.record, next.Fields); err != nil {
		return nil, nil, err
	}
	var priorLinks map[configmodel.ProjectPlanDeliverableRelation]planningbiz.RecordPlanDraftDeliverableLink
	if prior.Edit.Deliverables != nil {
		priorLinks = draftDeliverableLinks(prior.Edit.Deliverables.Links)
	}
	var priorBase map[configmodel.ProjectPlanDeliverableRelation]planningbiz.RecordPlanDraftDeliverableLink
	if prior.Base.Deliverables != nil {
		priorBase = draftDeliverableLinks(prior.Base.Deliverables.Links)
	}
	for _, link := range requested.Links {
		port := link.ProjectPlanDeliverableRelation
		if _, configured := anchor.relation(port); !configured || !draft.access.admin && scope.hiddenNodeClaims(row, "", port) {
			return nil, nil, incompleteRecordPlanScheduleScope()
		}
		before := append([]string{}, values.live[visibleDraftPort{anchor: anchor.record.ID, ProjectPlanDeliverableRelation: port}]...)
		desired := link.TargetIDs
		if revert {
			desired = values.visibleTargets(row.ID, port, before)
		} else if len(values.visibleTargets(row.ID, port, desired)) != len(desired) {
			return nil, nil, incompleteRecordPlanScheduleScope()
		}
		previous, exists := priorLinks[port]
		if !exists {
			previous.TargetIDs = before
		}
		next.Links = append(next.Links, planningbiz.RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port,
			TargetIDs: values.scopedTargets(row.ID, port, desired, previous.TargetIDs)})
		if captured, exists := priorBase[port]; exists {
			before = values.scopedTargets(row.ID, port, values.visibleTargets(row.ID, port, before), captured.TargetIDs)
		}
		live.Links = append(live.Links, planningbiz.RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: before})
	}
	return next, live, nil
}

func validateNewFieldMembers(ctx context.Context, tx *sql.Tx, tenantID, projectID string, members map[string]struct{}) error {
	if len(members) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members pm
		JOIN tenant_members member ON (member.tenant_id, member.id) = (pm.tenant_id, pm.member_id)
		WHERE (pm.tenant_id, pm.project_id) = ($1, $2) AND pm.member_id = ANY($3::text[])
		AND member.disabled_at IS NULL`, tenantID, projectID, slices.Collect(maps.Keys(members))).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(members) {
		return planningbiz.Invalid("invalid_member_reference", "人员字段新引用的人员必须是当前项目的有效成员")
	}
	return nil
}

func (draft recordPlanDraftAccess) prepareVisibleDraftEdits(ctx context.Context, scope visibleRecordPlanDraftScope,
	cells []recordPlanDraftCell, requested []planningbiz.RecordPlanDraftEdit,
) ([]planningbiz.RecordPlanDraftEdit, map[string]planningbiz.RecordPlanDraftEdit, error) {
	access := draft.access
	var tasks []planningbiz.RecordPlanRow
	recordsToCheck := make(map[string]bool)
	requestedLinks := make(map[workitemmodel.Link]bool)
	for _, edit := range requested {
		row, allowed := scope.rows[edit.RowID]
		if !allowed {
			return nil, nil, incompleteRecordPlanScheduleScope()
		}
		if !scope.durationAllowed(row) && (edit.PlannedDuration != nil || slices.Contains(edit.Revert, planningbiz.PlanDraftDuration)) ||
			(access.actor.IsApplication() || row.Kind == "node" && !row.CanEditDraftAssignees) &&
				(edit.Assignees != nil || slices.Contains(edit.Revert, planningbiz.PlanDraftAssignees)) {
			return nil, nil, recordActionForbidden()
		}
		if row.Kind == "task" {
			row.CanEditTaskDependencies = false
			tasks = append(tasks, row)
			recordsToCheck[row.RecordID] = true
		}
		if edit.Dependencies != nil {
			if err := scope.validateIncomingDependencies(row, *edit.Dependencies); err != nil {
				return nil, nil, err
			}
			for _, edge := range *edit.Dependencies {
				recordsToCheck[scope.endpoints[edge.PredecessorID].RecordID] = true
			}
		}
		if edit.Deliverables != nil {
			for _, link := range edit.Deliverables.Links {
				for _, id := range link.TargetIDs {
					if !validWorkItemID(id) || id == row.RecordID {
						return nil, nil, invalidRecordPlanDeliverables()
					}
					recordsToCheck[id] = true
					requestedLinks[deliverableRelationLink(link.ProjectPlanDeliverableRelation, row.RecordID, id)] = true
				}
			}
		}
	}
	if err := access.requirePlanTaskAncestorsVisible(ctx, slices.Collect(maps.Keys(recordsToCheck))); err != nil {
		if unavailableRecordPlanDraftDetails(err) {
			return nil, nil, incompleteRecordPlanScheduleScope()
		}
		return nil, nil, err
	}
	if err := projectRecordPlanTaskEditAccess(ctx, access, tasks, access.writing); err != nil {
		return nil, nil, err
	}
	if err := draft.lockDraftRequestedLinkGroups(ctx, requestedLinks); err != nil {
		return nil, nil, err
	}
	for _, task := range tasks {
		if !task.CanEditTaskDependencies {
			return nil, nil, recordActionForbidden()
		}
	}

	prior := make(map[string]recordPlanDraftCell, len(cells))
	for _, cell := range cells {
		if _, read := scope.currentCell(cell); read {
			prior[cell.Edit.RowID] = cell
		}
	}
	intents := make([]planningbiz.RecordPlanDraftEdit, 0, len(requested))
	for _, edit := range requested {
		revert := slices.Contains(edit.Revert, planningbiz.PlanDraftDeliverables)
		if edit.Deliverables == nil && !revert {
			continue
		}
		intents = append(intents, edit)
		previous := prior[edit.RowID]
		for _, value := range []*planningbiz.RecordPlanDraftDeliverables{previous.Edit.Deliverables, previous.Base.Deliverables} {
			if value == nil {
				continue
			}
			if !revert {
				wanted := draftDeliverableLinks(edit.Deliverables.Links)
				ports := &planningbiz.RecordPlanDraftDeliverables{}
				for _, link := range value.Links {
					if _, ok := wanted[link.ProjectPlanDeliverableRelation]; ok {
						ports.Links = append(ports.Links, link)
					}
				}
				if len(ports.Links) == 0 {
					continue
				}
				value = ports
			}
			intents = append(intents, planningbiz.RecordPlanDraftEdit{RowID: edit.RowID, Deliverables: value})
		}
	}
	values, err := draft.loadVisibleDraftValues(ctx, scope, intents, true)
	if err != nil {
		return nil, nil, err
	}
	dependencies, err := draft.loadVisibleDraftLiveDependencies(ctx, scope, requested)
	if err != nil {
		return nil, nil, err
	}
	nodeAssignees, nodeEditors, err := draft.loadDraftNodeAssigneeFacts(ctx, scope, requested)
	if err != nil {
		return nil, nil, err
	}
	result := make([]planningbiz.RecordPlanDraftEdit, 0, len(requested))
	details := make(map[string]planningbiz.RecordPlanDraftEdit, len(requested))
	taskMembers := make(map[string]struct{})
	for _, edit := range requested {
		row, previous := scope.rows[edit.RowID], prior[edit.RowID]
		live := planningbiz.RecordPlanDraftEdit{RowID: edit.RowID}
		var rebased planningbiz.RecordPlanDraftRebasedBase
		edit.Revert = slices.Clone(edit.Revert)
		if edit.Assignees != nil {
			if row.Kind == "task" {
				for _, id := range *edit.Assignees {
					taskMembers[id] = struct{}{}
				}
				members := sliceOrEmpty(slices.Sorted(slices.Values(row.AssigneeIDs)))
				live.Assignees = &members
			} else {
				desired := *edit.Assignees
				eligible := make([]string, 0, len(desired))
				for _, id := range desired {
					if nodeEditors[id] {
						eligible = append(eligible, id)
					}
				}
				if len(workitemmodel.AssignableRecordNodeMembers(scope.nodes[row.NodeID], draft.root.RoleAssignments, eligible)) != len(desired) {
					return nil, nil, planningbiz.Invalid("invalid_node_assignee", "节点负责人须为分配范围内具有项目写权限的有效成员")
				}
				members := sliceOrEmpty(nodeAssignees[row.NodeID])
				live.Assignees = &members
			}
		}
		revertDependencies := slices.Contains(edit.Revert, planningbiz.PlanDraftDependencies)
		if edit.Dependencies != nil || revertDependencies {
			current := sliceOrEmpty(dependencies[row.ID])
			kept := current
			if previous.Edit.Dependencies != nil {
				kept = *previous.Edit.Dependencies
			}
			desired := draftDependencyEntries(edit.Dependencies)
			if revertDependencies {
				desired = scope.visibleDependencyList(current)
				edit.Revert = slices.DeleteFunc(edit.Revert, func(field string) bool { return field == planningbiz.PlanDraftDependencies })
			}
			rebased.Dependencies = scope.dependencyBaseForEdit(previous, current, desired, revertDependencies)
			next := scope.scopedDependencies(desired, kept)
			if previous.Base.Dependencies != nil {
				current = scope.scopedDependencies(scope.visibleDependencyList(current), *previous.Base.Dependencies)
			}
			edit.Dependencies, live.Dependencies = &next, &current
		}
		revertDeliverables := slices.Contains(edit.Revert, planningbiz.PlanDraftDeliverables)
		if edit.Deliverables != nil || revertDeliverables {
			if revertDeliverables {
				edit.Revert = slices.DeleteFunc(edit.Revert, func(field string) bool { return field == planningbiz.PlanDraftDeliverables })
			}
			next, current, err := draft.prepareVisibleDraftDeliverables(ctx, scope, values, row, previous, edit.Deliverables, revertDeliverables)
			if err != nil {
				return nil, nil, err
			}
			edit.Deliverables, live.Deliverables = next, current
			if current != nil && previous.Base.Deliverables != nil && previous.Edit.Deliverables != nil {
				rebased.Links = values.linkBasesForEdit(row.ID, current.Links, previous.Base.Deliverables.Links,
					previous.Edit.Deliverables.Links, next.Links, revertDeliverables)
			}
		}
		if rebased.Dependencies != nil || len(rebased.Links) != 0 {
			edit.RebasedBase = &rebased
		}
		if !edit.Empty() || len(edit.Revert) > 0 {
			result = append(result, edit)
			details[edit.RowID] = live
		}
	}
	if err := validateNewFieldMembers(ctx, access.tx, access.tenantID(), access.projectID, taskMembers); err != nil {
		var domain *errs.Error
		if errors.As(err, &domain) && domain.Code == "invalid_member_reference" {
			return nil, nil, planningbiz.Invalid("invalid_assignee", "执行人员必须是当前项目的成员")
		}
		return nil, nil, err
	}
	return result, details, nil
}

func (draft recordPlanDraftAccess) loadDraftNodeAssigneeFacts(ctx context.Context, scope visibleRecordPlanDraftScope,
	requested []planningbiz.RecordPlanDraftEdit,
) (map[string][]string, map[string]bool, error) {
	needed := false
	members := make(map[string]bool)
	for _, edit := range requested {
		if scope.rows[edit.RowID].Kind == "node" && edit.Assignees != nil {
			needed = true
			for _, id := range *edit.Assignees {
				members[id] = true
			}
		}
	}
	if !needed {
		return nil, nil, nil
	}
	access := draft.access
	saved, err := loadRecordNodeAssigneeSets(ctx, access.tx, access.tenantID(), access.projectID, draft.root.ID)
	if err != nil {
		return nil, nil, err
	}
	eligible := make(map[string]bool, len(members))
	if len(members) != 0 {
		editors, err := recordNodeAssignableEditors(ctx, access.tx, access.tenantID(), access.projectID, draft.root.ID, slices.Collect(maps.Keys(members)))
		if err != nil {
			return nil, nil, err
		}
		for _, id := range editors {
			eligible[id] = true
		}
	}
	return saved, eligible, nil
}

func (values visibleDraftValues) linkBasesForEdit(rowID string, live, base, staged, desired []planningbiz.RecordPlanDraftDeliverableLink, revert bool,
) map[configmodel.ProjectPlanDeliverableRelation]planningbiz.RecordPlanDraftDeliverableLink {
	bases, edits, replacements := draftDeliverableLinks(base), draftDeliverableLinks(staged), draftDeliverableLinks(desired)
	result := make(map[configmodel.ProjectPlanDeliverableRelation]planningbiz.RecordPlanDraftDeliverableLink)
	for _, link := range live {
		port := link.ProjectPlanDeliverableRelation
		old, hasBase := bases[port]
		stagedLink, hasEdit := edits[port]
		if !hasBase || !hasEdit {
			continue
		}
		visible := values.visibleTargets(rowID, port, link.TargetIDs)
		priorBase := values.visibleTargets(rowID, port, old.TargetIDs)
		priorEdit := values.visibleTargets(rowID, port, stagedLink.TargetIDs)
		replacement := values.visibleTargets(rowID, port, replacements[port].TargetIDs)
		if !revert && !slices.Equal(priorBase, priorEdit) && !slices.Equal(visible, replacement) {
			continue
		}
		link.TargetIDs = values.scopedTargets(rowID, port, visible, old.TargetIDs)
		result[port] = link
	}
	return result
}
