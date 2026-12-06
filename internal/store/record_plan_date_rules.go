package store

import (
	"cmp"
	"context"
	"errors"
	"slices"
)

const maxRecordPlanDateRules = 250

type RecordPlanDateRule struct {
	SourceRowID    string `json:"sourceRowId"`
	SourceDate     string `json:"sourceDate"`
	TargetRowID    string `json:"targetRowId"`
	TargetDate     string `json:"targetDate"`
	OffsetWorkdays int    `json:"offsetWorkdays"`
}

type UpdateRecordPlanDateRulesInput struct {
	RecordRevision WorkItemRevision      `json:"recordRevision"`
	Revision       PlanSettingsRevision  `json:"revision"`
	Rules          *[]RecordPlanDateRule `json:"rules"`
}

type UpdateRecordPlanDateRulesResult struct {
	Revision         int64                `json:"-"`
	SettingsRevision PlanSettingsRevision `json:"revision"`
}

func (s *Store) UpdateRecordPlanDateRules(ctx context.Context, actor Principal, projectID, recordID string, input UpdateRecordPlanDateRulesInput) (UpdateRecordPlanDateRulesResult, error) {
	if !input.RecordRevision.Valid() || !input.Revision.Valid() {
		return UpdateRecordPlanDateRulesResult{}, invalid("invalid_revision", "须提供有效的工作项和计划表修订号")
	}
	rules, err := normalizeRecordPlanDateRules(input.Rules)
	if err != nil {
		return UpdateRecordPlanDateRulesResult{}, err
	}
	ctx = s.withCrossSpaceHooks(ctx)
	var result UpdateRecordPlanDateRulesResult
	err = s.writeCompleteProject(ctx, actor, projectID, completePlanSettingsAuthorityRequired(), func(access recordAccess, _ int64) error {
		tx := access.tx
		root, err := requireRecordPlanScheduleRoot(ctx, access, recordID)
		if err != nil {
			return err
		}
		settings, err := loadRecordPlanSettings(ctx, tx, actor.TenantID, projectID, recordID)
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
		if err := requireRecordPlanDateRuleAccess(ctx, access, rows, settings.dateRules); err != nil {
			return err
		}
		inherited, err := loadEffectiveRecordPlanDateRules(ctx, access, root.ID, flow, nil)
		if err != nil {
			return err
		}
		previous := selectRecordPlanDateRules(inherited, settings.dateRules)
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
		if sameRecordPlanDateRules(settings.dateRules, rules) {
			return nil
		}
		settings.dateRules = rules
		settings.Revision++
		if err := insertRecordPlanRevision(ctx, tx, actor.TenantID, projectID, root, settings); err != nil {
			return err
		}
		result.Revision = settings.Revision
		result.SettingsRevision = pin.revision(access, root.ID, settings.Revision)
		return appendEvent(ctx, tx, actor, projectID, "work_item.plan_updated",
			eventResource{Type: "work_item_plan", ID: root.ID, Revision: settings.Revision},
			map[string]any{"planRevision": settings.Revision, "recordRevision": root.Revision})
	})
	if err != nil {
		return UpdateRecordPlanDateRulesResult{}, err
	}
	return result, nil
}

func sameRecordPlanDateRules(a, b *[]RecordPlanDateRule) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return slices.Equal(*a, *b)
}

func normalizeRecordPlanDateRules(input *[]RecordPlanDateRule) (*[]RecordPlanDateRule, error) {
	if input == nil {
		return nil, nil
	}
	if len(*input) > maxRecordPlanDateRules {
		return nil, invalid("invalid_record_plan_date_rules", "计划表最多配置 250 条日期规则")
	}
	rules := append([]RecordPlanDateRule{}, (*input)...)
	slices.SortFunc(rules, compareRecordPlanRuleEndpoints)
	for i, rule := range rules {
		_, sourceValid := parsePlanActivityEndpoint(rule.SourceRowID)
		_, targetValid := parsePlanActivityEndpoint(rule.TargetRowID)
		if !sourceValid || !targetValid || rule.SourceRowID == rule.TargetRowID ||
			!validRecordPlanRuleDate(rule.SourceDate) || !validRecordPlanRuleDate(rule.TargetDate) ||
			rule.OffsetWorkdays < -366 || rule.OffsetWorkdays > 366 ||
			(i > 0 && compareRecordPlanRuleEndpoints(rules[i-1], rule) == 0) {
			return nil, invalid("invalid_record_plan_date_rules", "日期规则须使用不同的有效活动、唯一的日期端点及 −366 至 366 个工作日的偏移")
		}
	}
	return &rules, nil
}

func compareRecordPlanRuleEndpoints(a, b RecordPlanDateRule) int {
	return cmp.Or(cmp.Compare(a.SourceRowID, b.SourceRowID), cmp.Compare(a.TargetRowID, b.TargetRowID),
		cmp.Compare(a.SourceDate, b.SourceDate), cmp.Compare(a.TargetDate, b.TargetDate))
}

func validRecordPlanRuleDate(date string) bool {
	return date == "start" || date == "finish"
}

func requireRecordPlanDateRuleAccess(ctx context.Context, access recordAccess, rows []RecordPlanRow, rules *[]RecordPlanDateRule) error {
	if rules == nil || len(projectRecordPlanDateRules(rows, *rules)) == len(*rules) {
		return nil
	}
	// Rules can outlive a task leaving the plan. Allow repairing the override
	// while continuing to require visibility of any endpoint it would replace.
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	checked := make(map[string]bool)
	for _, rule := range *rules {
		for _, rowID := range []string{rule.SourceRowID, rule.TargetRowID} {
			if byID[rowID].ID != "" || checked[rowID] {
				continue
			}
			endpoint, valid := parsePlanActivityEndpoint(rowID)
			if !valid {
				return incompleteRecordPlanScheduleScope()
			}
			if err := access.requireRecordVisibility(ctx, endpoint.recordID, false); err != nil {
				var domain *Error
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

func selectRecordPlanDateRules(inherited []RecordPlanDateRule, override *[]RecordPlanDateRule) []RecordPlanDateRule {
	if override != nil {
		return *override
	}
	return inherited
}

func loadEffectiveRecordPlanDateRules(ctx context.Context, access recordAccess, rootID string, flow *recordFlowSnapshot, override *[]RecordPlanDateRule) ([]RecordPlanDateRule, error) {
	if override != nil {
		return *override, nil
	}
	rules, err := loadRecordPlanTemplateDateRules(ctx, access, rootID)
	if err != nil {
		return nil, err
	}
	if flow != nil && flow.NodeFlow != nil {
		prefix := "node:" + rootID + ":"
		for _, rule := range flow.NodeFlow.ScheduleRules {
			rules = append(rules, RecordPlanDateRule{
				SourceRowID: prefix + rule.SourceNodeID, SourceDate: rule.SourceDate,
				TargetRowID: prefix + rule.TargetNodeID, TargetDate: rule.TargetDate, OffsetWorkdays: rule.OffsetWorkdays,
			})
		}
	}
	if len(rules) > maxRecordPlanDateRules {
		return nil, conflict("record_plan_date_rules_limit", "计划表最多生效 250 条日期规则")
	}
	slices.SortFunc(rules, compareRecordPlanRuleEndpoints)
	return rules, nil
}

func loadRecordPlanTemplateDateRules(ctx context.Context, access recordAccess, rootID string) ([]RecordPlanDateRule, error) {
	return queryRows(ctx, access.tx, func(row scanner) (RecordPlanDateRule, error) {
		var source, target planActivityEndpoint
		var rule RecordPlanDateRule
		err := row.Scan(&source.recordID, &source.nodeID, &rule.SourceDate,
			&target.recordID, &target.nodeID, &rule.TargetDate, &rule.OffsetWorkdays)
		rule.SourceRowID, rule.TargetRowID = source.id(), target.id()
		return rule, err
	}, `SELECT source.id, rule.source_node_id, rule.source_date, target.id, rule.target_node_id, rule.target_date, rule.offset_workdays
		FROM records r JOIN record_plan_template_date_rules rule ON
			(rule.tenant_id, rule.project_id, rule.parent_id) = (r.tenant_id, r.project_id, r.id)
		JOIN records source ON (source.tenant_id, source.project_id, source.id) = (rule.tenant_id, rule.project_id, rule.source_id)
		JOIN records target ON (target.tenant_id, target.project_id, target.id) = (rule.tenant_id, rule.project_id, rule.target_id)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3) AND source.archived_at IS NULL AND target.archived_at IS NULL
		 AND (rule.flow_key IS NULL OR (rule.flow_key,rule.flow_config_revision,rule.workflow_epoch) =
			(r.flow_key,r.flow_config_revision,`+recordWorkflowEpochForRecordSQL+`))
		 AND (rule.source_node_id <> '' OR EXISTS (SELECT 1 FROM tasks t
			WHERE (t.tenant_id,t.project_id,t.id,t.owner_id)=(r.tenant_id,r.project_id,source.id,r.id)))
		 AND (rule.target_node_id <> '' OR EXISTS (SELECT 1 FROM tasks t
			WHERE (t.tenant_id,t.project_id,t.id,t.owner_id)=(r.tenant_id,r.project_id,target.id,r.id)))
		LIMIT $4`, access.actor.TenantID, access.projectID, rootID, maxRecordPlanDateRules+1)
}

func projectRecordPlanDateRules(rows []RecordPlanRow, rules []RecordPlanDateRule) []RecordPlanDateRule {
	if len(rules) == 0 {
		return nil
	}
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	var visible []RecordPlanDateRule
	for _, rule := range rules {
		if byID[rule.SourceRowID].ID != "" && byID[rule.TargetRowID].ID != "" {
			visible = append(visible, rule)
		}
	}
	return visible
}

func appendRecordPlanRuleEdges(edges []recordPlanScheduleEdge, rows []RecordPlanRow, rules []RecordPlanDateRule) ([]recordPlanScheduleEdge, error) {
	if len(projectRecordPlanDateRules(rows, rules)) != len(rules) {
		return nil, incompleteRecordPlanScheduleScope()
	}
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	for _, rule := range rules {
		if (byID[rule.SourceRowID].IsMilestone && rule.SourceDate == "start") || (byID[rule.TargetRowID].IsMilestone && rule.TargetDate == "start") {
			return nil, invalidRecordPlanMilestoneDateRule()
		}
		edges = append(edges, recordPlanScheduleEdge{From: rule.SourceRowID, To: rule.TargetRowID, Rule: &rule})
	}
	return edges, nil
}

func invalidRecordPlanMilestoneDateRule() error {
	return invalid("invalid_record_milestone_date_rule", "里程碑的日期规则须引用截止日")
}

func requireRecordPlanDateRuleTargetEdits(ctx context.Context, access recordAccess, previous, effective []RecordPlanDateRule) error {
	checked := make(map[string]bool)
	checkDifference := func(rules, other []RecordPlanDateRule) error {
		otherRules := make(map[RecordPlanDateRule]struct{}, len(other))
		for _, rule := range other {
			otherRules[rule] = struct{}{}
		}
		for _, rule := range rules {
			_, unchanged := otherRules[rule]
			endpoint, _ := parsePlanActivityEndpoint(rule.TargetRowID)
			if unchanged || endpoint.nodeID != "" || checked[endpoint.recordID] {
				continue
			}
			record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, endpoint.recordID)
			if err != nil {
				return err
			}
			action, err := access.loadRecordActionAccess(ctx, endpoint.recordID)
			if err != nil {
				return err
			}
			if err := action.require(ctx, access, record, action.policy.Update, true); err != nil {
				return err
			}
			checked[endpoint.recordID] = true
		}
		return nil
	}
	if err := checkDifference(previous, effective); err != nil {
		return err
	}
	return checkDifference(effective, previous)
}

func validateRecordPlanDateRuleGraph(ctx context.Context, access recordAccess, rootID string, rows []RecordPlanRow, rules []RecordPlanDateRule) error {
	edges, err := loadRecordPlanScheduleEdges(ctx, access, rootID, rows)
	if err != nil {
		return err
	}
	edges, err = appendRecordPlanRuleEdges(edges, rows, rules)
	if err != nil {
		return err
	}
	if recordPlanDateRuleCycle(edges) {
		return conflict("record_plan_schedule_cycle", "日期规则与计划表依赖组合后不能成环")
	}
	return nil
}

func recordPlanDateRuleCycle(edges []recordPlanScheduleEdge) bool {
	incoming := make(map[string]int)
	successors := make(map[string][]string)
	for _, edge := range edges {
		incoming[edge.From] += 0
		incoming[edge.To]++
		successors[edge.From] = append(successors[edge.From], edge.To)
	}
	queue := make([]string, 0, len(incoming))
	for id, count := range incoming {
		if count == 0 {
			queue = append(queue, id)
		}
	}
	for i := 0; i < len(queue); i++ {
		for _, next := range successors[queue[i]] {
			incoming[next]--
			if incoming[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	return len(queue) != len(incoming)
}
