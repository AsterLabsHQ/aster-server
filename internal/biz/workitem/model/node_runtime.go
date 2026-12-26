package model

import (
	"encoding/json"
	"iter"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const (
	NodeInactive          = "inactive"
	NodeWaiting           = "waiting"
	NodeActive            = "active"
	NodeCompleted         = "completed"
	NodeSkipped           = "skipped"
	RecordNodeAttemptPage = 100

	AutomaticNodeCompletion    = "automatic"
	NodeAssigneeModeRoleLinked = "role_linked"
	NodeAssigneeModeDirect     = "direct"
	NodeAssigneeModeRoleScope  = "role_scope"
	NodeAssigneeDefaultsUnion  = "union"
	MaxRecordNodeAssignees     = 50

	RecordNodeOverrideAction            = "override_confirm"
	RecordNodeConfirmationOverrideEvent = "work_item.node_confirmation_overridden"
	NodeConfirmationOverrideReasonField = "node_confirmation_override_reason"
	RecordNodeConfirmedEvent            = "work_item.node_confirmed"
	NodeReviewOpinionHistoryField       = "node_review_opinion"
	RecordNodeAssigneesChangedEvent     = "work_item.node_assignees_changed"

	BusinessLineNodeAdmin      = "admin"
	BusinessLineNodeSuperAdmin = "super_admin"

	MigratedNodeCarried   = "carried"
	MigratedNodeComplete  = "confirmed_by_migration"
	MigratedNodeRestarted = "restarted"

	NodeConclusionPassed             = "passed"
	NodeConclusionFailed             = "failed"
	NodeConclusionNeutral            = "neutral"
	NodeConclusionCommentNone        = "none"
	NodeConclusionCommentOptional    = "optional"
	NodeConclusionCommentRequired    = "required"
	NodeConclusionOverallRule        = "rule"
	NodeConclusionOverallIndependent = "independent"
	NodeConclusionMoreThan           = "more_than"
	NodeConclusionAtLeast            = "at_least"
	NodeConclusionVeto               = "veto"
	NodeConclusionUnanimous          = "unanimous"
	NodeConclusionRuleSourcePersonal = "personal"
	NodeConclusionRuleSourceElements = "elements"
	NodeConclusionSourceSingle       = "single"
	NodeConclusionSourceRule         = "rule"
	NodeConclusionSourceIndependent  = "independent"
	NodeConclusionSourceOverride     = "override"
	MaxNodeConclusionComment         = 1000

	RecordNodeWorkTimeRequiredCode  = "node_work_time_required"
	RecordNodeCountersignaturesCode = "node_intent_waiting_for_countersignatures"
)

const (
	taskDependencyFinishToStartConst = "finish_to_start"
)

// RecordNodeAttemptRef identifies one node round for revocation and audit payloads.
type RecordNodeAttemptRef struct {
	NodeID  string `json:"nodeId"`
	Attempt int    `json:"attempt"`
}

// RecordNodeState holds the ordered attempt ledger of a record's node workflow.
type RecordNodeState struct {
	Attempts []configmodel.RecordNodeAttempt `json:"attempts"`
}

// NodeActionTime returns the microsecond-truncated UTC timestamp used on node attempts.
func NodeActionTime() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// NewRecordNodeState initializes a node state with the start node active.
func NewRecordNodeState(flow configmodel.ProjectNodeFlow) RecordNodeState {
	var state RecordNodeState
	state.OpenAttempt(flow.StartNodeID, NodeActive, NodeActionTime())
	return state
}

// OpenAttempt appends a new attempt for nodeID in status and returns its slice index.
func (state *RecordNodeState) OpenAttempt(nodeID, status string, now time.Time) int {
	attempt := configmodel.RecordNodeAttempt{
		NodeID: nodeID, Attempt: state.NextAttempt(nodeID), State: status, OpenedAt: now,
		Votes: []configmodel.RecordNodeVote{}, SelectedSuccessorIDs: []string{},
	}
	if status == NodeSkipped {
		attempt.ClosedAt = &now
	}
	state.Attempts = append(state.Attempts, attempt)
	return len(state.Attempts) - 1
}

// NextAttempt returns the next attempt number for nodeID.
func (state RecordNodeState) NextAttempt(nodeID string) int {
	for i := len(state.Attempts) - 1; i >= 0; i-- {
		if state.Attempts[i].NodeID == nodeID {
			return state.Attempts[i].Attempt + 1
		}
	}
	return 1
}

// CurrentAttempts maps each nodeID to the index of its current non-invalidated attempt.
func (state RecordNodeState) CurrentAttempts() map[string]int {
	current := make(map[string]int)
	for i, attempt := range state.Attempts {
		if attempt.InvalidatedAt == nil {
			current[attempt.NodeID] = i
		}
	}
	return current
}

// CanReturn reports whether target is an upstream completed node reaching from via selected edges.
func (state RecordNodeState) CanReturn(current map[string]int, from, target string) bool {
	visited := make(map[string]bool)
	queue := []string{target}
	for i := 0; i < len(queue); i++ {
		nodeID := queue[i]
		if nodeID == from {
			return true
		}
		index, exists := current[nodeID]
		if visited[nodeID] || !exists || state.Attempts[index].State != NodeCompleted {
			continue
		}
		visited[nodeID] = true
		queue = append(queue, state.Attempts[index].SelectedSuccessorIDs...)
	}
	return false
}

// Status derives the record status from its current node attempts.
func (state RecordNodeState) Status(flow RecordFlowSnapshot, current map[string]int) string {
	startIndex, started := current[flow.NodeFlow.StartNodeID]
	if !started || state.Attempts[startIndex].State == NodeActive {
		return flow.InitialStatusID
	}
	for _, node := range flow.NodeFlow.Nodes {
		if index, exists := current[node.ID]; !exists || state.Attempts[index].State == NodeActive {
			return flow.NodeFlow.InProgressStatusID
		}
	}
	return flow.NodeFlow.CompletedStatusID
}

// ConfirmRecordNodeAttempt records a vote and optionally completes the attempt.
func ConfirmRecordNodeAttempt(attempt *configmodel.RecordNodeAttempt, memberID string, alreadyConfirmed, complete bool, input RecordNodeActionInput,
	conclusion *configmodel.RecordNodeConclusion, edges []configmodel.ProjectNodeEdge, values map[string]json.RawMessage, now time.Time) {
	if !alreadyConfirmed {
		attempt.Votes = append(attempt.Votes, configmodel.RecordNodeVote{MemberID: memberID, ConfirmedAt: now})
	}
	if input.ConclusionID != "" {
		for i := range attempt.Votes {
			if vote := &attempt.Votes[i]; vote.MemberID == memberID && vote.RevokedAt == nil {
				vote.ConclusionID, vote.Comment = input.ConclusionID, input.Comment
			}
		}
	}
	attempt.Conclusion = conclusion
	if complete {
		FinishRecordNodeAttempt(attempt, edges, values, now)
	}
}

// FinishRecordNodeAttempt marks attempt completed and evaluates outgoing branch selection.
func FinishRecordNodeAttempt(attempt *configmodel.RecordNodeAttempt, edges []configmodel.ProjectNodeEdge, values map[string]json.RawMessage, now time.Time) {
	attempt.State = NodeCompleted
	attempt.ClosedAt = &now
	attempt.SelectedSuccessorIDs = SelectRecordNodeSuccessors(edges, values, attempt.Conclusion)
}

// InvalidateRecordNodeAttemptVotes revokes memberID's active vote on an open attempt.
func InvalidateRecordNodeAttemptVotes(attempt *configmodel.RecordNodeAttempt, memberID string) bool {
	if attempt.State != NodeActive || attempt.InvalidatedAt != nil {
		return false
	}
	for i := range attempt.Votes {
		vote := &attempt.Votes[i]
		if vote.MemberID == memberID && vote.RevokedAt == nil {
			now := NodeActionTime()
			vote.RevokedAt = &now
			attempt.Conclusion = nil
			return true
		}
	}
	return false
}

// RecordNodeGraph is the compiled DAG topology of a ProjectNodeFlow.
type RecordNodeGraph struct {
	Incoming   map[string][]string
	Outgoing   map[string][]configmodel.ProjectNodeEdge
	Ordered    []string
	Restricted map[string]bool
}

// CompileRecordNodeGraph compiles flow into topological order and adjacency maps.
func CompileRecordNodeGraph(flow configmodel.ProjectNodeFlow) RecordNodeGraph {
	graph := RecordNodeGraph{
		Incoming: make(map[string][]string, len(flow.Nodes)),
		Outgoing: make(map[string][]configmodel.ProjectNodeEdge, len(flow.Nodes)),
		Ordered:  make([]string, 0, len(flow.Nodes)),
	}
	for _, node := range flow.Nodes {
		if node.Restricted {
			if graph.Restricted == nil {
				graph.Restricted = make(map[string]bool)
			}
			graph.Restricted[node.ID] = true
		}
	}
	remaining := make(map[string]int, len(flow.Nodes))
	for _, edge := range flow.Edges {
		graph.Incoming[edge.To] = append(graph.Incoming[edge.To], edge.From)
		graph.Outgoing[edge.From] = append(graph.Outgoing[edge.From], edge)
		remaining[edge.To]++
	}
	graph.Ordered = append(graph.Ordered, flow.StartNodeID)
	for i := 0; i < len(graph.Ordered); i++ {
		for _, edge := range graph.Outgoing[graph.Ordered[i]] {
			remaining[edge.To]--
			if remaining[edge.To] == 0 {
				graph.Ordered = append(graph.Ordered, edge.To)
			}
		}
	}
	return graph
}

// NodeConditionMatches evaluates a node branch condition against values.
func NodeConditionMatches(condition configmodel.ProjectNodeCondition, values map[string]json.RawMessage) bool {
	var actual, expected any
	if json.Unmarshal(values[condition.FieldID], &actual) != nil || json.Unmarshal(condition.Equals, &expected) != nil {
		return false
	}
	switch value := expected.(type) {
	case string:
		actual, ok := actual.(string)
		return ok && actual == value
	case bool:
		actual, ok := actual.(bool)
		return ok && actual == value
	default:
		return false
	}
}

// SelectRecordNodeSuccessors evaluates outgoing edges for values and conclusion.
func SelectRecordNodeSuccessors(edges []configmodel.ProjectNodeEdge, values map[string]json.RawMessage, conclusion *configmodel.RecordNodeConclusion) []string {
	selected := make([]string, 0, len(edges))
	var fallback string
	matched := false
	for _, edge := range edges {
		switch {
		case edge.Otherwise:
			fallback = edge.To
		case len(edge.ConclusionIDs) > 0:
			if conclusion != nil && slices.Contains(edge.ConclusionIDs, conclusion.OptionID) {
				matched = true
				selected = append(selected, edge.To)
			}
		case edge.Condition == nil:
			selected = append(selected, edge.To)
		case NodeConditionMatches(*edge.Condition, values):
			matched = true
			selected = append(selected, edge.To)
		}
	}
	if !matched && fallback != "" {
		selected = append(selected, fallback)
	}
	return selected
}

// NextState computes whether nodeID is ready to become active, skipped, or remain inactive.
func (graph RecordNodeGraph) NextState(state RecordNodeState, current map[string]int, nodeID string) string {
	if _, exists := current[nodeID]; exists {
		return NodeInactive
	}
	parents := graph.Incoming[nodeID]
	selected := len(parents) == 0
	for _, parent := range parents {
		index, exists := current[parent]
		if !exists || state.Attempts[index].State == NodeActive {
			return NodeInactive
		}
		selected = selected || slices.Contains(state.Attempts[index].SelectedSuccessorIDs, nodeID)
	}
	if selected {
		return NodeActive
	}
	return NodeSkipped
}

// AdvanceWithStartGate opens ready non-blocked active nodes and skipped nodes in topological order.
func (graph RecordNodeGraph) AdvanceWithStartGate(state *RecordNodeState, current map[string]int, now time.Time, blocked map[string]bool) {
	for _, nodeID := range graph.Ordered {
		status := graph.NextState(*state, current, nodeID)
		if status == NodeSkipped || (status == NodeActive && !blocked[nodeID]) {
			current[nodeID] = state.OpenAttempt(nodeID, status, now)
		}
	}
}

// RecordNodeWaitingForStart identifies nodes selected by the workflow graph but waiting at a start gate.
func RecordNodeWaitingForStart(flow RecordFlowSnapshot, state RecordNodeState, current map[string]int) map[string]bool {
	graph := CompileRecordNodeGraph(*flow.NodeFlow)
	var waiting map[string]bool
	for _, nodeID := range graph.Ordered {
		if graph.NextState(state, current, nodeID) == NodeActive {
			if waiting == nil {
				waiting = make(map[string]bool)
			}
			waiting[nodeID] = true
		}
	}
	return waiting
}

// MarkReturn records return metadata on the returning attempt after verifying the return path.
func (graph RecordNodeGraph) MarkReturn(state *RecordNodeState, current map[string]int, index int, node configmodel.ProjectWorkflowNode, memberID string, input RecordNodeActionInput) error {
	if !slices.Contains(node.ReturnToNodeIDs, input.TargetNodeID) || !state.CanReturn(current, node.ID, input.TargetNodeID) {
		return errs.Conflict("invalid_node_return", "只能退回到当前路径中已完成且允许退回的上游节点")
	}
	attempt := &state.Attempts[index]
	attempt.ReturningMemberID = memberID
	attempt.ReturnTargetNodeID = input.TargetNodeID
	attempt.ReturnReason = input.Reason
	return nil
}

// InvalidateReturnPath marks attempts on target and its descendants invalidated.
func (graph RecordNodeGraph) InvalidateReturnPath(state *RecordNodeState, current map[string]int, target string, now time.Time) {
	for nodeID := range graph.ReturnPath(target) {
		if index, exists := current[nodeID]; exists {
			state.Attempts[index].InvalidatedAt = &now
			delete(current, nodeID)
		}
	}
}

// ReturnPath yields target followed by all reachable downstream nodes in topological order.
func (graph RecordNodeGraph) ReturnPath(target string) iter.Seq[string] {
	return func(yield func(string) bool) {
		descendants := map[string]bool{target: true}
		for _, nodeID := range graph.Ordered {
			if !descendants[nodeID] {
				continue
			}
			if !yield(nodeID) {
				return
			}
			for _, edge := range graph.Outgoing[nodeID] {
				descendants[edge.To] = true
			}
		}
	}
}

// DelegatedReturnAllowed reports whether role may return to target without touching restricted nodes.
func (graph RecordNodeGraph) DelegatedReturnAllowed(state RecordNodeState, current map[string]int, target, role string) bool {
	if role != BusinessLineNodeAdmin || len(graph.Restricted) == 0 {
		return true
	}
	if graph.Restricted[target] {
		return false
	}
	for nodeID := range graph.ReturnPath(target) {
		if index, exists := current[nodeID]; exists && graph.Restricted[nodeID] {
			status := state.Attempts[index].State
			if status == NodeActive || status == NodeCompleted {
				return false
			}
		}
	}
	return true
}

// DeliverableCompletionCandidates iterates over active deliverable auto-complete attempts in topological order.
func (graph RecordNodeGraph) DeliverableCompletionCandidates(definitions map[string]configmodel.ProjectWorkflowNode,
	state RecordNodeState, current map[string]int) iter.Seq2[configmodel.ProjectWorkflowNode, int] {
	return func(yield func(configmodel.ProjectWorkflowNode, int) bool) {
		for _, nodeID := range graph.Ordered {
			index, exists := current[nodeID]
			node := definitions[nodeID]
			if !exists || !IsDeliverableAutomaticAttempt(node, state.Attempts[index]) {
				continue
			}
			if !yield(node, index) {
				return
			}
		}
	}
}

// IsDeliverableAutomaticAttempt reports whether attempt is an eligible auto-complete-on-deliverables round.
func IsDeliverableAutomaticAttempt(node configmodel.ProjectWorkflowNode, attempt configmodel.RecordNodeAttempt) bool {
	return node.ID != "" && node.ID == attempt.NodeID && attempt.Attempt > 0 &&
		attempt.State == NodeActive && attempt.InvalidatedAt == nil && !attempt.ArchivedByWorkflowMigration && len(attempt.Votes) == 0 &&
		node.Completion == AutomaticNodeCompletion && node.AutoCompleteOnDeliverables && node.PlanDeliverables != nil &&
		slices.ContainsFunc(node.PlanDeliverables.Generate, func(binding configmodel.ProjectPlanDeliverableGeneration) bool { return binding.RequireCompletion })
}

// ProjectRecordNodeFlow projects the base RecordNodeFlow from record, flow, and state.
func ProjectRecordNodeFlow(record Record, flow RecordFlowSnapshot, state RecordNodeState) RecordNodeFlow {
	current := state.CurrentAttempts()
	waiting := RecordNodeWaitingForStart(flow, state, current)
	nodes := make([]configmodel.RecordNode, 0, len(flow.NodeFlow.Nodes))
	for _, definition := range flow.NodeFlow.Nodes {
		node := configmodel.RecordNode{NodeID: definition.ID, Milestone: definition.Milestone, State: NodeInactive, ConfirmedMemberIDs: []string{}}
		if index, exists := current[node.NodeID]; exists {
			attempt := state.Attempts[index]
			node.Attempt = attempt.Attempt
			node.State = attempt.State
			node.ConfirmedMemberIDs = attempt.ConfirmedMembers()
			node.Conclusion = attempt.Conclusion
		} else if waiting[node.NodeID] {
			node.State = NodeWaiting
			node.BlockingReason = "前置活动完成后将自动开始"
		}
		nodes = append(nodes, node)
	}
	start := max(0, len(state.Attempts)-RecordNodeAttemptPage)
	forms := make(map[string]*configmodel.RecordTransitionForm)
	for _, node := range flow.NodeFlow.Nodes {
		if form := flow.Forms[node.FormID]; form != nil {
			forms[node.FormID] = form
		}
	}
	status := NodeActive
	if record.Status == flow.NodeFlow.CompletedStatusID {
		status = NodeCompleted
	}
	attempts := state.Attempts[start:]
	if attempts == nil {
		attempts = []configmodel.RecordNodeAttempt{}
	}
	return RecordNodeFlow{
		RecordID: record.ID, Revision: record.Revision, WorkflowID: record.WorkflowID,
		Status: record.Status, State: status,
		NodeFlow: *flow.NodeFlow, Forms: forms, Nodes: nodes, Attempts: attempts, HasOlderAttempts: start > 0,
	}
}

// EffectiveNodeAssigneeMode returns node.AssigneeMode defaulting to role_linked.
func EffectiveNodeAssigneeMode(node configmodel.ProjectWorkflowNode) string {
	if node.AssigneeMode == "" {
		return NodeAssigneeModeRoleLinked
	}
	return node.AssigneeMode
}

// ContainsNodeRole reports whether memberID holds any role in roles.
func ContainsNodeRole(roles []string, assignments map[string][]string, memberID string) bool {
	return slices.ContainsFunc(roles, func(role string) bool { return slices.Contains(assignments[role], memberID) })
}

// RecordNodeAssigneesFromEditors resolves eligible node assignees from project editors.
func RecordNodeAssigneesFromEditors(roles map[string][]string, node configmodel.ProjectWorkflowNode, explicit, editors []string) map[string]bool {
	eligible := make(map[string]bool)
	mode := EffectiveNodeAssigneeMode(node)
	for _, memberID := range editors {
		assigned := slices.Contains(explicit, memberID)
		if mode == NodeAssigneeModeRoleLinked {
			assigned = ContainsNodeRole(node.RoleIDs, roles, memberID)
		} else if mode == NodeAssigneeModeRoleScope {
			assigned = assigned && ContainsNodeRole(node.RoleIDs, roles, memberID)
		}
		if assigned {
			eligible[memberID] = true
		}
	}
	return eligible
}

// RecordNodeAssigneesReady reports whether every required role/assignee slot for node has an eligible member.
func RecordNodeAssigneesReady(node configmodel.ProjectWorkflowNode, roles map[string][]string, eligible map[string]bool) bool {
	if len(eligible) == 0 {
		return false
	}
	if EffectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
		return true
	}
	for _, role := range node.RoleIDs {
		if !slices.ContainsFunc(roles[role], func(memberID string) bool { return eligible[memberID] }) {
			return false
		}
	}
	return true
}

// RecordNodeAssigneePhaseEditable reports whether a node in phase can have its assignees edited.
func RecordNodeAssigneePhaseEditable(node configmodel.ProjectWorkflowNode, record Record, flow RecordFlowSnapshot, phase string, managesRestricted bool) bool {
	return record.ArchivedAt == nil && record.Status != flow.NodeFlow.CompletedStatusID &&
		node.Completion != AutomaticNodeCompletion &&
		phase != NodeCompleted && phase != NodeSkipped && (!node.Restricted || managesRestricted)
}

// EditableRecordNodeAssignees reports whether a non-role-linked node can have explicit assignees edited.
func EditableRecordNodeAssignees(node configmodel.ProjectWorkflowNode, record Record, flow RecordFlowSnapshot, phase string, managesRestricted bool) bool {
	return EffectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked &&
		RecordNodeAssigneePhaseEditable(node, record, flow, phase, managesRestricted)
}

// ActiveNodeAssigneeRoles returns node.RoleIDs that are currently active on record.
func ActiveNodeAssigneeRoles(node configmodel.ProjectWorkflowNode, record Record) []string {
	var active []string
	for _, id := range node.RoleIDs {
		if slices.ContainsFunc(record.RoleDefinitions, func(role configmodel.ProjectRoleDefinition) bool { return role.ID == id }) {
			active = append(active, id)
		}
	}
	return active
}

// AssignableRecordNodeMembers filters editors to those allowed for node's assignee mode.
func AssignableRecordNodeMembers(node configmodel.ProjectWorkflowNode, roles map[string][]string, editors []string) []string {
	if EffectiveNodeAssigneeMode(node) == NodeAssigneeModeDirect {
		return editors
	}
	var allowed []string
	for _, id := range editors {
		if ContainsNodeRole(node.RoleIDs, roles, id) {
			allowed = append(allowed, id)
		}
	}
	return allowed
}

// ResolveNodeAssigneeDefaults evaluates node's default assignee rules for record.
func ResolveNodeAssigneeDefaults(node configmodel.ProjectWorkflowNode, record Record, businessLineKey string, bindings map[string][]string) ([]string, error) {
	mode := EffectiveNodeAssigneeMode(node)
	defaults := node.AssigneeDefaults
	if defaults == nil || node.Completion == AutomaticNodeCompletion || (mode != NodeAssigneeModeDirect && mode != NodeAssigneeModeRoleScope) {
		return nil, nil
	}
	selected := make(map[string]struct{})
	addMembers := func(bindingKey string, roleIDs []string) {
		if mode == NodeAssigneeModeDirect {
			for _, member := range bindings[bindingKey] {
				selected[member] = struct{}{}
			}
			return
		}
		for _, role := range roleIDs {
			if slices.Contains(node.RoleIDs, role) {
				for _, member := range record.RoleAssignments[role] {
					selected[member] = struct{}{}
				}
			}
		}
	}
	matched := false
	for _, rule := range defaults.Rules {
		if !RecordCreationRuleMatches(rule.Conditions, rule.BusinessLineKey, businessLineKey, record.Values) {
			continue
		}
		matched = true
		addMembers(rule.BindingKey, rule.RoleIDs)
		if defaults.Mode != NodeAssigneeDefaultsUnion {
			break
		}
	}
	if !matched && defaults.Fallback != nil {
		addMembers(defaults.Fallback.BindingKey, defaults.Fallback.RoleIDs)
	}
	if len(selected) > MaxRecordNodeAssignees {
		return nil, errs.Invalid("node_assignee_default_limit", "节点默认负责人不能超过 50 人")
	}
	return slices.Sorted(maps.Keys(selected)), nil
}

// RecordNodeAssigneesChangedData builds the event payload for work_item.node_assignees_changed.
func RecordNodeAssigneesChangedData(workflowID, nodeID string, before, members []string) map[string]any {
	if before == nil {
		before = []string{}
	}
	return map[string]any{
		"nodeId": nodeID, "workflowId": workflowID, "previousMemberIds": before, "memberIds": members,
	}
}

// PresetNodeStartBlocks computes finish_to_start node preset blocks for migration / creation.
func PresetNodeStartBlocks(flow configmodel.ProjectNodeFlow, state RecordNodeState, current map[string]int) map[string]bool {
	var blocked map[string]bool
	for _, edge := range flow.ActivityDependencies {
		if edge.Kind == taskDependencyFinishToStartConst && !PresetNodeCompleted(state, current, edge.PredecessorNodeID) {
			if blocked == nil {
				blocked = make(map[string]bool)
			}
			blocked[edge.TargetNodeID] = true
		}
	}
	return blocked
}

// PresetNodeCompleted reports whether nodeID is completed in current.
func PresetNodeCompleted(state RecordNodeState, current map[string]int, nodeID string) bool {
	index, exists := current[nodeID]
	return exists && state.Attempts[index].State == NodeCompleted
}

// RecordNodeConclusionEvidence holds element outcome counts for rule-based node conclusions.
type RecordNodeConclusionEvidence struct {
	Elements                 []string
	ElementsEligible         int
	RequiredElements         []string
	RequiredElementsEligible int
}

// AddElementOutcome records one attached review element's outcome.
func (evidence *RecordNodeConclusionEvidence) AddElementOutcome(outcome string, requiresCompletion bool) {
	evidence.ElementsEligible++
	if requiresCompletion {
		evidence.RequiredElementsEligible++
	}
	if outcome != NodeConclusionPassed && outcome != NodeConclusionFailed && outcome != NodeConclusionNeutral {
		return
	}
	evidence.Elements = append(evidence.Elements, outcome)
	if requiresCompletion {
		evidence.RequiredElements = append(evidence.RequiredElements, outcome)
	}
}

// ValidNodeConclusionComment validates comment rune length and NUL absence.
func ValidNodeConclusionComment(comment string) bool {
	return !strings.ContainsRune(comment, 0) && utf8.RuneCountInString(comment) <= MaxNodeConclusionComment
}

// EvaluateProjectNodeConclusion applies ordered conclusion rules to personal votes and element evidence.
func EvaluateProjectNodeConclusion(conclusion configmodel.ProjectNodeConclusion, personal []string, evidence RecordNodeConclusionEvidence) string {
	for _, rule := range conclusion.Rules {
		results, eligible := personal, len(personal)
		if rule.Source == NodeConclusionRuleSourceElements {
			results, eligible = evidence.Elements, evidence.ElementsEligible
			if rule.RequiredElementsOnly {
				results, eligible = evidence.RequiredElements, evidence.RequiredElementsEligible
			}
		}
		if len(results) == 0 || (rule.Quorum != nil && len(results) < *rule.Quorum) {
			continue
		}
		matched := 0
		for _, id := range results {
			if slices.Contains(rule.WhenOptionIDs, id) {
				matched++
			}
		}
		if rule.Matches(matched, len(results), eligible) {
			return rule.OptionID
		}
	}
	return conclusion.FallbackOptionID
}

// CheckPersonalNodeConclusion validates a personal conclusion choice and comment.
func CheckPersonalNodeConclusion(conclusion configmodel.ProjectNodeConclusion, optionID, comment string) error {
	if _, ok := conclusion.Option(optionID); !ok {
		return errs.Invalid("node_conclusion_required", "请选择本节点的个人完成结论")
	}
	switch {
	case !ValidNodeConclusionComment(comment):
		return errs.Invalid("invalid_node_conclusion_comment", "完成意见最多 1000 字")
	case conclusion.Comment == NodeConclusionCommentNone && comment != "":
		return errs.Invalid("invalid_node_conclusion_comment", "本节点不填写完成意见")
	case conclusion.Comment == NodeConclusionCommentRequired && comment == "":
		return errs.Invalid("node_conclusion_comment_required", "请填写完成意见")
	}
	return nil
}

func recordNodePersonalConclusions(attempt configmodel.RecordNodeAttempt, eligible map[string]bool, memberID, optionID string) []string {
	personal := make([]string, 0, len(attempt.Votes)+1)
	for _, vote := range attempt.Votes {
		if vote.RevokedAt == nil && vote.MemberID != memberID && eligible[vote.MemberID] && vote.ConclusionID != "" {
			personal = append(personal, vote.ConclusionID)
		}
	}
	return append(personal, optionID)
}

// DecideRecordNodeConclusion derives the overall conclusion of an attempt whose votes are complete.
func DecideRecordNodeConclusion(node configmodel.ProjectWorkflowNode, attempt configmodel.RecordNodeAttempt, eligible map[string]bool, memberID string,
	input RecordNodeActionInput, overriding bool, now time.Time, evidence RecordNodeConclusionEvidence) (*configmodel.RecordNodeConclusion, error) {
	config := *node.Conclusion
	decided := func(optionID, source string) (*configmodel.RecordNodeConclusion, error) {
		option, ok := config.Option(optionID)
		if !ok {
			return nil, errs.Invalid("node_overall_conclusion_required", "请选择本节点的整体结论")
		}
		return &configmodel.RecordNodeConclusion{OptionID: option.ID, Outcome: option.Outcome, Source: source,
			DecidedAt: now, DecidedByMemberID: memberID}, nil
	}
	if overriding {
		return decided(input.OverallConclusionID, NodeConclusionSourceOverride)
	}
	personal := recordNodePersonalConclusions(attempt, eligible, memberID, input.ConclusionID)
	usesRulesWithSingleOwner := slices.ContainsFunc(config.Rules, func(rule configmodel.ProjectNodeConclusionRule) bool {
		return rule.Source == NodeConclusionRuleSourceElements || rule.Quorum != nil ||
			rule.Comparison == NodeConclusionVeto || rule.Comparison == NodeConclusionUnanimous
	})
	single := node.Completion == "any" || (len(personal) == 1 && !usesRulesWithSingleOwner)
	if single || config.Overall == NodeConclusionOverallRule {
		if input.OverallConclusionID != "" {
			return nil, errs.Invalid("invalid_node_overall_conclusion", "本节点的完成规则会确定整体结论，无需另行选择")
		}
		if single {
			return decided(input.ConclusionID, NodeConclusionSourceSingle)
		}
		return decided(EvaluateProjectNodeConclusion(config, personal, evidence), NodeConclusionSourceRule)
	}
	return decided(input.OverallConclusionID, NodeConclusionSourceIndependent)
}

// CheckRecordNodeConclusion validates the conclusion portion of a node confirmation.
func CheckRecordNodeConclusion(node configmodel.ProjectWorkflowNode, attempt configmodel.RecordNodeAttempt, eligible map[string]bool, memberID string,
	input RecordNodeActionInput, alreadyConfirmed, votesComplete, overriding bool, now time.Time, evidence RecordNodeConclusionEvidence) (*configmodel.RecordNodeConclusion, bool, error) {
	config := node.Conclusion
	if config == nil {
		if input.ConclusionID != "" || input.Comment != "" || input.OverallConclusionID != "" {
			return nil, false, errs.Invalid("invalid_node_conclusion", "本节点未配置完成结论")
		}
		return nil, votesComplete, nil
	}
	if overriding {
		if input.ConclusionID != "" || input.Comment != "" {
			return nil, false, errs.Invalid("invalid_node_conclusion", "代为完成节点时只需选择整体结论")
		}
	} else if err := CheckPersonalNodeConclusion(*config, input.ConclusionID, input.Comment); err != nil {
		return nil, false, err
	}
	if !votesComplete {
		if input.OverallConclusionID != "" {
			return nil, false, errs.Invalid("invalid_node_overall_conclusion", "整体结论在最后一位负责人确认时填写")
		}
		return nil, false, nil
	}
	conclusion, err := DecideRecordNodeConclusion(node, attempt, eligible, memberID, input, overriding, now, evidence)
	if err != nil {
		return nil, false, err
	}
	if overriding || !config.RequirePass || conclusion.Outcome != NodeConclusionFailed {
		return conclusion, true, nil
	}
	conclusion.Blocked = true
	if alreadyConfirmed {
		index := slices.IndexFunc(attempt.Votes, func(vote configmodel.RecordNodeVote) bool { return vote.MemberID == memberID && vote.RevokedAt == nil })
		if index >= 0 && attempt.Votes[index].ConclusionID == input.ConclusionID && attempt.Votes[index].Comment == input.Comment &&
			attempt.Conclusion != nil && attempt.Conclusion.Blocked && attempt.Conclusion.OptionID == conclusion.OptionID {
			return nil, false, errs.Conflict("node_conclusion_unchanged", "整体结论仍未通过，请调整个人结论或退回节点")
		}
	}
	return conclusion, false, nil
}

// ActiveManualRecordNode excludes superseded rounds from member actions.
func ActiveManualRecordNode(attempt configmodel.RecordNodeAttempt, completion string) bool {
	return attempt.State == NodeActive && attempt.InvalidatedAt == nil &&
		!attempt.ArchivedByWorkflowMigration && completion != AutomaticNodeCompletion
}

// RecordNodeConfirmation evaluates whether memberID's vote completes attempt.
func RecordNodeConfirmation(attempt configmodel.RecordNodeAttempt, memberID, completion string, eligible map[string]bool) (alreadyConfirmed, complete bool) {
	confirmed := attempt.ConfirmedMembers()
	alreadyConfirmed = slices.Contains(confirmed, memberID)
	confirmedCount := 0
	for _, id := range confirmed {
		if eligible[id] {
			confirmedCount++
		}
	}
	if !alreadyConfirmed {
		confirmedCount++
	}
	return alreadyConfirmed, completion == "any" || confirmedCount == len(eligible)
}

// RecordNodeNeedsConfirmation allows revising a blocked conclusion after all votes are in.
func RecordNodeNeedsConfirmation(alreadyConfirmed, votesComplete bool) bool {
	return !alreadyConfirmed || votesComplete
}

// RecordNodeWaitsForMember keeps an existing vote when a required role becomes vacant.
func RecordNodeWaitsForMember(attempt configmodel.RecordNodeAttempt, node configmodel.ProjectWorkflowNode, memberID string,
	eligible map[string]bool, roles map[string][]string,
) bool {
	if !eligible[memberID] || !ActiveManualRecordNode(attempt, node.Completion) {
		return false
	}
	confirmed, complete := RecordNodeConfirmation(attempt, memberID, node.Completion, eligible)
	if confirmed && node.Completion == "all" && !RecordNodeAssigneesReady(node, roles, eligible) {
		return false
	}
	return RecordNodeNeedsConfirmation(confirmed, complete)
}

// RecordNodeSubmissionOutcome hides withdrawals and internal failure codes.
func RecordNodeSubmissionOutcome(state, diagnostic string) (public, code string) {
	switch {
	case state == "" || diagnostic == "withdrawn":
		return "", ""
	case state == "applied":
		return "applied", ""
	case state == "pending" && diagnostic == "intent_technical_failure":
		return "pending", ""
	case state == "pending":
		return "pending", diagnostic
	case state == "blocked" || diagnostic == "":
		return "rejected", "node_submission_failed"
	default:
		return "rejected", diagnostic
	}
}

// RecordNodeHandlingState accounts for private countersignatures before they reach the vote ledger.
func RecordNodeHandlingState(attempt configmodel.RecordNodeAttempt, node configmodel.ProjectWorkflowNode, memberID string,
	eligible map[string]bool, roles map[string][]string, frozen bool, intentState, diagnostic string,
) string {
	if !eligible[memberID] || !ActiveManualRecordNode(attempt, node.Completion) {
		return ""
	}
	if frozen {
		return MyWorkFrozen
	}
	if state, code := RecordNodeSubmissionOutcome(intentState, diagnostic); state == "pending" {
		if node.Completion == "all" && code == RecordNodeCountersignaturesCode {
			return MyWorkWaitingForOthers
		}
		return MyWorkPendingExecution
	}
	if !RecordNodeWaitsForMember(attempt, node, memberID, eligible, roles) {
		return MyWorkWaitingForOthers
	}
	return MyWorkWaitingForMe
}

// CheckRecordNodeConfirmation decides whether a vote completes node including conclusion rules.
func CheckRecordNodeConfirmation(attempt configmodel.RecordNodeAttempt, node configmodel.ProjectWorkflowNode, memberID string, eligible map[string]bool,
	input RecordNodeActionInput, overriding bool, now time.Time, evidence RecordNodeConclusionEvidence,
) (alreadyConfirmed, complete bool, conclusion *configmodel.RecordNodeConclusion, err error) {
	votesComplete := true
	if !overriding {
		alreadyConfirmed, votesComplete = RecordNodeConfirmation(attempt, memberID, node.Completion, eligible)
		if !RecordNodeNeedsConfirmation(alreadyConfirmed, votesComplete) {
			return false, false, nil, errs.Conflict("node_already_confirmed", "当前成员已确认本轮节点")
		}
	}
	conclusion, complete, err = CheckRecordNodeConclusion(node, attempt, eligible, memberID, input, alreadyConfirmed, votesComplete, overriding, now, evidence)
	if err != nil {
		return false, false, nil, err
	}
	if !complete && len(input.Values) > 0 {
		if conclusion != nil && conclusion.Blocked {
			return false, false, nil, errs.Invalid("node_values_requires_completion", "整体结论未通过，节点不会完成，请勿提交完成表单")
		}
		return false, false, nil, errs.Invalid("node_values_requires_completion", "只可在完成节点的最后一次确认中提交表单")
	}
	return alreadyConfirmed, complete, conclusion, nil
}

// NormalizeRecordNodeAction trims free-text fields on input.
func NormalizeRecordNodeAction(input RecordNodeActionInput) RecordNodeActionInput {
	input.Reason = strings.TrimSpace(input.Reason)
	input.Comment = strings.TrimSpace(input.Comment)
	return input
}

func nodeConfigText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= max &&
		!strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' })
}

// ValidateRecordNodeAction validates revision, attempt, and body fields of input.
func ValidateRecordNodeAction(input RecordNodeActionInput) error {
	if !input.Revision.Valid() {
		return errs.Invalid("invalid_node_action", "提交有效的节点修订号和处理轮次")
	}
	return ValidateRecordNodeActionBody(input)
}

// ValidateRecordNodeActionBody validates attempt and action-specific fields of input.
func ValidateRecordNodeActionBody(input RecordNodeActionInput) error {
	if input.Attempt < 1 {
		return errs.Invalid("invalid_node_action", "提交有效的节点处理轮次")
	}
	switch input.Action {
	case "confirm":
		if input.TargetNodeID != "" || input.Reason != "" {
			return errs.Invalid("invalid_node_action", "确认节点时无需填写退回目标或原因")
		}
	case "return":
		if !fieldConfigIdentifier.MatchString(input.TargetNodeID) || !nodeConfigText(input.Reason, 1000) || input.Values != nil ||
			input.ConclusionID != "" || input.Comment != "" || input.OverallConclusionID != "" {
			return errs.Invalid("invalid_node_return", "退回时须选择上游节点、填写最多 1000 字的原因，并省略节点表单和完成结论")
		}
	case RecordNodeOverrideAction:
		if input.TargetNodeID != "" || !nodeConfigText(input.Reason, 1000) {
			return errs.Invalid("invalid_node_confirmation_override", "代为完成节点时须填写 1 至 1000 字的原因，并省略退回目标")
		}
	default:
		return errs.Invalid("invalid_node_action", "请选择确认、退回或代为完成操作")
	}
	return nil
}

// CanBusinessLineDelegateNodeAction reports whether role may delegate an action on node.
func CanBusinessLineDelegateNodeAction(role string, node configmodel.ProjectWorkflowNode) bool {
	return role == BusinessLineNodeSuperAdmin || (role == BusinessLineNodeAdmin && !node.Restricted)
}

// RecordNodeOwnerRequired returns the 403 domain error for acting on an unowned node.
func RecordNodeOwnerRequired(node configmodel.ProjectWorkflowNode) error {
	if EffectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleLinked {
		return errs.Forbidden("node_role_required", "当前成员须分配到此节点的负责人角色")
	}
	return errs.Forbidden("node_assignee_required", "当前成员须分配为此节点的负责人")
}

// RecordNodeOwnerUnassigned returns the 409 domain error for an unassigned countersign node.
func RecordNodeOwnerUnassigned(node configmodel.ProjectWorkflowNode) error {
	if EffectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleLinked {
		return errs.Conflict("node_role_unassigned", "会签节点的每个负责人角色须至少分配一名具有项目写权限的成员")
	}
	return errs.Conflict("node_assignee_unassigned", "请先为会签节点分配至少一名有效负责人")
}

// RecordNodeRoleUnassigned returns the 409 domain error for an unassigned role-linked countersign node.
func RecordNodeRoleUnassigned() error {
	return errs.Conflict("node_role_unassigned", "会签节点的每个负责人角色须至少分配一名具有项目写权限的成员")
}

// RecordNodeWorkTimeRequired returns the 409 domain error when actual work time is required before completion.
func RecordNodeWorkTimeRequired() error {
	return errs.Conflict(RecordNodeWorkTimeRequiredCode, "完成此节点前须先登记本轮实际工时")
}

// NormalizeRecordNodeRevisionIDs returns a sorted, deduplicated clone of ids.
func NormalizeRecordNodeRevisionIDs(ids []string) []string {
	normalized := slices.Clone(ids)
	slices.Sort(normalized)
	return slices.Compact(normalized)
}
