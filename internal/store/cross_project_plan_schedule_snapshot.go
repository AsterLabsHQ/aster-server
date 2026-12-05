package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

type crossProjectPlanSchedulePart struct {
	ref            CrossProjectPlanReference
	access         recordAccess
	configRevision int64
	snapshot       recordPlanScheduleSnapshot
	items          []RecordPlanScheduleItem
}

type crossProjectPlanScheduleSnapshot struct {
	parts                      []crossProjectPlanSchedulePart
	positions                  map[string]int
	links                      []crossProjectPlanScheduleLink
	dateRules                  []CrossProjectPlanDateRule
	calendar                   TenantWorkCalendar
	changeContainment          *crossProjectPlanChangeContainment
	changePairs                []recordPlanAutoContainmentPair
	discoveredProjectRevisions map[string]int64
}

type crossProjectPlanScheduleLink struct {
	Predecessor CrossProjectPlanEndpoint
	Target      CrossProjectPlanEndpoint
	Kind        string
}

type crossProjectScheduleCoordinates struct {
	projects []string
	records  []string
	nodes    []string
}

func (scope *crossProjectScheduleCoordinates) addRows(projectID string, rows []RecordPlanRow) {
	for _, row := range rows {
		scope.projects = append(scope.projects, projectID)
		scope.records = append(scope.records, row.RecordID)
		scope.nodes = append(scope.nodes, row.NodeID)
	}
}

// Match actual activity coordinates so an editable child plan cannot bypass
// a date constraint recorded against its owner plan.
const crossProjectScheduleScopeSQL = `WITH scope(project_id,record_id,node_id) AS MATERIALIZED (
	SELECT * FROM unnest($2::text[],$3::uuid[],$4::text[])
)`

const crossProjectScheduleIncidentSQL = crossProjectScheduleScopeSQL + `, incident AS (
	SELECT d.id FROM scope s JOIN cross_project_plan_dependencies d
		ON (d.target_project_id,d.target_record_id,d.target_node_id)=(s.project_id,s.record_id,s.node_id)
	WHERE d.tenant_id=$1 AND d.schedule_linked
	UNION ALL
	SELECT d.id FROM scope s JOIN cross_project_plan_dependencies d
		ON (d.predecessor_project_id,d.predecessor_record_id,d.predecessor_node_id)=(s.project_id,s.record_id,s.node_id)
	WHERE d.tenant_id=$1 AND d.schedule_linked
)`

const crossProjectScheduleIncidentRulesSQL = `, incident_rules AS (
	SELECT r.id FROM scope s JOIN cross_project_plan_date_rules r
		ON (r.target_project_id,r.target_record_id,r.target_node_id)=(s.project_id,s.record_id,s.node_id)
	WHERE r.tenant_id=$1
	UNION
	SELECT r.id FROM scope s JOIN cross_project_plan_date_rules r
		ON (r.source_project_id,r.source_record_id,r.source_node_id)=(s.project_id,s.record_id,s.node_id)
	WHERE r.tenant_id=$1
)`

const crossProjectScheduleRulesSQL = crossProjectScheduleIncidentRulesSQL + `, active_rules AS (
	SELECT r.* FROM incident_rules matched
	JOIN cross_project_plan_date_rules r ON (r.tenant_id,r.id)=($1,matched.id)
	JOIN records source ON (source.tenant_id,source.project_id,source.id)=(r.tenant_id,r.source_project_id,r.source_record_id)
	JOIN records target ON (target.tenant_id,target.project_id,target.id)=(r.tenant_id,r.target_project_id,r.target_record_id)
	JOIN records source_root ON (source_root.tenant_id,source_root.project_id,source_root.id)=(r.tenant_id,r.source_project_id,r.source_root_record_id)
	JOIN records target_root ON (target_root.tenant_id,target_root.project_id,target_root.id)=(r.tenant_id,r.target_project_id,r.target_root_record_id)
	WHERE source.archived_at IS NULL AND target.archived_at IS NULL
		AND source_root.archived_at IS NULL AND target_root.archived_at IS NULL
)`

// Lifecycle predicates belong after incident projects have been admitted. The
// raw rule projects are sufficient for authorization without loading endpoints.
func loadCrossProjectScheduleIncidentRuleProjects(ctx context.Context, tx *sql.Tx, tenantID string,
	scope crossProjectScheduleCoordinates,
) ([]string, error) {
	return queryRows(ctx, tx, func(row scanner) (string, error) {
		var projectID string
		err := row.Scan(&projectID)
		return projectID, err
	}, crossProjectScheduleScopeSQL+crossProjectScheduleIncidentRulesSQL+`, rule_projects AS (
		SELECT r.source_project_id,r.target_project_id FROM incident_rules i
		JOIN cross_project_plan_date_rules r ON (r.tenant_id,r.id)=($1,i.id)
	)
	SELECT source_project_id FROM rule_projects
	UNION
	SELECT target_project_id FROM rule_projects`, tenantID, scope.projects, scope.records, scope.nodes)
}

func hasCrossProjectPlanScheduleLinks(ctx context.Context, access recordAccess, scope crossProjectScheduleCoordinates) (bool, error) {
	if len(scope.records) == 0 {
		return false, nil
	}
	var linked bool
	err := access.tx.QueryRowContext(ctx, crossProjectScheduleIncidentSQL+crossProjectScheduleRulesSQL+`
	SELECT EXISTS (SELECT 1 FROM incident) OR EXISTS (SELECT 1 FROM active_rules)`,
		access.actor.TenantID, scope.projects, scope.records, scope.nodes).Scan(&linked)
	return linked, err
}

func loadCrossProjectPlanScheduleDateRules(ctx context.Context, tx *sql.Tx, tenantID string, scope crossProjectScheduleCoordinates) ([]CrossProjectPlanDateRule, error) {
	return queryRows(ctx, tx, func(row scanner) (CrossProjectPlanDateRule, error) {
		var rule CrossProjectPlanDateRule
		var source, target planActivityEndpoint
		err := row.Scan(&rule.ID,
			&rule.Source.ProjectID, &rule.Source.RootRecordID, &source.recordID, &source.nodeID,
			&rule.Target.ProjectID, &rule.Target.RootRecordID, &target.recordID, &target.nodeID,
			&rule.SourceDate, &rule.TargetDate, &rule.OffsetWorkdays)
		rule.Source.ActivityID, rule.Target.ActivityID = source.id(), target.id()
		return rule, err
	}, crossProjectScheduleScopeSQL+crossProjectScheduleRulesSQL+`
	SELECT id::text,source_project_id,source_root_record_id,source_record_id,source_node_id,
		target_project_id,target_root_record_id,target_record_id,target_node_id,source_date,target_date,offset_workdays
	FROM active_rules ORDER BY id`, tenantID, scope.projects, scope.records, scope.nodes)
}

func loadCrossProjectPlanScheduleLinks(ctx context.Context, tx *sql.Tx, tenantID string, scope crossProjectScheduleCoordinates) ([]crossProjectPlanScheduleLink, error) {
	return queryRows(ctx, tx, func(row scanner) (crossProjectPlanScheduleLink, error) {
		var link crossProjectPlanScheduleLink
		var predecessor, target planActivityEndpoint
		err := row.Scan(&link.Predecessor.ProjectID, &link.Predecessor.RootRecordID, &predecessor.recordID, &predecessor.nodeID,
			&link.Target.ProjectID, &link.Target.RootRecordID, &target.recordID, &target.nodeID, &link.Kind)
		link.Predecessor.ActivityID, link.Target.ActivityID = predecessor.id(), target.id()
		return link, err
	}, crossProjectScheduleIncidentSQL+`
	SELECT d.predecessor_project_id,d.predecessor_root_record_id,d.predecessor_record_id,d.predecessor_node_id,
		d.target_project_id,d.target_root_record_id,d.target_record_id,d.target_node_id,d.kind
	FROM (SELECT DISTINCT id FROM incident) matched
	JOIN cross_project_plan_dependencies d ON (d.tenant_id,d.id)=($1,matched.id)
	ORDER BY d.id`, tenantID, scope.projects, scope.records, scope.nodes)
}

func crossProjectScheduleRowID(projectID, rowID string) string {
	return projectID + "/" + rowID
}

func (snapshot crossProjectPlanScheduleSnapshot) locate(endpoint CrossProjectPlanEndpoint) (string, int, bool) {
	key := crossProjectScheduleRowID(endpoint.ProjectID, endpoint.ActivityID)
	index, found := snapshot.positions[key]
	return key, index, found && snapshot.parts[index].ref.RecordID == endpoint.RootRecordID
}

func (s *Store) loadCrossProjectPlanScheduleSnapshot(ctx context.Context, tx *sql.Tx, actor Principal, configRevisions map[string]int64,
	plans []CrossProjectPlanReference, writing bool) (crossProjectPlanScheduleSnapshot, error) {
	return s.loadCrossProjectPlanScheduleSnapshotWithRuleProjectFence(ctx, tx, actor, configRevisions, plans, writing, false)
}

func (s *Store) loadCrossProjectPlanScheduleSnapshotWithRuleProjectFence(ctx context.Context, tx *sql.Tx, actor Principal,
	configRevisions map[string]int64, plans []CrossProjectPlanReference, writing, requireLockedRuleProjects bool,
) (crossProjectPlanScheduleSnapshot, error) {
	if err := requirePlanTopology(ctx, tx, actor.TenantID); err != nil {
		return crossProjectPlanScheduleSnapshot{}, err
	}
	snapshot := crossProjectPlanScheduleSnapshot{
		parts: make([]crossProjectPlanSchedulePart, 0, len(plans)), positions: make(map[string]int),
	}
	calendar, err := s.loadTenantWorkCalendar(ctx, tx, actor.TenantID)
	if err != nil {
		return crossProjectPlanScheduleSnapshot{}, err
	}
	snapshot.calendar = calendar
	var scope crossProjectScheduleCoordinates
	for _, ref := range plans {
		access, err := loadRecordAccess(ctx, tx, actor, ref.ProjectID)
		if err != nil {
			return crossProjectPlanScheduleSnapshot{}, err
		}
		access.writing = writing
		local, err := loadRecordPlanSchedulePart(ctx, access, ref.RecordID)
		if err != nil {
			return crossProjectPlanScheduleSnapshot{}, err
		}
		if err := snapshot.appendPart(ref, access, configRevisions[ref.ProjectID], local); err != nil {
			return crossProjectPlanScheduleSnapshot{}, err
		}
		scope.addRows(ref.ProjectID, local.rows)
	}
	if requireLockedRuleProjects {
		projects, err := loadCrossProjectScheduleIncidentRuleProjects(ctx, tx, actor.TenantID, scope)
		if err != nil {
			return crossProjectPlanScheduleSnapshot{}, err
		}
		for _, projectID := range projects {
			if _, locked := configRevisions[projectID]; !locked {
				return crossProjectPlanScheduleSnapshot{}, incompleteRecordPlanScheduleScope()
			}
		}
	}
	if err := snapshot.loadRelations(ctx, tx, actor.TenantID, scope); err != nil {
		return crossProjectPlanScheduleSnapshot{}, err
	}
	return snapshot, nil
}

func (snapshot *crossProjectPlanScheduleSnapshot) appendPart(ref CrossProjectPlanReference, access recordAccess, revision int64, local recordPlanScheduleSnapshot) error {
	if len(snapshot.positions)+len(local.rows) > maxRecordPlanScheduleRows {
		return invalid("invalid_record_plan_schedule", "跨项目排期的活动数量超出上限")
	}
	for _, row := range local.rows {
		key := crossProjectScheduleRowID(ref.ProjectID, row.ID)
		if _, duplicate := snapshot.positions[key]; duplicate {
			return invalid("invalid_record_plan_schedule", "选择的计划表包含相同的活动")
		}
		snapshot.positions[key] = len(snapshot.parts)
	}
	local.calendar = snapshot.calendar
	snapshot.parts = append(snapshot.parts, crossProjectPlanSchedulePart{
		ref: ref, access: access, configRevision: revision, snapshot: local,
	})
	return nil
}

func (snapshot *crossProjectPlanScheduleSnapshot) loadRelations(ctx context.Context, tx *sql.Tx, tenantID string, scope crossProjectScheduleCoordinates) error {
	links, err := loadCrossProjectPlanScheduleLinks(ctx, tx, tenantID, scope)
	if err != nil {
		return err
	}
	rules, err := loadCrossProjectPlanScheduleDateRules(ctx, tx, tenantID, scope)
	if err != nil {
		return err
	}
	snapshot.links, snapshot.dateRules = links, rules
	return snapshot.requireLinkedScope(ctx)
}

func (snapshot crossProjectPlanScheduleSnapshot) requireLinkedScope(ctx context.Context) error {
	neighbors := make([][]int, len(snapshot.parts))
	connect := func(from, to int) {
		neighbors[from] = append(neighbors[from], to)
		neighbors[to] = append(neighbors[to], from)
	}
	for index, part := range snapshot.parts {
		for _, edge := range part.snapshot.edges {
			from, fromFound := snapshot.positions[crossProjectScheduleRowID(part.ref.ProjectID, edge.From)]
			to, toFound := snapshot.positions[crossProjectScheduleRowID(part.ref.ProjectID, edge.To)]
			if !fromFound || !toFound {
				return incompleteRecordPlanScheduleScope()
			}
			// An incident edge can be returned from both participating roots.
			if from != to && from == index {
				connect(from, to)
			}
		}
	}
	type endpointFamily struct {
		part int
		node bool
	}
	checked := make(map[endpointFamily]bool)
	resolve := func(endpoint CrossProjectPlanEndpoint) (int, error) {
		_, index, found := snapshot.locate(endpoint)
		activity, valid := parsePlanActivityEndpoint(endpoint.ActivityID)
		if !found || !valid {
			return 0, incompleteRecordPlanScheduleScope()
		}
		// Local snapshots already validate every row and its path to the plan
		// root. Check the additional root rules once for task endpoints and
		// once for node endpoints in each selected plan.
		family := endpointFamily{part: index, node: activity.nodeID != ""}
		if checked[family] {
			return index, nil
		}
		access := snapshot.parts[index].access
		if err := requireCrossProjectPlanEndpoint(ctx, access, endpoint.RootRecordID, activity); err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Status == http.StatusNotFound {
				return 0, incompleteRecordPlanScheduleScope()
			}
			return 0, err
		}
		checked[family] = true
		return index, nil
	}
	connectEndpoints := func(source, target CrossProjectPlanEndpoint) error {
		from, err := resolve(source)
		if err != nil {
			return err
		}
		to, err := resolve(target)
		if err != nil {
			return err
		}
		connect(from, to)
		return nil
	}
	for _, edge := range snapshot.links {
		if err := connectEndpoints(edge.Predecessor, edge.Target); err != nil {
			return err
		}
	}
	for _, rule := range snapshot.dateRules {
		if err := connectEndpoints(rule.Source, rule.Target); err != nil {
			return err
		}
	}
	reached := map[int]bool{0: true}
	queue := []int{0}
	for head := 0; head < len(queue); head++ {
		for _, next := range neighbors[queue[head]] {
			if !reached[next] {
				reached[next] = true
				queue = append(queue, next)
			}
		}
	}
	if len(reached) != len(snapshot.parts) {
		return incompleteRecordPlanScheduleScope()
	}
	return nil
}

func (snapshot crossProjectPlanScheduleSnapshot) previewHash(input CrossProjectPlanScheduleInput) (string, error) {
	return snapshot.fingerprint(input, recordPlanScheduleAlgorithmVersion)
}

func (snapshot crossProjectPlanScheduleSnapshot) undoFence() (string, error) {
	// A receipt restores exact stored dates, so planner-only version changes do not invalidate it.
	return snapshot.fingerprint(CrossProjectPlanScheduleInput{}, 0)
}

func (snapshot crossProjectPlanScheduleSnapshot) fingerprint(input CrossProjectPlanScheduleInput, algorithmVersion int) (string, error) {
	payload := struct {
		Version   int
		Input     CrossProjectPlanScheduleInput
		Plans     []string
		Links     []crossProjectPlanScheduleLink
		DateRules []CrossProjectPlanDateRule `json:",omitempty"`
	}{Version: 1, Input: input, Links: snapshot.links, DateRules: snapshot.dateRules}
	for _, part := range snapshot.parts {
		hash, err := part.snapshot.fingerprint(part.access, part.configRevision, RecordPlanScheduleInput{}, algorithmVersion)
		if err != nil {
			return "", err
		}
		payload.Plans = append(payload.Plans, hash)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}

func (snapshot crossProjectPlanScheduleSnapshot) scheduleEdges() []recordPlanScheduleEdge {
	var edges []recordPlanScheduleEdge
	for index, part := range snapshot.parts {
		for _, edge := range part.snapshot.edges {
			edge.From = crossProjectScheduleRowID(part.ref.ProjectID, edge.From)
			edge.To = crossProjectScheduleRowID(part.ref.ProjectID, edge.To)
			// Keep one copy of the native edge from its predecessor's plan.
			if snapshot.positions[edge.From] != index {
				continue
			}
			if edge.Rule != nil {
				rule := *edge.Rule
				rule.SourceRowID, rule.TargetRowID = edge.From, edge.To
				edge.Rule = &rule
			}
			edges = append(edges, edge)
		}
	}
	for _, link := range snapshot.links {
		edges = append(edges, recordPlanScheduleEdge{
			From: crossProjectScheduleRowID(link.Predecessor.ProjectID, link.Predecessor.ActivityID),
			To:   crossProjectScheduleRowID(link.Target.ProjectID, link.Target.ActivityID),
			Kind: link.Kind,
		})
	}
	for _, rule := range snapshot.dateRules {
		from := crossProjectScheduleRowID(rule.Source.ProjectID, rule.Source.ActivityID)
		to := crossProjectScheduleRowID(rule.Target.ProjectID, rule.Target.ActivityID)
		edges = append(edges, recordPlanScheduleEdge{From: from, To: to, Rule: &RecordPlanDateRule{
			SourceRowID: from, SourceDate: rule.SourceDate, TargetRowID: to, TargetDate: rule.TargetDate,
			OffsetWorkdays: rule.OffsetWorkdays,
		}})
	}
	return edges
}

func (snapshot crossProjectPlanScheduleSnapshot) requireAcyclic() error {
	if recordPlanDateRuleCycle(snapshot.scheduleEdges()) {
		return conflict("record_plan_schedule_cycle", "日期规则与计划表依赖组合后不能成环")
	}
	return nil
}

func (snapshot crossProjectPlanScheduleSnapshot) qualifiedRows() []RecordPlanRow {
	rows := make([]RecordPlanRow, 0, len(snapshot.positions))
	for _, part := range snapshot.parts {
		for _, row := range part.snapshot.rows {
			row.ID = crossProjectScheduleRowID(part.ref.ProjectID, row.ID)
			rows = append(rows, row)
		}
	}
	return rows
}

func (snapshot *crossProjectPlanScheduleSnapshot) plan(ctx context.Context, input CrossProjectPlanScheduleInput) error {
	rows := snapshot.qualifiedRows()
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	request, err := snapshot.planRequest(input, byID)
	if err != nil {
		return err
	}
	edges := snapshot.scheduleEdges()
	var items []RecordPlanScheduleItem
	if request.Change != nil && len(snapshot.changePairs) != 0 {
		items, err = planRecordScheduleChangeWithContainment(ctx, newWorkCalendarEvaluator(snapshot.calendar), rows, edges,
			*request.Change, recordPlanScheduleChangeStep(input.Direction), snapshot.changePairs)
	} else {
		items, err = planNormalizedRecordSchedule(ctx, snapshot.calendar, rows, edges, request)
	}
	if err != nil {
		return err
	}
	for index := range snapshot.parts {
		snapshot.parts[index].items = make([]RecordPlanScheduleItem, 0, len(snapshot.parts[index].snapshot.rows))
	}
	for _, item := range items {
		row := byID[item.RowID]
		if item.Changed && row.Kind == "task" && !row.CanEditTaskDependencies {
			return recordActionForbidden()
		}
		part := &snapshot.parts[snapshot.positions[item.RowID]]
		_, item.RowID, _ = strings.Cut(item.RowID, "/")
		part.items = append(part.items, item)
	}
	return nil
}

func (snapshot crossProjectPlanScheduleSnapshot) validateMilestoneTaskDates(ctx context.Context) error {
	for _, part := range snapshot.parts {
		if err := validateRecordPlanMilestoneTaskChanges(ctx, part.access, part.snapshot.rows, part.items); err != nil {
			return err
		}
	}
	return nil
}

func (snapshot crossProjectPlanScheduleSnapshot) planRequest(input CrossProjectPlanScheduleInput, rows map[string]RecordPlanRow) (RecordPlanScheduleInput, error) {
	request := RecordPlanScheduleInput{AnchorDate: input.AnchorDate, Direction: input.Direction}
	if change := input.Change; change != nil {
		rowID, part, found := snapshot.locate(change.CrossProjectPlanEndpoint)
		if !found {
			return RecordPlanScheduleInput{}, invalid("invalid_record_plan_schedule", "单项调整须引用本次选择的活动和计划表")
		}
		local := change.recordPlanChange(rowID)
		if err := requireRecordPlanScheduleChangeOrigin(rows[rowID], snapshot.parts[part].snapshot.settings.Revision, local); err != nil {
			return RecordPlanScheduleInput{}, err
		}
		for _, endpoint := range change.Keep {
			key, _, found := snapshot.locate(endpoint)
			if !found {
				return RecordPlanScheduleInput{}, invalid("invalid_record_plan_schedule", "保留日期须引用本次选择的活动和计划表")
			}
			local.KeepRowIDs = append(local.KeepRowIDs, key)
		}
		request.Change = &local
		return request, nil
	}
	for _, duration := range input.Durations {
		key, _, found := snapshot.locate(duration.CrossProjectPlanEndpoint)
		if !found {
			return RecordPlanScheduleInput{}, invalid("invalid_record_plan_schedule", "工期设置须引用本次选择的活动和计划表")
		}
		request.Durations = append(request.Durations, RecordPlanScheduleDuration{RowID: key, Workdays: duration.Workdays})
	}
	for _, endpoint := range input.Fixed {
		key, _, found := snapshot.locate(endpoint)
		if !found {
			return RecordPlanScheduleInput{}, invalid("invalid_record_plan_schedule", "固定日期须引用本次选择的活动和计划表")
		}
		request.FixedRowIDs = append(request.FixedRowIDs, key)
	}
	return request, nil
}

func (snapshot crossProjectPlanScheduleSnapshot) previewItems(items []RecordPlanScheduleItem) []CrossProjectPlanScheduleItem {
	result := make([]CrossProjectPlanScheduleItem, 0, len(items))
	for _, item := range items {
		var related []CrossProjectPlanEndpoint
		for _, key := range item.RelatedRowIDs {
			part := snapshot.parts[snapshot.positions[key]]
			_, rowID, _ := strings.Cut(key, "/")
			related = append(related, CrossProjectPlanEndpoint{ProjectID: part.ref.ProjectID, RootRecordID: part.ref.RecordID, ActivityID: rowID})
		}
		item.RelatedRowIDs = nil
		result = append(result, CrossProjectPlanScheduleItem{RecordPlanScheduleItem: item, RelatedActivities: related})
	}
	return result
}
