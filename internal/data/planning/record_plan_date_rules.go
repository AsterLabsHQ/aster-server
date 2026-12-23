package planning

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

const maxRecordPlanDateRules = planningmodel.MaxRecordPlanDateRules

type recordPlanScheduleEdge struct {
	From string
	To   string
	Kind string
	Rule *planningbiz.RecordPlanDateRule
}

func incompleteRecordPlanScheduleScope() error {
	return conflict("record_plan_schedule_incomplete_scope", "无法对当前计划表进行完整排期，请检查计划范围和依赖")
}

// UpdateRecordPlanDateRules replaces or clears a plan's explicit date-rule override.
func (s *Service) UpdateRecordPlanDateRules(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, input planningbiz.UpdateRecordPlanDateRulesInput) (planningbiz.UpdateRecordPlanDateRulesResult, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	if !input.RecordRevision.Valid() || !input.Revision.Valid() {
		return planningbiz.UpdateRecordPlanDateRulesResult{}, planningbiz.Invalid("invalid_revision", "须提供有效的工作项和计划表修订号")
	}
	rules, err := planningmodel.NormalizeRecordPlanDateRules(input.Rules)
	if err != nil {
		return planningbiz.UpdateRecordPlanDateRulesResult{}, err
	}
	var result planningbiz.UpdateRecordPlanDateRulesResult
	err = s.writeCompleteProject(ctx, actor, projectID, completePlanSettingsAuthorityRequired(), func(access planAccess, _ int64) error {
		tx := access.tx
		root, err := requireRecordPlanScheduleRoot(ctx, access, recordID)
		if err != nil {
			return err
		}
		settings, err := loadRecordPlanSettings(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		rows, flow, err := loadCompleteRecordPlanScheduleRows(ctx, access, root, settings)
		if err != nil {
			return err
		}
		if err := requireRecordPlanLivePublication(ctx, access, root, flow); err != nil {
			return err
		}
		if err := requireRecordPlanDateRuleAccess(ctx, access, rows, settings.DateRules); err != nil {
			return err
		}
		inherited, err := loadEffectiveRecordPlanDateRules(ctx, tx, actor.TenantID(), projectID, root.ID, flow, nil)
		if err != nil {
			return err
		}
		previous := selectRecordPlanDateRules(inherited, settings.DateRules)
		effective := selectRecordPlanDateRules(inherited, rules)
		if len(effective) > 0 {
			if err := validateRecordPlanDateRuleGraph(ctx, access, root.ID, rows, effective); err != nil {
				return err
			}
		}
		if err := requireRecordPlanDateRuleTargetEdits(ctx, access, previous, effective); err != nil {
			return err
		}
		if err := access.requireWorkItemRevision(ctx, root.ID, input.RecordRevision); err != nil {
			return err
		}
		pin, err := access.loadRecordPlanSettingsPin(ctx, root.ID)
		if err != nil {
			return err
		}
		result.Revision = settings.Revision
		result.SettingsRevision = pin.revision(access, root.ID, settings.Revision)
		if result.SettingsRevision != input.Revision {
			return staleRecordPlanSettings()
		}
		if sameRecordPlanDateRules(settings.DateRules, rules) {
			return nil
		}
		settings.DateRules = rules
		settings.Revision++
		if err := insertRecordPlanRevision(ctx, access, root.ID, settings); err != nil {
			return err
		}
		result.Revision = settings.Revision
		result.SettingsRevision = pin.revision(access, root.ID, settings.Revision)
		return access.appendEvent(ctx, "work_item.plan_updated", "work_item_plan", root.ID, settings.Revision,
			map[string]any{"planRevision": settings.Revision, "recordRevision": root.Revision})
	})
	if err != nil {
		return planningbiz.UpdateRecordPlanDateRulesResult{}, err
	}
	return result, nil
}

func sameRecordPlanDateRules(a, b *[]planningbiz.RecordPlanDateRule) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return slices.Equal(*a, *b)
}

func compareRecordPlanRuleEndpoints(a, b planningbiz.RecordPlanDateRule) int {
	return cmp.Or(cmp.Compare(a.SourceRowID, b.SourceRowID), cmp.Compare(a.TargetRowID, b.TargetRowID),
		cmp.Compare(a.SourceDate, b.SourceDate), cmp.Compare(a.TargetDate, b.TargetDate))
}

func requireRecordPlanScheduleRoot(ctx context.Context, access planAccess, rootID string) (workitemmodel.Record, error) {
	actor, projectID, tx := access.actor, access.projectID, access.tx
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false); err != nil {
			return workitemmodel.Record{}, err
		}
	}
	if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
		return workitemmodel.Record{}, err
	}
	root, err := findRecord(ctx, tx, actor.TenantID(), projectID, rootID)
	if err != nil {
		return workitemmodel.Record{}, err
	}
	action, err := access.loadRecordActionAccess(ctx, rootID)
	if err != nil {
		return workitemmodel.Record{}, err
	}
	if err := action.require(ctx, access, root, action.policy.Update, access.writing); err != nil {
		return workitemmodel.Record{}, err
	}
	return root, nil
}

func loadCompleteRecordPlanScheduleRows(ctx context.Context, access planAccess, root workitemmodel.Record, settings planningbiz.RecordPlanSettings) ([]planningbiz.RecordPlanRow, *workitemmodel.RecordFlowSnapshot, error) {
	records, truncated, err := selectRecordPlanRows(ctx, access, root.ID)
	if err != nil {
		return nil, nil, err
	}
	if truncated {
		return nil, nil, incompleteRecordPlanScheduleScope()
	}
	if !access.visibleOnly {
		if err := requireCompleteRecordPlanScheduleTree(ctx, access, root.ID, records); err != nil {
			return nil, nil, err
		}
	}
	activities, flow, err := projectRecordPlanActivities(ctx, access, root, settings)
	if err != nil {
		return nil, nil, err
	}
	if access.visibleOnly && flow != nil && flow.NodeFlow != nil {
		if err := projectRecordPlanNodeDateAccess(ctx, access, root, *flow, activities); err != nil {
			return nil, nil, err
		}
		activities = planRowsWithVisibleSchedule(activities)
	}
	rows := orderRecordPlanRows(root.ID, records, activities)
	rows = slices.DeleteFunc(rows, func(row planningbiz.RecordPlanRow) bool { return row.Kind != "task" && row.Kind != "node" })
	if err := projectRecordPlanPlannedDurations(ctx, access.tx, access.actor.TenantID(), access.projectID, rows); err != nil {
		return nil, nil, err
	}
	return rows, flow, nil
}

const sqlCompleteRecordPlanScheduleTree = `WITH RECURSIVE plan_tree(id) AS (
		SELECT $3::uuid
		UNION ALL
		SELECT child.id FROM plan_tree parent
		CROSS JOIN LATERAL (
			SELECT t.id FROM tasks t
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(t.tenant_id,t.project_id,t.id)
			WHERE (t.tenant_id,t.project_id,t.owner_id)=($1,$2,parent.id)
				AND t.id<>$3 AND r.archived_at IS NULL AND r.deleted_at IS NULL
			ORDER BY t.id LIMIT $4
		) child
	) SELECT id FROM plan_tree LIMIT $4`

func requireCompleteRecordPlanScheduleTree(ctx context.Context, access planAccess, rootID string, visible []planningbiz.RecordPlanRow) error {
	var total int
	err := access.tx.QueryRowContext(ctx, `SELECT count(*) FROM (`+sqlCompleteRecordPlanScheduleTree+`) selected`,
		access.actor.TenantID(), access.projectID, rootID, planningmodel.MaxRecordPlanDescendants+2).Scan(&total)
	if err != nil {
		return err
	}
	if total != len(visible) {
		return incompleteRecordPlanScheduleScope()
	}
	if !access.writing || access.admin || access.actor.IsApplication() {
		return nil
	}
	ids := make([]string, 0, len(visible)-1)
	for _, row := range visible {
		if row.RecordID != rootID {
			ids = append(ids, row.RecordID)
		}
	}
	if err := access.requirePlanTaskAncestorsVisible(ctx, ids); err != nil {
		var domain *errs.Error
		if errors.As(err, &domain) && domain.Code == "task_dependency_endpoint_not_found" {
			return incompleteRecordPlanScheduleScope()
		}
		return err
	}
	return nil
}

func intrinsicRecordPlanScheduleEdges(rootID string, rows []planningbiz.RecordPlanRow) []recordPlanScheduleEdge {
	edges := make([]recordPlanScheduleEdge, 0)
	var nodeIDs []string
	rootIsTask := false
	for _, row := range rows {
		if row.Kind == "node" {
			nodeIDs = append(nodeIDs, row.NodeID)
			for _, predecessor := range row.PredecessorIDs {
				edges = append(edges, recordPlanScheduleEdge{From: predecessor, To: row.ID, Kind: taskDependencyFinishToStart})
			}
		} else if row.Kind == "task" && row.RecordID == rootID {
			rootIsTask = true
		}
	}
	if rootIsTask {
		rootTaskID := planningmodel.RecordPlanRowID(rootID)
		for _, nodeID := range nodeIDs {
			node := planningmodel.PlanActivityEndpoint{RecordID: rootID, NodeID: nodeID}
			edges = append(edges, recordPlanScheduleEdge{From: node.ID(), To: rootTaskID, Kind: taskDependencyFinishToFinish})
		}
	}
	return edges
}

func loadIncidentRecordPlanScheduleEdges(ctx context.Context, access planAccess, rootID string, rows []planningbiz.RecordPlanRow) ([]recordPlanScheduleEdge, []recordPlanScheduleEdge, error) {
	taskIDs := make([]string, 0, len(rows))
	var nodeIDs []string
	for _, row := range rows {
		if row.Kind == "node" {
			nodeIDs = append(nodeIDs, row.NodeID)
		} else {
			taskIDs = append(taskIDs, row.RecordID)
		}
	}
	edges := intrinsicRecordPlanScheduleEdges(rootID, rows)
	_qRows, _qErr := access.tx.QueryContext(ctx, `SELECT edge.predecessor_id, ''::text, edge.task_id, ''::text, edge.kind
		FROM task_dependencies edge
		JOIN records target ON (target.tenant_id,target.project_id,target.id)=(edge.tenant_id,edge.project_id,edge.task_id)
		WHERE (edge.tenant_id,edge.project_id)=($1,$2) AND target.archived_at IS NULL AND target.deleted_at IS NULL AND edge.schedule_linked
			AND (edge.task_id=ANY($3::uuid[]) OR edge.predecessor_id=ANY($3::uuid[]))
		UNION ALL
		SELECT edge.predecessor_record_id, edge.predecessor_node_id, edge.target_record_id, edge.target_node_id, edge.kind
		FROM record_plan_activity_dependencies edge
		JOIN records target ON (target.tenant_id,target.project_id,target.id)=(edge.tenant_id,edge.project_id,edge.target_record_id)
		WHERE (edge.tenant_id,edge.project_id)=($1,$2) AND target.archived_at IS NULL AND target.deleted_at IS NULL AND edge.schedule_linked
			AND ((edge.target_record_id=ANY($3::uuid[]) AND edge.target_node_id='')
				OR (edge.predecessor_record_id=ANY($3::uuid[]) AND edge.predecessor_node_id='')
				OR (edge.target_record_id=$4 AND edge.target_node_id=ANY($5::text[]))
				OR (edge.predecessor_record_id=$4 AND edge.predecessor_node_id=ANY($5::text[])))`, access.actor.TenantID(), access.projectID, taskIDs, rootID, nodeIDs)
	persisted, err := scanRows(_qRows, _qErr, func(row scanner) (recordPlanScheduleEdge, error) {
		var predecessor, target planningmodel.PlanActivityEndpoint
		var kind string
		err := row.Scan(&predecessor.RecordID, &predecessor.NodeID, &target.RecordID, &target.NodeID, &kind)
		return recordPlanScheduleEdge{From: predecessor.ID(), To: target.ID(), Kind: kind}, err
	})
	if err != nil {
		return nil, nil, err
	}
	if access.visibleOnly {
		byID := indexBy(rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
		persisted = slices.DeleteFunc(persisted, func(edge recordPlanScheduleEdge) bool {
			return byID[edge.From].ID == "" || byID[edge.To].ID == ""
		})
	}
	edges = append(edges, persisted...)
	slices.SortFunc(edges, func(a, b recordPlanScheduleEdge) int {
		if from := cmp.Compare(a.From, b.From); from != 0 {
			return from
		}
		if to := cmp.Compare(a.To, b.To); to != 0 {
			return to
		}
		return cmp.Compare(a.Kind, b.Kind)
	})
	return slices.Compact(edges), persisted, nil
}

func loadRecordPlanScheduleEdges(ctx context.Context, access planAccess, rootID string, rows []planningbiz.RecordPlanRow) ([]recordPlanScheduleEdge, error) {
	edges, _, err := loadIncidentRecordPlanScheduleEdges(ctx, access, rootID, rows)
	if err != nil {
		return nil, err
	}
	byID := indexBy(rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	for _, edge := range edges {
		_, fromInside := byID[edge.From]
		_, toInside := byID[edge.To]
		if !fromInside || !toInside {
			return nil, incompleteRecordPlanScheduleScope()
		}
	}
	return edges, nil
}

func requireRecordPlanDateRuleAccess(ctx context.Context, access planAccess, rows []planningbiz.RecordPlanRow, rules *[]planningbiz.RecordPlanDateRule) error {
	if rules == nil || len(projectRecordPlanDateRules(rows, *rules)) == len(*rules) {
		return nil
	}
	byID := indexBy(rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	checked := make(map[string]bool)
	for _, rule := range *rules {
		for _, rowID := range []string{rule.SourceRowID, rule.TargetRowID} {
			if byID[rowID].ID != "" || checked[rowID] {
				continue
			}
			endpoint, valid := planningmodel.ParseActivityEndpoint(rowID)
			if !valid {
				return incompleteRecordPlanScheduleScope()
			}
			if err := access.requireRecordVisibility(ctx, endpoint.RecordID, false); err != nil {
				var domain *errs.Error
				if errors.As(err, &domain) && domain.Status == 404 {
					return incompleteRecordPlanScheduleScope()
				}
				return err
			}
			checked[rowID] = true
		}
	}
	return nil
}

func selectRecordPlanDateRules(inherited []planningbiz.RecordPlanDateRule, override *[]planningbiz.RecordPlanDateRule) []planningbiz.RecordPlanDateRule {
	if override != nil {
		return *override
	}
	return inherited
}

func loadEffectiveRecordPlanDateRules(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, flow *workitemmodel.RecordFlowSnapshot, override *[]planningbiz.RecordPlanDateRule) ([]planningbiz.RecordPlanDateRule, error) {
	var flowRules []planningbiz.RecordPlanDateRule
	if flow != nil && flow.NodeFlow != nil {
		prefix := "node:" + rootID + ":"
		for _, rule := range flow.NodeFlow.ScheduleRules {
			flowRules = append(flowRules, planningbiz.RecordPlanDateRule{
				SourceRowID: prefix + rule.SourceNodeID, SourceDate: rule.SourceDate,
				TargetRowID: prefix + rule.TargetNodeID, TargetDate: rule.TargetDate, OffsetWorkdays: rule.OffsetWorkdays,
			})
		}
	}
	return loadEffectiveRecordPlanDateRulesWithFlow(ctx, tx, tenantID, projectID, rootID, flowRules, override)
}

func loadEffectiveRecordPlanDateRulesWithFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, flowRules []planningbiz.RecordPlanDateRule, override *[]planningbiz.RecordPlanDateRule) ([]planningbiz.RecordPlanDateRule, error) {
	if override != nil {
		return *override, nil
	}
	rules, err := loadRecordPlanTemplateDateRules(ctx, tx, tenantID, projectID, rootID)
	if err != nil {
		return nil, err
	}
	rules = append(rules, flowRules...)
	if len(rules) > maxRecordPlanDateRules {
		return nil, conflict("record_plan_date_rules_limit", "计划表最多生效 250 条日期规则")
	}
	slices.SortFunc(rules, compareRecordPlanRuleEndpoints)
	return rules, nil
}

func loadRecordPlanTemplateDateRules(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string) ([]planningbiz.RecordPlanDateRule, error) {
	_qRows, _qErr := tx.QueryContext(ctx, `SELECT source.id, rule.source_node_id, rule.source_date, target.id, rule.target_node_id, rule.target_date, rule.offset_workdays
		FROM records r JOIN record_plan_template_date_rules rule ON
			(rule.tenant_id, rule.project_id, rule.parent_id) = (r.tenant_id, r.project_id, r.id)
		JOIN records source ON (source.tenant_id, source.project_id, source.id) = (rule.tenant_id, rule.project_id, rule.source_id)
		JOIN records target ON (target.tenant_id, target.project_id, target.id) = (rule.tenant_id, rule.project_id, rule.target_id)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3) AND source.archived_at IS NULL AND target.archived_at IS NULL
		 AND (rule.flow_key IS NULL OR (rule.flow_key,rule.flow_config_revision,rule.workflow_epoch) =
			(r.flow_key,r.flow_config_revision,`+planningtx.RecordWorkflowEpochForRecordSQL+`))
		 AND (rule.source_node_id <> '' OR EXISTS (SELECT 1 FROM tasks t
			WHERE (t.tenant_id,t.project_id,t.id,t.owner_id)=(r.tenant_id,r.project_id,source.id,r.id)))
		 AND (rule.target_node_id <> '' OR EXISTS (SELECT 1 FROM tasks t
			WHERE (t.tenant_id,t.project_id,t.id,t.owner_id)=(r.tenant_id,r.project_id,target.id,r.id)))
		LIMIT $4`, tenantID, projectID, rootID, maxRecordPlanDateRules+1)
	return scanRows(_qRows, _qErr, func(row scanner) (planningbiz.RecordPlanDateRule, error) {
		var source, target planningmodel.PlanActivityEndpoint
		var rule planningbiz.RecordPlanDateRule
		err := row.Scan(&source.RecordID, &source.NodeID, &rule.SourceDate,
			&target.RecordID, &target.NodeID, &rule.TargetDate, &rule.OffsetWorkdays)
		rule.SourceRowID, rule.TargetRowID = source.ID(), target.ID()
		return rule, err
	})
}

func projectRecordPlanDateRules(rows []planningbiz.RecordPlanRow, rules []planningbiz.RecordPlanDateRule) []planningbiz.RecordPlanDateRule {
	if len(rules) == 0 {
		return nil
	}
	byID := indexBy(rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	var visible []planningbiz.RecordPlanDateRule
	for _, rule := range rules {
		if byID[rule.SourceRowID].ID != "" && byID[rule.TargetRowID].ID != "" {
			visible = append(visible, rule)
		}
	}
	return visible
}

func appendRecordPlanRuleEdges(edges []recordPlanScheduleEdge, rows []planningbiz.RecordPlanRow, rules []planningbiz.RecordPlanDateRule) ([]recordPlanScheduleEdge, error) {
	if len(projectRecordPlanDateRules(rows, rules)) != len(rules) {
		return nil, incompleteRecordPlanScheduleScope()
	}
	byID := indexBy(rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	for i := range rules {
		rule := rules[i]
		if (byID[rule.SourceRowID].IsMilestone && rule.SourceDate == "start") || (byID[rule.TargetRowID].IsMilestone && rule.TargetDate == "start") {
			return nil, invalidRecordPlanMilestoneDateRule()
		}
		edges = append(edges, recordPlanScheduleEdge{From: rule.SourceRowID, To: rule.TargetRowID, Rule: &rule})
	}
	return edges, nil
}

func invalidRecordPlanMilestoneDateRule() error {
	return planningbiz.Invalid("invalid_record_milestone_date_rule", "里程碑的日期规则须引用截止日")
}

func requireRecordPlanDateRuleTargetEdits(ctx context.Context, access planAccess, previous, effective []planningbiz.RecordPlanDateRule) error {
	checked := make(map[string]bool)
	checkDifference := func(rules, other []planningbiz.RecordPlanDateRule) error {
		otherRules := make(map[planningbiz.RecordPlanDateRule]struct{}, len(other))
		for _, rule := range other {
			otherRules[rule] = struct{}{}
		}
		for _, rule := range rules {
			_, unchanged := otherRules[rule]
			endpoint, _ := planningmodel.ParseActivityEndpoint(rule.TargetRowID)
			if unchanged || endpoint.NodeID != "" || checked[endpoint.RecordID] {
				continue
			}
			record, err := findRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, endpoint.RecordID)
			if err != nil {
				return err
			}
			action, err := access.loadRecordActionAccess(ctx, endpoint.RecordID)
			if err != nil {
				return err
			}
			if err := action.require(ctx, access, record, action.policy.Update, true); err != nil {
				return err
			}
			checked[endpoint.RecordID] = true
		}
		return nil
	}
	if err := checkDifference(previous, effective); err != nil {
		return err
	}
	return checkDifference(effective, previous)
}

func validateRecordPlanDateRuleGraph(ctx context.Context, access planAccess, rootID string, rows []planningbiz.RecordPlanRow, rules []planningbiz.RecordPlanDateRule) error {
	edges, err := loadRecordPlanScheduleEdges(ctx, access, rootID, rows)
	if err != nil {
		return err
	}
	edges, err = appendRecordPlanRuleEdges(edges, rows, rules)
	if err != nil {
		return err
	}
	pairs := make([][2]string, 0, len(edges))
	for _, edge := range edges {
		pairs = append(pairs, [2]string{edge.From, edge.To})
	}
	if planningmodel.RecordPlanDateRuleCycle(pairs) {
		return conflict("record_plan_schedule_cycle", "日期规则与计划表依赖组合后不能成环")
	}
	return nil
}
