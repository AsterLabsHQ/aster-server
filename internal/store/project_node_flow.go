package store

import (
	"encoding/json"
	"slices"
	"strings"
)

const (
	maxProjectNodeFlowNodes    = 50
	automaticNodeCompletion    = "automatic"
	NodeAssigneeModeRoleLinked = "role_linked"
	NodeAssigneeModeDirect     = "direct"
	NodeAssigneeModeRoleScope  = "role_scope"
	NodeScheduleModeNodeTotal  = "node_total"
	NodeScheduleModePerPerson  = "per_person"
	NodeScheduleModeDynamic    = "dynamic"
)

type ProjectNodeFlow struct {
	StartNodeID                 string                              `json:"startNodeId"`
	InProgressStatusID          string                              `json:"inProgressStatusId"`
	CompletedStatusID           string                              `json:"completedStatusId"`
	Nodes                       []ProjectWorkflowNode               `json:"nodes"`
	Edges                       []ProjectNodeEdge                   `json:"edges"`
	ActivityDependencies        []ProjectNodeActivityDependency     `json:"activityDependencies,omitempty"`
	ScheduleRules               []ProjectNodeScheduleRule           `json:"scheduleRules,omitempty"`
	CrossProjectDateRulePresets []ProjectCrossProjectDateRulePreset `json:"crossProjectDateRulePresets,omitempty"`
	PlanDraftPermissions        *ProjectPlanDraftPermissions        `json:"planDraftPermissions,omitempty"`
}

type ProjectWorkflowNode struct {
	ID                         string                   `json:"id"`
	Name                       string                   `json:"name"`
	ResourceID                 string                   `json:"resourceId,omitempty"`
	Completion                 string                   `json:"completion"`
	AutoCompleteOnDeliverables bool                     `json:"autoCompleteOnDeliverables,omitempty"`
	Restricted                 bool                     `json:"restricted,omitempty"`
	TimeTrackingDisabled       bool                     `json:"timeTrackingDisabled,omitempty"`
	RequireActualWorkTime      bool                     `json:"requireActualWorkTime,omitempty"`
	TrackUnscheduled           bool                     `json:"trackUnscheduled,omitempty"`
	ScheduleRequired           bool                     `json:"scheduleRequired,omitempty"`
	AssigneeMode               string                   `json:"assigneeMode,omitempty"`
	AssigneeDefaults           *NodeAssigneeDefaults    `json:"assigneeDefaults,omitempty"`
	PlanDeliverables           *ProjectPlanDeliverables `json:"planDeliverables,omitempty"`
	Issues                     *ProjectNodeReviewIssues `json:"issues,omitempty"`
	DefaultScheduleMode        string                   `json:"defaultScheduleMode,omitempty"`
	RoleIDs                    []string                 `json:"roleIds"`
	TrimRoleIDs                []string                 `json:"trimRoleIds,omitempty"`
	FormID                     string                   `json:"formId,omitempty"`
	ReturnToNodeIDs            []string                 `json:"returnToNodeIds,omitempty"`
	BaseDurationWorkdays       *int                     `json:"baseDurationWorkdays,omitempty"`
	Milestone                  bool                     `json:"milestone,omitempty"`
	Conclusion                 *ProjectNodeConclusion   `json:"conclusion,omitempty"`
}

func effectiveNodeAssigneeMode(node ProjectWorkflowNode) string {
	if node.AssigneeMode == "" {
		return NodeAssigneeModeRoleLinked
	}
	return node.AssigneeMode
}

func effectiveNodeScheduleMode(node ProjectWorkflowNode) string {
	if node.DefaultScheduleMode == "" {
		return NodeScheduleModeNodeTotal
	}
	return node.DefaultScheduleMode
}

func validateProjectNodeScheduleMode(node ProjectWorkflowNode) error {
	switch effectiveNodeScheduleMode(node) {
	case NodeScheduleModeNodeTotal:
		return nil
	case NodeScheduleModePerPerson, NodeScheduleModeDynamic:
		if node.Completion != automaticNodeCompletion {
			return nil
		}
		return invalid("invalid_project_node_schedule_mode", "按人汇总和动态计算须配置在由负责人确认的节点")
	default:
		return invalid("invalid_project_node_schedule_mode", "请选择有效的默认排期方式")
	}
}

func validateProjectMilestoneNode(node ProjectWorkflowNode) error {
	if node.Milestone && ((node.Completion != "any" && node.Completion != "all") ||
		node.BaseDurationWorkdays != nil || effectiveNodeScheduleMode(node) != NodeScheduleModeNodeTotal) {
		return invalid("invalid_project_node_milestone", "里程碑须由负责人确认，只设置截止日期，不能配置基准工期或按人排期")
	}
	return nil
}

func validProjectAutomaticNode(node ProjectWorkflowNode) bool {
	return node.Completion == automaticNodeCompletion && node.ResourceID == "" && node.FormID == "" && node.Conclusion == nil &&
		!node.Restricted && !node.Milestone && effectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleLinked && node.AssigneeDefaults == nil &&
		effectiveNodeScheduleMode(node) == NodeScheduleModeNodeTotal && len(node.RoleIDs) == 0
}

func crossSpaceFlowAutomaticNode(node ProjectWorkflowNode) bool {
	return !node.AutoCompleteOnDeliverables && validProjectAutomaticNode(node)
}

func validateProjectNodePlanDeliverables(node ProjectWorkflowNode) error {
	plan := node.PlanDeliverables
	if node.AutoCompleteOnDeliverables {
		if node.Completion != automaticNodeCompletion || plan == nil ||
			!slices.ContainsFunc(plan.Generate, projectPlanDeliverableMayRequireCompletion) {
			return invalid("invalid_project_plan_deliverable_automatic_node", "交付物自动完成须使用自动节点，并配置至少一个完成前必需的生成交付物")
		}
		if len(plan.FieldIDs)+len(plan.Relations) != 0 {
			return invalid("invalid_project_plan_deliverable_automatic_node", "交付物自动完成节点仅支持生成交付物配置")
		}
		return nil
	}
	if plan != nil && (node.Completion == automaticNodeCompletion || node.Milestone) {
		return invalidProjectPlanDeliverables()
	}
	return nil
}

func invalidProjectAutomaticNode() error {
	return invalid("invalid_project_automatic_node", "自动完成节点不能配置负责人、流转表单、完成结论、受限模式或节点资源")
}

func validateProjectNodeAssigneeMode(node ProjectWorkflowNode, publishing bool) error {
	mode := effectiveNodeAssigneeMode(node)
	switch mode {
	case NodeAssigneeModeRoleLinked, NodeAssigneeModeDirect, NodeAssigneeModeRoleScope:
	default:
		return invalid("invalid_project_node_assignee_mode", "请选择有效的节点负责人分配方式")
	}
	if node.Completion == automaticNodeCompletion {
		if !validProjectAutomaticNode(node) {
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

type ProjectNodeEdge struct {
	From      string                `json:"from"`
	To        string                `json:"to"`
	Condition *ProjectNodeCondition `json:"condition,omitempty"`
	// ConclusionIDs selects the edge when the source node completes with one of these overall
	// conclusions, so a failed review can take a rework branch.
	ConclusionIDs []string `json:"conclusionIds,omitempty"`
	Otherwise     bool     `json:"otherwise,omitempty"`
}

type ProjectNodeActivityDependency struct {
	TargetNodeID      string `json:"targetNodeId"`
	PredecessorNodeID string `json:"predecessorNodeId"`
	Kind              string `json:"kind"`
	ScheduleLinked    *bool  `json:"scheduleLinked,omitempty"`
}

func normalizePresetScheduleLink(value *bool) *bool {
	if scheduleLinkEnabled(value) {
		return nil
	}
	cloned := *value
	return &cloned
}

func normalizeProjectNodeActivityDependencies(dependencies []ProjectNodeActivityDependency) []ProjectNodeActivityDependency {
	cloned := slices.Clone(dependencies)
	for i := range cloned {
		cloned[i].ScheduleLinked = normalizePresetScheduleLink(cloned[i].ScheduleLinked)
	}
	return cloned
}

type ProjectNodeCondition struct {
	FieldID string          `json:"fieldId"`
	Equals  json.RawMessage `json:"equals"`
}

func normalizeProjectNodeFlowDraft(flow *ProjectNodeFlow) error {
	flow.Nodes, flow.Edges = sliceOrEmpty(flow.Nodes), sliceOrEmpty(flow.Edges)
	if len(flow.Nodes) > maxProjectNodeFlowNodes || len(flow.Edges) > 250 {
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
			(node.Completion != "any" && node.Completion != "all" && node.Completion != automaticNodeCompletion) {
			return invalid("invalid_project_workflow_node", "节点标识、名称、完成方式、角色、表单或退回配置无效")
		}
		if !validDefinitionIDs(node.TrimRoleIDs, 80) {
			return invalid("invalid_project_node_trim_role", "节点的评审要素裁剪角色须使用有效且不重复的角色标识，最多配置 80 个")
		}
		if err := validateProjectNodeWorkTime(*node); err != nil {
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
		if err := normalizeNodeAssigneeDefaults(node); err != nil {
			return err
		}
		if err := normalizeProjectPlanDeliverables(&node.PlanDeliverables); err != nil {
			return err
		}
		if err := validateProjectNodePlanDeliverables(*node); err != nil {
			return err
		}
		if err := normalizeProjectNodeReviewIssues(node.Issues); err != nil {
			return err
		}
		if !validNodeBaseDuration(node.BaseDurationWorkdays) {
			return invalid("invalid_project_node_base_duration", "节点基准工期须填写 1 至 366 个工作日")
		}
		if node.Completion != automaticNodeCompletion {
			if err := normalizeProjectNodeConclusion(node.Conclusion, node.Completion); err != nil {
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
		if err := normalizeProjectNodeEdgeConclusions(edge); err != nil {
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
			(dependency.Kind != taskDependencyFinishToStart && dependency.Kind != taskDependencyFinishToFinish) {
			return invalid("invalid_project_node_activity_dependency", "节点活动依赖须包含有效的目标、前置节点和依赖类型")
		}
	}
	flow.ActivityDependencies = normalizeProjectNodeActivityDependencies(flow.ActivityDependencies)
	if err := normalizeProjectNodeScheduleRules(flow); err != nil {
		return err
	}
	if err := normalizeProjectPlanDraftPermissions(flow); err != nil {
		return err
	}
	return normalizeProjectCrossProjectDateRulePresets(flow)
}

func validNodeBaseDuration(days *int) bool {
	return days == nil || (*days >= 1 && *days <= maxRecordPlanWorkdays)
}

func validateProjectNodeUnscheduledTracking(node ProjectWorkflowNode) error {
	if node.TrackUnscheduled && (node.Completion == automaticNodeCompletion || node.Milestone) {
		return invalid("invalid_project_node_unscheduled_tracking", "仅手动非里程碑节点可追踪未排期")
	}
	return nil
}

func validateProjectNodeFlowGraph(workflow ProjectWorkflow, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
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
			if err := validateProjectNodeEdgeConclusions(edge, nodes[edge.From]); err != nil {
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
		if err := validateProjectNodeWorkTime(node); err != nil {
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
		if err := validateProjectNodeConclusionElements(node); err != nil {
			return projectPublicationItem(location, node.ID, node.Name), err
		}
		counts := branches[node.ID]
		if counts.otherwise > 1 || (counts.conditional == 0 && counts.otherwise > 0) ||
			(counts.conditional > 0 && counts.otherwise == 0 && counts.unconditional == 0) {
			return projectPublicationItem(location, node.ID, node.Name), invalid("invalid_project_node_branch", "每个节点最多一条兜底连线，条件分支须有无条件或兜底出口")
		}
	}
	// Start-only topological traversal also rejects nodes disconnected from the start.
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
		ancestors := reachableNodeAncestors(node.ID, predecessors)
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
		if scheduleLinkEnabled(dependency.ScheduleLinked) {
			target := dependency.TargetNodeID
			schedulePredecessors[target] = append(schedulePredecessors[target], dependency.PredecessorNodeID)
		}
	}
	if at, err := validateProjectNodeScheduleRuleGraph(flow.ScheduleRules, nodes, schedulePredecessors, location); err != nil {
		return at, err
	}
	return validateProjectCrossProjectDateRuleGraph(flow.CrossProjectDateRulePresets, nodes, schedulePredecessors, location)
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
		if reachableNodeAncestors(predecessorID, predecessors)[targetID] {
			return dependencyLocation, invalid("project_node_activity_dependency_cycle", "节点活动依赖与流程前进连线不能形成循环")
		}
		seen[pair] = true
		predecessors[targetID] = append(predecessors[targetID], predecessorID)
	}
	return location, nil
}

func reachableNodeAncestors(start string, predecessors map[string][]string) map[string]bool {
	seen := map[string]bool{}
	queue := append([]string{}, predecessors[start]...)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if !seen[id] {
			seen[id] = true
			queue = append(queue, predecessors[id]...)
		}
	}
	return seen
}

func validateProjectNodeReferences(node ProjectWorkflowNode, roles map[string]ProjectRoleDefinition, forms map[string]ProjectForm) error {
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

func validateProjectNodeConditionReference(condition *ProjectNodeCondition, fields map[string]ProjectField) error {
	if condition == nil {
		return nil
	}
	field := fields[condition.FieldID]
	if field.Kind != "select" && field.Kind != "boolean" {
		return invalid("invalid_project_node_condition", "节点分支条件须引用已定义的单选或布尔字段")
	}
	if err := validateRecordFieldValue(field.asProjectField(true), condition.Equals); err != nil {
		return invalid("invalid_project_node_condition", "节点分支条件须使用字段允许的值")
	}
	return nil
}

func validateProjectNodeBinding(node ProjectWorkflowNode, typeID string, roles map[string]bool, forms map[string]ProjectForm) error {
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
