package configengine

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	MaxProjectNodeFlowNodes    = 50
	MaxNodeCompletionTipsRunes = 1000
	AutomaticNodeCompletion    = "automatic"
	NodeAssigneeModeRoleLinked = "role_linked"
	NodeAssigneeModeDirect     = "direct"
	NodeAssigneeModeRoleScope  = "role_scope"
	NodeScheduleModeNodeTotal  = "node_total"
	NodeScheduleModePerPerson  = "per_person"
	NodeScheduleModeDynamic    = "dynamic"

	ReviewIssuesBlockNone = "none"
	ReviewIssuesBlockOpen = "open_issues"

	MaxProjectNodeScheduleRules = 250

	MaxProjectCrossProjectDateRulePresets    = 80
	MaxProjectCrossProjectDateRulePeers      = 16
	ProjectCrossProjectDateRulePeerToLocal   = "peer_to_local"
	ProjectCrossProjectDateRuleLocalToPeer   = "local_to_peer"
	InvalidProjectCrossProjectDateRulePreset = "invalid_project_cross_project_date_rule_preset"

	NodeConclusionPassed  = configmodel.NodeConclusionPassed
	NodeConclusionFailed  = configmodel.NodeConclusionFailed
	NodeConclusionNeutral = configmodel.NodeConclusionNeutral

	NodeConclusionCommentNone     = "none"
	NodeConclusionCommentOptional = "optional"
	NodeConclusionCommentRequired = "required"

	NodeConclusionOverallRule        = "rule"
	NodeConclusionOverallIndependent = "independent"

	NodeConclusionMoreThan  = "more_than"
	NodeConclusionAtLeast   = "at_least"
	NodeConclusionVeto      = "veto"
	NodeConclusionUnanimous = "unanimous"

	NodeConclusionRuleSourcePersonal = "personal"
	NodeConclusionRuleSourceElements = "elements"
)

func EffectiveNodeAssigneeMode(node ProjectWorkflowNode) string {
	if node.AssigneeMode == "" {
		return NodeAssigneeModeRoleLinked
	}
	return node.AssigneeMode
}

func EffectiveNodeScheduleMode(node ProjectWorkflowNode) string {
	if node.DefaultScheduleMode == "" {
		return NodeScheduleModeNodeTotal
	}
	return node.DefaultScheduleMode
}

func validateProjectNodeScheduleMode(node ProjectWorkflowNode) error {
	switch EffectiveNodeScheduleMode(node) {
	case NodeScheduleModeNodeTotal:
		return nil
	case NodeScheduleModePerPerson, NodeScheduleModeDynamic:
		if node.Completion != AutomaticNodeCompletion {
			return nil
		}
		return invalid("invalid_project_node_schedule_mode", "按人汇总和动态计算须配置在由负责人确认的节点")
	default:
		return invalid("invalid_project_node_schedule_mode", "请选择有效的默认排期方式")
	}
}

func validateProjectMilestoneNode(node ProjectWorkflowNode) error {
	if node.Milestone && ((node.Completion != "any" && node.Completion != "all") ||
		node.BaseDurationWorkdays != nil || EffectiveNodeScheduleMode(node) != NodeScheduleModeNodeTotal) {
		return invalid("invalid_project_node_milestone", "里程碑须由负责人确认，只设置截止日期，不能配置基准工期或按人排期")
	}
	return nil
}

func ValidProjectAutomaticNode(node ProjectWorkflowNode) bool {
	return node.Completion == AutomaticNodeCompletion && node.ResourceID == "" && node.FormID == "" && node.Conclusion == nil &&
		!node.Restricted && !node.Milestone && EffectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleLinked && node.AssigneeDefaults == nil &&
		EffectiveNodeScheduleMode(node) == NodeScheduleModeNodeTotal && len(node.RoleIDs) == 0 && node.CompletionTips == ""
}

func validateProjectNodePlanDeliverables(node ProjectWorkflowNode) error {
	plan := node.PlanDeliverables
	if node.AutoCompleteOnDeliverables {
		if node.Completion != AutomaticNodeCompletion || plan == nil ||
			!slices.ContainsFunc(plan.Generate, projectPlanDeliverableMayRequireCompletion) {
			return invalid("invalid_project_plan_deliverable_automatic_node", "交付物自动完成须使用自动节点，并配置至少一个完成前必需的生成交付物")
		}
		if len(plan.FieldIDs)+len(plan.Relations) != 0 {
			return invalid("invalid_project_plan_deliverable_automatic_node", "交付物自动完成节点仅支持生成交付物配置")
		}
		return nil
	}
	if plan != nil && (node.Completion == AutomaticNodeCompletion || node.Milestone) {
		return invalidProjectPlanDeliverables()
	}
	return nil
}

func invalidProjectAutomaticNode() error {
	return invalid("invalid_project_automatic_node", "自动完成节点不能配置负责人、流转表单、完成结论、受限模式或节点资源")
}

func validateProjectNodeAssigneeMode(node ProjectWorkflowNode, publishing bool) error {
	mode := EffectiveNodeAssigneeMode(node)
	switch mode {
	case NodeAssigneeModeRoleLinked, NodeAssigneeModeDirect, NodeAssigneeModeRoleScope:
	default:
		return invalid("invalid_project_node_assignee_mode", "请选择有效的节点负责人分配方式")
	}
	if node.Completion == AutomaticNodeCompletion {
		if !ValidProjectAutomaticNode(node) {
			return invalidProjectAutomaticNode()
		}
		return nil
	}
	if node.ResourceID != "" && mode != NodeAssigneeModeRoleLinked {
		return invalid("invalid_project_node_assignee_mode", "资源节点须沿用负责人角色")
	}
	if mode == NodeAssigneeModeDirect {
		if len(node.RoleIDs) > 0 {
			return invalid("invalid_project_node_assignee_mode", "直接分配负责人时请清空角色范围")
		}
	} else if publishing && len(node.RoleIDs) == 0 {
		return invalid("invalid_project_node_role", "按角色分配负责人的节点须配置至少一个角色")
	}
	return nil
}

func normalizeProjectNodeActivityDependencies(dependencies []ProjectNodeActivityDependency) []ProjectNodeActivityDependency {
	cloned := slices.Clone(dependencies)
	for i := range cloned {
		cloned[i].ScheduleLinked = normalizePresetScheduleLink(cloned[i].ScheduleLinked)
	}
	return cloned
}

func NormalizeProjectNodeFlowDraft(flow *ProjectNodeFlow) error {
	flow.Nodes, flow.Edges = sliceOrEmpty(flow.Nodes), sliceOrEmpty(flow.Edges)
	if len(flow.Nodes) > MaxProjectNodeFlowNodes || len(flow.Edges) > 250 {
		return invalid("invalid_project_node_flow", "每条节点流最多配置 50 个节点和 250 条前进连线")
	}
	for _, id := range []string{flow.StartNodeID, flow.InProgressStatusID, flow.CompletedStatusID} {
		if id != "" && !configIdentifier.MatchString(id) {
			return invalid("invalid_project_node_flow", "起点和状态映射的标识无效")
		}
	}
	seen := make(map[string]bool, len(flow.Nodes))
	for i := range flow.Nodes {
		node := &flow.Nodes[i]
		node.Name = strings.TrimSpace(node.Name)
		node.CompletionTips = strings.TrimSpace(node.CompletionTips)
		node.RoleIDs = sliceOrEmpty(node.RoleIDs)
		if node.Completion == "" {
			node.Completion = "any"
		}
		if node.AssigneeMode == NodeAssigneeModeRoleLinked {
			node.AssigneeMode = ""
		}
		if node.DefaultScheduleMode == NodeScheduleModeNodeTotal {
			node.DefaultScheduleMode = ""
		}
		if !configIdentifier.MatchString(node.ID) || seen[node.ID] || !configText(node.Name, 120) ||
			!validDefinitionIDs(node.RoleIDs, 80) || !validDefinitionIDs(node.ReturnToNodeIDs, 50) ||
			(node.ResourceID != "" && !configIdentifier.MatchString(node.ResourceID)) ||
			(node.FormID != "" && !configIdentifier.MatchString(node.FormID)) ||
			(node.Completion != "any" && node.Completion != "all" && node.Completion != AutomaticNodeCompletion) {
			return invalid("invalid_project_workflow_node", "节点标识、名称、完成方式、角色、表单或退回配置无效")
		}
		if node.CompletionTips != "" && (!utf8.ValidString(node.CompletionTips) || !configText(node.CompletionTips, MaxNodeCompletionTipsRunes)) {
			return invalid("invalid_project_workflow_node", "节点完成提示须为有效纯文本，最多 1000 个字符")
		}
		if !validDefinitionIDs(node.TrimRoleIDs, 80) {
			return invalid("invalid_project_node_trim_role", "节点的评审要素裁剪角色须使用有效且不重复的角色标识，最多配置 80 个")
		}
		if err := ValidateProjectNodeWorkTime(*node); err != nil {
			return err
		}
		if err := validateProjectNodeUnscheduledTracking(*node); err != nil {
			return err
		}
		if err := validateProjectMilestoneNode(*node); err != nil {
			return err
		}
		if err := validateProjectNodeScheduleMode(*node); err != nil {
			return err
		}
		if err := validateProjectNodeAssigneeMode(*node, false); err != nil {
			return err
		}
		if err := NormalizeNodeAssigneeDefaults(node); err != nil {
			return err
		}
		if err := NormalizeProjectPlanDeliverables(&node.PlanDeliverables); err != nil {
			return err
		}
		if err := validateProjectNodePlanDeliverables(*node); err != nil {
			return err
		}
		if err := NormalizeProjectNodeReviewIssues(node.Issues); err != nil {
			return err
		}
		if !validNodeBaseDuration(node.BaseDurationWorkdays) {
			return invalid("invalid_project_node_base_duration", "节点基准工期须填写 1 至 366 个工作日")
		}
		if node.Completion != AutomaticNodeCompletion {
			if err := NormalizeProjectNodeConclusion(node.Conclusion, node.Completion); err != nil {
				return err
			}
		}
		seen[node.ID] = true
	}
	for i := range flow.Edges {
		edge := &flow.Edges[i]
		if !configIdentifier.MatchString(edge.From) || !configIdentifier.MatchString(edge.To) ||
			(edge.Otherwise && edge.Condition != nil) {
			return invalid("invalid_project_node_edge", "连线的端点无效，条件和兜底只可选其一")
		}
		if err := NormalizeProjectNodeEdgeConclusions(edge); err != nil {
			return err
		}
		if edge.Condition == nil {
			continue
		}
		condition := edge.Condition
		value, err := normalizeProjectDefault(condition.Equals)
		if err != nil || len(value) == 0 || !configIdentifier.MatchString(condition.FieldID) ||
			(value[0] != '"' && value[0] != 't' && value[0] != 'f') {
			return invalid("invalid_project_node_condition", "节点条件须使用字段标识和选项 ID 或布尔值")
		}
		condition.Equals = value
	}
	if len(flow.ActivityDependencies) > 250 {
		return invalid("invalid_project_node_activity_dependency", "每条节点流最多配置 250 条节点活动依赖")
	}
	for _, dependency := range flow.ActivityDependencies {
		if !configIdentifier.MatchString(dependency.TargetNodeID) || !configIdentifier.MatchString(dependency.PredecessorNodeID) ||
			(dependency.Kind != TaskDependencyFinishToStart && dependency.Kind != TaskDependencyFinishToFinish) {
			return invalid("invalid_project_node_activity_dependency", "节点活动依赖须包含有效的目标、前置节点和依赖类型")
		}
	}
	flow.ActivityDependencies = normalizeProjectNodeActivityDependencies(flow.ActivityDependencies)
	if err := NormalizeProjectNodeScheduleRules(flow); err != nil {
		return err
	}
	if err := configmodel.NormalizeProjectPlanDraftPermissions(flow); err != nil {
		return err
	}
	return NormalizeProjectCrossProjectDateRulePresets(flow)
}

func validNodeBaseDuration(days *int) bool {
	return days == nil || (*days >= 1 && *days <= MaxRecordPlanWorkdays)
}

func validateProjectNodeUnscheduledTracking(node ProjectWorkflowNode) error {
	if node.TrackUnscheduled && (node.Completion == AutomaticNodeCompletion || node.Milestone) {
		return invalid("invalid_project_node_unscheduled_tracking", "仅手动非里程碑节点可追踪未排期")
	}
	return nil
}

func ValidateProjectNodeFlowGraph(workflow ProjectWorkflow, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	flow := workflow.NodeFlow
	statuses := indexBy(workflow.Statuses, func(status WorkflowStatus) string { return status.ID })
	if len(workflow.Transitions) != 0 || len(workflow.Statuses) != 3 ||
		statuses[workflow.InitialStatusID].Category != "todo" || statuses[flow.InProgressStatusID].Category != "in_progress" ||
		statuses[flow.CompletedStatusID].Category != "done" {
		return location, invalid("invalid_project_node_status_mapping", "节点流须映射待开始、进行中和已完成三种状态")
	}
	nodes := indexBy(flow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	if _, ok := nodes[flow.StartNodeID]; !ok {
		return location, invalid("invalid_project_node_graph", "节点流须设置有效的起始节点")
	}
	type branchCounts struct{ conditional, otherwise, unconditional int }
	branches := make(map[string]branchCounts, len(nodes))
	predecessors, successors := make(map[string][]string, len(nodes)), make(map[string][]string, len(nodes))
	for _, edge := range flow.Edges {
		if nodes[edge.From].ID == "" || nodes[edge.To].ID == "" || edge.To == flow.StartNodeID ||
			edge.From == edge.To || slices.Contains(successors[edge.From], edge.To) {
			return projectNodeEdgeLocation(flow, location, edge), invalid("invalid_project_node_edge", "连线须连接有效且不同的节点，起点不能有前置，同方向不得重复")
		}
		successors[edge.From] = append(successors[edge.From], edge.To)
		predecessors[edge.To] = append(predecessors[edge.To], edge.From)
		counts := branches[edge.From]
		if len(edge.ConclusionIDs) > 0 {
			if err := ValidateProjectNodeEdgeConclusions(edge, nodes[edge.From]); err != nil {
				return projectNodeEdgeLocation(flow, location, edge), err
			}
		}
		switch {
		case edge.Condition != nil || len(edge.ConclusionIDs) > 0:
			counts.conditional++
		case edge.Otherwise:
			counts.otherwise++
		default:
			counts.unconditional++
		}
		branches[edge.From] = counts
	}
	for _, node := range flow.Nodes {
		if err := ValidateProjectNodeWorkTime(node); err != nil {
			return projectPublicationItem(location, node.ID, node.Name), err
		}
		if err := validateProjectNodeUnscheduledTracking(node); err != nil {
			return projectPublicationItem(location, node.ID, node.Name), err
		}
		if err := validateProjectMilestoneNode(node); err != nil {
			return projectPublicationItem(location, node.ID, node.Name), err
		}
		if err := validateProjectNodeScheduleMode(node); err != nil {
			return projectPublicationItem(location, node.ID, node.Name), err
		}
		if err := validateProjectNodeAssigneeMode(node, true); err != nil {
			return projectPublicationItem(location, node.ID, node.Name), err
		}
		if err := validateProjectNodePlanDeliverables(node); err != nil {
			return projectPublicationItem(location, node.ID, node.Name), err
		}
		if err := ValidateProjectNodeConclusionElements(node); err != nil {
			return projectPublicationItem(location, node.ID, node.Name), err
		}
		counts := branches[node.ID]
		if counts.otherwise > 1 || (counts.conditional == 0 && counts.otherwise > 0) ||
			(counts.conditional > 0 && counts.otherwise == 0 && counts.unconditional == 0) {
			return projectPublicationItem(location, node.ID, node.Name), invalid("invalid_project_node_branch", "每个节点最多一条兜底连线，条件分支须有无条件或兜底出口")
		}
	}
	remaining := make(map[string]int, len(nodes))
	for id, parents := range predecessors {
		remaining[id] = len(parents)
	}
	queue := []string{flow.StartNodeID}
	reached := make(map[string]bool, len(nodes))
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		reached[id] = true
		for _, next := range successors[id] {
			remaining[next]--
			if remaining[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	if len(reached) != len(nodes) {
		for _, node := range flow.Nodes {
			if !reached[node.ID] {
				return projectPublicationItem(location, node.ID, node.Name), invalid("invalid_project_node_graph", "每个节点须能从起点到达，前进连线不能成环")
			}
		}
	}
	for _, node := range flow.Nodes {
		if len(node.ReturnToNodeIDs) == 0 {
			continue
		}
		ancestors := configmodel.ReachableNodeAncestors(node.ID, predecessors)
		for _, target := range node.ReturnToNodeIDs {
			if !ancestors[target] {
				return projectPublicationItem(location, node.ID, node.Name), invalid("invalid_project_node_return", "退回目标须是当前节点的上游节点")
			}
		}
	}
	if at, err := validateProjectNodeActivityDependencies(flow.ActivityDependencies, nodes, predecessors, location); err != nil {
		return at, err
	}
	if len(flow.ScheduleRules) == 0 && len(flow.CrossProjectDateRulePresets) == 0 {
		return location, nil
	}
	schedulePredecessors := make(map[string][]string, len(nodes))
	for _, edge := range flow.Edges {
		schedulePredecessors[edge.To] = append(schedulePredecessors[edge.To], edge.From)
	}
	for _, dependency := range flow.ActivityDependencies {
		if planningmodel.ScheduleLinkEnabled(dependency.ScheduleLinked) {
			target := dependency.TargetNodeID
			schedulePredecessors[target] = append(schedulePredecessors[target], dependency.PredecessorNodeID)
		}
	}
	if at, err := ValidateProjectNodeScheduleRuleGraph(flow.ScheduleRules, nodes, schedulePredecessors, location); err != nil {
		return at, err
	}
	return ValidateProjectCrossProjectDateRuleGraph(flow.CrossProjectDateRulePresets, nodes, schedulePredecessors, location)
}

func validateProjectNodeActivityDependencies(dependencies []ProjectNodeActivityDependency, nodes map[string]ProjectWorkflowNode,
	predecessors map[string][]string, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	seen := make(map[[2]string]bool, len(dependencies))
	for _, dependency := range dependencies {
		targetID, predecessorID := dependency.TargetNodeID, dependency.PredecessorNodeID
		dependencyLocation := projectPublicationItem(location, targetID, nodes[targetID].Name)
		if _, ok := nodes[targetID]; !ok {
			return dependencyLocation, invalid("invalid_project_node_activity_dependency", "活动依赖的目标节点不存在")
		}
		if _, ok := nodes[predecessorID]; !ok || targetID == predecessorID {
			return dependencyLocation, invalid("invalid_project_node_activity_dependency", "活动依赖须连接当前流程内的不同节点")
		}
		pair := [2]string{targetID, predecessorID}
		if seen[pair] {
			return dependencyLocation, invalid("invalid_project_node_activity_dependency", "同一对目标和前置节点只能配置一条活动依赖")
		}
		if configmodel.ReachableNodeAncestors(predecessorID, predecessors)[targetID] {
			return dependencyLocation, invalid("project_node_activity_dependency_cycle", "节点活动依赖与流程前进连线不能形成循环")
		}
		seen[pair] = true
		predecessors[targetID] = append(predecessors[targetID], predecessorID)
	}
	return location, nil
}

func ValidateProjectNodeReferences(node ProjectWorkflowNode, roles map[string]ProjectRoleDefinition, forms map[string]ProjectForm) error {
	for _, roleID := range node.RoleIDs {
		if roles[roleID].ID == "" {
			return invalid("invalid_project_node_role", "节点引用了未定义的流程角色")
		}
	}
	for _, roleID := range node.TrimRoleIDs {
		if roles[roleID].ID == "" {
			return invalid("invalid_project_node_trim_role", "节点的评审要素裁剪角色须使用已定义的流程角色")
		}
	}
	if node.FormID != "" && forms[node.FormID].Context != "transition" {
		return invalid("invalid_project_node_form", "节点完成必须使用已定义的流转表单")
	}
	return nil
}

func ValidateProjectNodeConditionReference(condition *ProjectNodeCondition, fields map[string]ProjectField) error {
	if condition == nil {
		return nil
	}
	field := fields[condition.FieldID]
	if field.Kind != "select" && field.Kind != "boolean" {
		return invalid("invalid_project_node_condition", "节点分支条件须引用已定义的单选或布尔字段")
	}
	if err := validateRecordField(field.AsProjectField(true), condition.Equals); err != nil {
		return invalid("invalid_project_node_condition", "节点分支条件须使用字段允许的值")
	}
	return nil
}

func ValidateProjectNodeBinding(node ProjectWorkflowNode, typeID string, roles map[string]bool, forms map[string]ProjectForm) error {
	for _, roleID := range node.RoleIDs {
		if !roles[roleID] {
			return invalid("invalid_project_node_role", "节点负责人角色须绑定到使用该流程的工作项类型")
		}
	}
	for _, roleID := range node.TrimRoleIDs {
		if !roles[roleID] {
			return invalid("invalid_project_node_trim_role", "节点的评审要素裁剪角色须绑定到使用该流程的工作项类型")
		}
	}
	if node.FormID != "" && forms[node.FormID].TypeID != typeID {
		return invalid("invalid_project_node_form", "节点完成表单须属于使用该流程的工作项类型")
	}
	return nil
}

func NormalizeProjectNodeScheduleRules(flow *ProjectNodeFlow) error {
	if len(flow.ScheduleRules) > MaxProjectNodeScheduleRules {
		return invalid("invalid_project_node_schedule_rule", "每条节点流最多配置 250 条日期规则")
	}
	rules := slices.Clone(flow.ScheduleRules)
	slices.SortFunc(rules, compareProjectNodeScheduleRules)
	for i, rule := range rules {
		if !configIdentifier.MatchString(rule.SourceNodeID) || !configIdentifier.MatchString(rule.TargetNodeID) ||
			rule.SourceNodeID == rule.TargetNodeID || !planningmodel.ValidRecordPlanRuleDate(rule.SourceDate) || !planningmodel.ValidRecordPlanRuleDate(rule.TargetDate) ||
			rule.OffsetWorkdays < -MaxRecordPlanWorkdays || rule.OffsetWorkdays > MaxRecordPlanWorkdays {
			return invalid("invalid_project_node_schedule_rule", "日期规则须指定不同节点、开始或结束日期及 -366 至 366 的工作日偏移")
		}
		if i > 0 && compareProjectNodeScheduleRules(rules[i-1], rule) == 0 {
			return invalid("invalid_project_node_schedule_rule", "相同的节点及日期引用只能配置一条日期规则")
		}
	}
	flow.ScheduleRules = rules
	return nil
}

func compareProjectNodeScheduleRules(a, b ProjectNodeScheduleRule) int {
	return cmp.Or(cmp.Compare(a.TargetNodeID, b.TargetNodeID), cmp.Compare(a.SourceNodeID, b.SourceNodeID),
		cmp.Compare(a.TargetDate, b.TargetDate), cmp.Compare(a.SourceDate, b.SourceDate))
}

func ValidateProjectNodeScheduleRuleGraph(rules []ProjectNodeScheduleRule, nodes map[string]ProjectWorkflowNode,
	predecessors map[string][]string, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	for _, rule := range rules {
		target, source := rule.TargetNodeID, rule.SourceNodeID
		at := projectPublicationItem(location, target, nodes[target].Name)
		if nodes[target].ID == "" || nodes[source].ID == "" || target == source {
			return at, invalid("invalid_project_node_schedule_rule", "日期规则须连接当前流程内的不同节点")
		}
		if (nodes[source].Milestone && rule.SourceDate == "start") || (nodes[target].Milestone && rule.TargetDate == "start") {
			return at, invalid("invalid_project_node_schedule_rule", "里程碑的日期规则只可引用截止日期")
		}
		if configmodel.ReachableNodeAncestors(source, predecessors)[target] {
			return at, invalid("project_node_schedule_rule_cycle", "日期规则、节点活动依赖和流程前进连线不能形成循环")
		}
		if !slices.Contains(predecessors[target], source) {
			predecessors[target] = append(predecessors[target], source)
		}
	}
	return location, nil
}

func NormalizeProjectCrossProjectDateRulePresets(flow *ProjectNodeFlow) error {
	if len(flow.CrossProjectDateRulePresets) > MaxProjectCrossProjectDateRulePresets {
		return invalid(InvalidProjectCrossProjectDateRulePreset, "每条节点流最多配置 80 条跨项目日期规则预设")
	}
	presets := slices.Clone(flow.CrossProjectDateRulePresets)
	slices.SortFunc(presets, func(a, b ProjectCrossProjectDateRulePreset) int { return cmp.Compare(a.ID, b.ID) })
	type endpoints struct{ peer, node, direction, sourceDate, targetDate string }
	seen := make(map[endpoints]bool, len(presets))
	peers := make(map[string]bool)
	for i, preset := range presets {
		if !configIdentifier.MatchString(preset.ID) || !configIdentifier.MatchString(preset.PeerKey) || !configIdentifier.MatchString(preset.NodeID) ||
			(preset.Direction != ProjectCrossProjectDateRulePeerToLocal && preset.Direction != ProjectCrossProjectDateRuleLocalToPeer) ||
			!planningmodel.ValidRecordPlanRuleDate(preset.SourceDate) || !planningmodel.ValidRecordPlanRuleDate(preset.TargetDate) ||
			preset.OffsetWorkdays < -MaxRecordPlanWorkdays || preset.OffsetWorkdays > MaxRecordPlanWorkdays {
			return invalid(InvalidProjectCrossProjectDateRulePreset, "跨项目日期规则需指定有效的预设标识、对端键、节点、方向、开始或结束日期及 −366 至 366 的工作日偏移")
		}
		key := endpoints{preset.PeerKey, preset.NodeID, preset.Direction, preset.SourceDate, preset.TargetDate}
		if seen[key] || (i > 0 && presets[i-1].ID == preset.ID) {
			return invalid(InvalidProjectCrossProjectDateRulePreset, "跨项目日期规则的标识及端点组合须分别唯一")
		}
		seen[key] = true
		peers[preset.PeerKey] = true
	}
	if len(peers) > MaxProjectCrossProjectDateRulePeers {
		return invalid(InvalidProjectCrossProjectDateRulePreset, "每条节点流最多配置 16 个跨项目对端键")
	}
	flow.CrossProjectDateRulePresets = presets
	return nil
}

func ValidateProjectCrossProjectDateRuleGraph(presets []ProjectCrossProjectDateRulePreset, nodes map[string]ProjectWorkflowNode,
	predecessors map[string][]string, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	for _, preset := range presets {
		node, exists := nodes[preset.NodeID]
		at := projectPublicationItem(location, preset.NodeID, node.Name)
		if !exists {
			return at, invalid(InvalidProjectCrossProjectDateRulePreset, "跨项目日期规则须引用当前流程中的节点")
		}
		peer := "peer:" + preset.PeerKey
		source, target := peer, preset.NodeID
		localDate := preset.TargetDate
		if preset.Direction == ProjectCrossProjectDateRuleLocalToPeer {
			source, target = target, source
			localDate = preset.SourceDate
		}
		if node.Milestone && localDate == "start" {
			return at, invalid(InvalidProjectCrossProjectDateRulePreset, "里程碑的日期规则只可引用截止日期")
		}
		if configmodel.ReachableNodeAncestors(source, predecessors)[target] {
			return at, invalid("project_cross_project_date_rule_preset_cycle", "跨项目日期规则预设、日期规则和流程依赖不能形成循环")
		}
		if !slices.Contains(predecessors[target], source) {
			predecessors[target] = append(predecessors[target], source)
		}
	}
	return location, nil
}

func ProjectCrossProjectDateRuleSlots(definition *ProjectDefinition) []ProjectCrossProjectDateRuleSlot {
	keys := make(map[ProjectCrossProjectDateRuleSlot]bool)
	if definition != nil {
		for _, workflow := range definition.Workflows {
			if workflow.NodeFlow == nil {
				continue
			}
			for _, preset := range workflow.NodeFlow.CrossProjectDateRulePresets {
				keys[ProjectCrossProjectDateRuleSlot{WorkflowID: workflow.ID, Key: preset.PeerKey}] = true
			}
		}
	}
	return sliceOrEmpty(slices.SortedFunc(maps.Keys(keys), planningmodel.CompareCrossProjectDateRuleSlots))
}

func NormalizeProjectNodeReviewIssues(issues *ProjectNodeReviewIssues) error {
	if issues == nil {
		return nil
	}
	if issues.BlockCompletion == "" {
		issues.BlockCompletion = ReviewIssuesBlockNone
	}
	if !configIdentifier.MatchString(issues.TypeID) || !configIdentifier.MatchString(issues.RelationID) ||
		(issues.BlockCompletion != ReviewIssuesBlockNone && issues.BlockCompletion != ReviewIssuesBlockOpen) {
		return invalid("invalid_project_node_review_issues", "评审问题须配置有效的工作项类型、关系和完成门禁方式")
	}
	return nil
}

func InvalidProjectNodeReviewIssueRelation() error {
	return invalid("invalid_project_review_issue_relation", "评审问题关系须连接使用此流程的工作项类型和问题工作项类型")
}

func ProjectReviewIssueRelationConnects(relation Relation, sourceTypeID, issueTypeID string) bool {
	return (relation.SourceTypeID == sourceTypeID && relation.TargetTypeID == issueTypeID) ||
		(relation.SourceTypeID == issueTypeID && relation.TargetTypeID == sourceTypeID)
}

func ValidateProjectNodeReviewIssueReferences(issues *ProjectNodeReviewIssues, types map[string]ProjectWorkItemType,
	relations map[string]Relation) error {
	if issues == nil {
		return nil
	}
	kind := types[issues.TypeID]
	if kind.ID == "" || kind.Disabled || kind.IsTask {
		return invalid("invalid_project_review_issue_type", "评审问题须使用已启用的普通工作项类型")
	}
	relation := relations[issues.RelationID]
	if relation.ID == "" || (relation.SourceTypeID != issues.TypeID && relation.TargetTypeID != issues.TypeID) ||
		types[relation.SourceTypeID].ID == "" || types[relation.TargetTypeID].ID == "" {
		return InvalidProjectNodeReviewIssueRelation()
	}
	return nil
}

func NormalizeProjectNodeResources(resources []ProjectNodeResource) error {
	if len(resources) > 160 {
		return invalid("project_definition_limit", "节点资源库最多配置 160 个资源")
	}
	seen := make(map[string]bool, len(resources)*2)
	for i := range resources {
		resource := &resources[i]
		resource.RoleIDs = sliceOrEmpty(resource.RoleIDs)
		if resource.Completion == "" {
			resource.Completion = "any"
		}
		if !registerProjectDefinition(seen, resource.ID, resource.Key, &resource.Name) ||
			(resource.Completion != "any" && resource.Completion != "all") ||
			!validDefinitionIDs(resource.RoleIDs, 80) ||
			(resource.FormID != "" && !configIdentifier.MatchString(resource.FormID)) {
			return invalid("invalid_project_node_resource", "节点资源的标识、键、名称、完成方式、角色或表单无效")
		}
		if !validNodeBaseDuration(resource.BaseDurationWorkdays) {
			return invalid("invalid_project_node_base_duration", "节点资源基准工期须填写 1 至 366 个工作日")
		}
		if err := NormalizeProjectNodeConclusion(resource.Conclusion, resource.Completion); err != nil {
			return err
		}
		if err := NormalizeProjectPlanDeliverables(&resource.PlanDeliverables); err != nil {
			return err
		}
		if resource.PlanDeliverables != nil && len(resource.PlanDeliverables.FieldIDs)+len(resource.PlanDeliverables.Relations) > 0 {
			return invalid("invalid_project_node_resource", "节点资源的交付物只支持自动生成配置")
		}
	}
	return nil
}

func ResolveProjectNodeResources(config *ProjectDefinition) {
	if len(config.NodeResources) == 0 {
		return
	}
	resources := indexBy(config.NodeResources, func(resource ProjectNodeResource) string { return resource.ID })
	for _, workflow := range config.Workflows {
		if workflow.NodeFlow == nil {
			continue
		}
		for i := range workflow.NodeFlow.Nodes {
			node := &workflow.NodeFlow.Nodes[i]
			if resource, ok := resources[node.ResourceID]; ok && node.Completion != AutomaticNodeCompletion {
				node.Completion = resource.Completion
				node.RoleIDs = slices.Clone(resource.RoleIDs)
				node.FormID = resource.FormID
				node.BaseDurationWorkdays = cloneNodeBaseDuration(resource.BaseDurationWorkdays)
				node.Conclusion = CloneProjectNodeConclusion(resource.Conclusion)
			}
		}
	}
}

func cloneNodeBaseDuration(days *int) *int {
	if days == nil {
		return nil
	}
	value := *days
	return &value
}

func VisitProjectNodeResourceIssues(resources []ProjectNodeResource, roles map[string]ProjectRoleDefinition, forms map[string]ProjectForm, visit ProjectPublicationIssueVisitor) bool {
	for _, resource := range resources {
		location := TemplatePublicationLocation{Section: "nodeResources", ID: resource.ID, Name: resource.Name}
		if len(resource.RoleIDs) == 0 || slices.ContainsFunc(resource.RoleIDs, func(id string) bool { return roles[id].ID == "" }) {
			if visit(invalid("invalid_project_node_resource", "节点资源须配置至少一个已定义的负责人角色"), location) {
				return true
			}
		}
		if resource.FormID != "" && forms[resource.FormID].Context != "transition" &&
			visit(invalid("invalid_project_node_resource", "节点资源完成表单须为已定义的流转表单"), location) {
			return true
		}
	}
	return false
}

func RedactProjectNodeResources(config *ProjectDefinition) {
	if len(config.NodeResources) == 0 {
		return
	}
	config.NodeResources = nil
	config.Workflows = slices.Clone(config.Workflows)
	for i := range config.Workflows {
		workflow := &config.Workflows[i]
		workflow.NodeFlow = workitemmodel.WithoutNodeResourceLinks(workflow.NodeFlow)
	}
}

func invalidProjectNodeConclusion(message string) error {
	return invalid("invalid_project_node_conclusion", message)
}

func CloneProjectNodeConclusion(conclusion *ProjectNodeConclusion) *ProjectNodeConclusion {
	if conclusion == nil {
		return nil
	}
	cloned := *conclusion
	cloned.Options = slices.Clone(conclusion.Options)
	cloned.Rules = make([]ProjectNodeConclusionRule, len(conclusion.Rules))
	for i, rule := range conclusion.Rules {
		cloned.Rules[i] = rule
		cloned.Rules[i].WhenOptionIDs = slices.Clone(rule.WhenOptionIDs)
		if rule.Percent != nil {
			percent := *rule.Percent
			cloned.Rules[i].Percent = &percent
		}
		if rule.Quorum != nil {
			quorum := *rule.Quorum
			cloned.Rules[i].Quorum = &quorum
		}
	}
	if len(cloned.Rules) == 0 {
		cloned.Rules = nil
	}
	return &cloned
}

func NormalizeProjectNodeConclusion(conclusion *ProjectNodeConclusion, completion string) error {
	if conclusion == nil {
		return nil
	}
	if completion != "any" && completion != "all" {
		return invalidProjectNodeConclusion("节点完成结论须配置在由负责人确认的节点")
	}
	if len(conclusion.Options) < 2 || len(conclusion.Options) > 10 {
		return invalidProjectNodeConclusion("节点完成结论须配置 2 至 10 个选项")
	}
	options := make(map[string]ProjectNodeConclusionOption, len(conclusion.Options))
	completable := false
	for i := range conclusion.Options {
		option := &conclusion.Options[i]
		option.Name = strings.TrimSpace(option.Name)
		if !configIdentifier.MatchString(option.ID) || options[option.ID].ID != "" || !configText(option.Name, 40) {
			return invalidProjectNodeConclusion("结论选项须有唯一标识和 1 至 40 字的名称")
		}
		switch option.Outcome {
		case NodeConclusionPassed, NodeConclusionNeutral:
			completable = true
		case NodeConclusionFailed:
		default:
			return invalidProjectNodeConclusion("结论选项须标记为通过、未通过或中性")
		}
		options[option.ID] = *option
	}
	if !completable {
		return invalidProjectNodeConclusion("至少一个结论选项须标记为通过或中性")
	}
	if conclusion.Comment == "" {
		conclusion.Comment = NodeConclusionCommentOptional
	}
	switch conclusion.Comment {
	case NodeConclusionCommentNone, NodeConclusionCommentOptional, NodeConclusionCommentRequired:
	default:
		return invalidProjectNodeConclusion("请选择不展示、选填或必填完成意见")
	}
	if completion == "any" {
		if conclusion.Overall != "" || len(conclusion.Rules) != 0 || conclusion.FallbackOptionID != "" {
			return invalidProjectNodeConclusion("任一负责人确认的节点以确认人的个人结论为整体结论，无需配置汇总方式")
		}
		return nil
	}
	switch conclusion.Overall {
	case NodeConclusionOverallIndependent:
		if len(conclusion.Rules) != 0 || conclusion.FallbackOptionID != "" {
			return invalidProjectNodeConclusion("独立填写整体结论时无需配置汇总规则")
		}
		conclusion.Rules = nil
		return nil
	case NodeConclusionOverallRule:
	default:
		return invalidProjectNodeConclusion("会签节点须选择独立填写或按规则汇总整体结论")
	}
	if len(conclusion.Rules) < 1 || len(conclusion.Rules) > 10 {
		return invalidProjectNodeConclusion("按规则汇总须配置 1 至 10 条规则")
	}
	if options[conclusion.FallbackOptionID].ID == "" {
		return invalidProjectNodeConclusion("请选择所有规则都未命中时的整体结论")
	}
	for i := range conclusion.Rules {
		rule := &conclusion.Rules[i]
		rule.WhenOptionIDs = sliceOrEmpty(rule.WhenOptionIDs)
		if err := validateProjectNodeConclusionRule(*rule, options); err != nil {
			return err
		}
	}
	return nil
}

func validateProjectNodeConclusionRule(rule ProjectNodeConclusionRule, options map[string]ProjectNodeConclusionOption) error {
	if options[rule.OptionID].ID == "" || len(rule.WhenOptionIDs) == 0 {
		return invalidProjectNodeConclusion("汇总规则须选择整体结论和至少一个匹配条件")
	}
	switch rule.Source {
	case "", NodeConclusionRuleSourcePersonal:
		if rule.RequiredElementsOnly {
			return invalidProjectNodeConclusion("仅按评审要素汇总的规则可以只统计必需要素")
		}
	case NodeConclusionRuleSourceElements:
	default:
		return invalidProjectNodeConclusion("汇总规则的结论来源须为个人或评审要素")
	}
	if rule.Quorum != nil && *rule.Quorum <= 0 {
		return invalidProjectNodeConclusion("汇总规则的最少票数须为正整数")
	}
	switch rule.Comparison {
	case NodeConclusionMoreThan, NodeConclusionAtLeast:
		if rule.Percent == nil || *rule.Percent < 0 || *rule.Percent > 100 ||
			(rule.Comparison == NodeConclusionMoreThan && *rule.Percent == 100) {
			return invalidProjectNodeConclusion("比例规则须填写 0 至 100 的有效比例，超过规则不能使用 100")
		}
	case NodeConclusionVeto, NodeConclusionUnanimous:
		if rule.Percent != nil {
			return invalidProjectNodeConclusion("一票否决和全票规则无需填写比例")
		}
	default:
		return invalidProjectNodeConclusion("汇总规则须选择超过、至少、一票否决或全票")
	}
	seen := make(map[string]bool, len(rule.WhenOptionIDs))
	for _, id := range rule.WhenOptionIDs {
		valid := options[id].ID != ""
		if rule.Source == NodeConclusionRuleSourceElements {
			valid = ValidNodeConclusionOutcome(id)
		}
		if !valid || seen[id] {
			return invalidProjectNodeConclusion("汇总规则须引用此来源有效且不重复的结论")
		}
		seen[id] = true
	}
	return nil
}

func ValidNodeConclusionOutcome(outcome string) bool {
	return outcome == NodeConclusionPassed || outcome == NodeConclusionFailed || outcome == NodeConclusionNeutral
}

func ValidateProjectNodeConclusionElements(node ProjectWorkflowNode) error {
	if !node.Conclusion.HasElementRules() {
		return nil
	}
	if plan := node.PlanDeliverables; plan == nil || !slices.ContainsFunc(plan.Generate, func(entry ProjectPlanDeliverableGeneration) bool {
		return entry.ConclusionNodeID != ""
	}) {
		return invalidProjectNodeConclusion("按评审要素汇总时，节点须配置至少一个绑定结论的评审要素")
	}
	return nil
}

func NormalizeProjectNodeEdgeConclusions(edge *ProjectNodeEdge) error {
	if len(edge.ConclusionIDs) == 0 {
		edge.ConclusionIDs = nil
		return nil
	}
	if edge.Condition != nil || edge.Otherwise || len(edge.ConclusionIDs) > 10 {
		return invalid("invalid_project_node_edge_conclusion", "按结论分支的连线不能同时配置字段条件或兜底，最多选择 10 个结论")
	}
	seen := make(map[string]bool, len(edge.ConclusionIDs))
	for _, id := range edge.ConclusionIDs {
		if !configIdentifier.MatchString(id) || seen[id] {
			return invalid("invalid_project_node_edge_conclusion", "分支结论须为不重复的结论选项标识")
		}
		seen[id] = true
	}
	return nil
}

func ValidateProjectNodeEdgeConclusions(edge ProjectNodeEdge, source ProjectWorkflowNode) error {
	if source.Conclusion == nil {
		return invalid("invalid_project_node_edge_conclusion", "按结论分支的连线须从配置了完成结论的节点出发")
	}
	for _, id := range edge.ConclusionIDs {
		if _, ok := source.Conclusion.Option(id); !ok {
			return invalid("invalid_project_node_edge_conclusion", "分支结论须是来源节点的结论选项")
		}
	}
	return nil
}
