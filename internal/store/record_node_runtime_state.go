package store

import (
	"encoding/json"
	"iter"
	"slices"
	"time"
)

type RecordNodeActionInput struct {
	Revision     RecordNodeRevision         `json:"revision"`
	Attempt      int                        `json:"attempt"`
	Action       string                     `json:"action"`
	TargetNodeID string                     `json:"targetNodeId,omitempty"`
	Reason       string                     `json:"reason,omitempty"`
	Values       map[string]json.RawMessage `json:"values,omitempty"`
	// ConclusionID and Comment are the confirming owner's personal conclusion on a review node.
	ConclusionID string `json:"conclusionId,omitempty"`
	Comment      string `json:"comment,omitempty"`
	// OverallConclusionID is chosen by the vote that completes an independent review, or by an override.
	OverallConclusionID string `json:"overallConclusionId,omitempty"`
}

type RecordNodeFlow struct {
	SubmissionProfile string                           `json:"submissionProfile,omitempty"`
	RecordID          string                           `json:"recordId"`
	Revision          int64                            `json:"-"`
	WorkflowID        string                           `json:"workflowId"`
	Status            string                           `json:"status"`
	State             string                           `json:"state"`
	NodeFlow          ProjectNodeFlow                  `json:"nodeFlow"`
	Forms             map[string]*RecordTransitionForm `json:"forms"`
	Nodes             []RecordNode                     `json:"nodes"`
	Attempts          []RecordNodeAttempt              `json:"attempts"`
	HasOlderAttempts  bool                             `json:"hasOlderAttempts"`
}

type RecordNode struct {
	CanSubmit                 bool                          `json:"canSubmit,omitempty"`
	CanSubmitOverride         bool                          `json:"canSubmitOverride,omitempty"`
	SubmissionRevision        RecordNodeRevision            `json:"submissionRevision,omitempty"`
	SubmitFieldIDs            []string                      `json:"submitFieldIds,omitempty"`
	TrimReviewElementRevision RecordNodeRevision            `json:"trimReviewElementRevision,omitempty"`
	AddReviewElementRevision  RecordNodeRevision            `json:"addReviewElementRevision,omitempty"`
	RaiseReviewIssueRevision  RecordNodeRevision            `json:"raiseReviewIssueRevision,omitempty"`
	ActionRevision            RecordNodeRevision            `json:"-"`
	AssigneeRevision          RecordNodeRevision            `json:"assigneeRevision,omitempty"`
	LinkedRoleRevisions       map[string]RecordNodeRevision `json:"linkedRoleRevisions,omitempty"`
	NodeID                    string                        `json:"nodeId"`
	Milestone                 bool                          `json:"milestone,omitempty"`
	Attempt                   int                           `json:"attempt"`
	State                     string                        `json:"state"`
	AssigneeMode              string                        `json:"assigneeMode,omitempty"`
	AssigneeIDs               []string                      `json:"assigneeIds,omitempty"`
	AssignableMemberIDs       []string                      `json:"assignableMemberIds,omitempty"`
	EditableAssigneeRoleIDs   []string                      `json:"editableAssigneeRoleIds,omitempty"`
	CanEditAssignees          bool                          `json:"canEditAssignees,omitempty"`
	CanReadPersonalPlan       bool                          `json:"canReadPersonalPlan,omitempty"`
	CanReadNodeTasks          bool                          `json:"canReadNodeTasks,omitempty"`
	FinishedLate              bool                          `json:"finishedLate,omitempty"`
	ConfirmedMemberIDs        []string                      `json:"confirmedMemberIds"`
	CanConfirm                bool                          `json:"-"`
	ConfirmationCompletes     bool                          `json:"-"`
	CanOverrideConfirmation   bool                          `json:"-"`
	OverrideWritableFieldIDs  []string                      `json:"-"`
	ReturnTargetNodeIDs       []string                      `json:"returnTargetNodeIds,omitempty"`
	WritableFieldIDs          []string                      `json:"-"`
	BlockingReason            string                        `json:"blockingReason,omitempty"`
	// Conclusion is the overall conclusion of the current attempt, including one that keeps it open.
	Conclusion                *RecordNodeConclusion `json:"conclusion,omitempty"`
	ConclusionRequired        bool                  `json:"conclusionRequired,omitempty"`
	CompletingConclusionIDs   []string              `json:"-"`
	OverallConclusionRequired bool                  `json:"-"`
}

type RecordNodeAttempt struct {
	NodeID                      string                     `json:"nodeId"`
	Attempt                     int                        `json:"attempt"`
	State                       string                     `json:"state"`
	Votes                       []RecordNodeVote           `json:"votes"`
	SelectedSuccessorIDs        []string                   `json:"selectedSuccessorIds"`
	OpenedAt                    time.Time                  `json:"openedAt"`
	ClosedAt                    *time.Time                 `json:"closedAt,omitempty"`
	InvalidatedAt               *time.Time                 `json:"invalidatedAt,omitempty"`
	ReturningMemberID           string                     `json:"returningMemberId,omitempty"`
	ReturnTargetNodeID          string                     `json:"returnTargetNodeId,omitempty"`
	ReturnReason                string                     `json:"returnReason,omitempty"`
	ArchivedByWorkflowMigration bool                       `json:"archivedByWorkflowMigration,omitempty"`
	MigratedFrom                *RecordNodeMigrationOrigin `json:"migratedFrom,omitempty"`
	MigrationDisposition        string                     `json:"migrationDisposition,omitempty"`
	Conclusion                  *RecordNodeConclusion      `json:"conclusion,omitempty"`
	automationCause             automationCause
}

type RecordNodeMigrationOrigin struct {
	NodeID  string `json:"nodeId"`
	Attempt int    `json:"attempt"`
}

type RecordNodeVote struct {
	MemberID    string     `json:"memberId"`
	ConfirmedAt time.Time  `json:"confirmedAt"`
	RevokedAt   *time.Time `json:"revokedAt,omitempty"`
	// ConclusionID and Comment hold the owner's personal conclusion on a review node.
	ConclusionID string `json:"conclusionId,omitempty"`
	Comment      string `json:"comment,omitempty"`
}

type recordNodeState struct {
	Attempts []RecordNodeAttempt `json:"attempts"`
}

const (
	nodeInactive          = "inactive"
	nodeWaiting           = "waiting"
	nodeActive            = "active"
	nodeCompleted         = "completed"
	nodeSkipped           = "skipped"
	recordNodeAttemptPage = 100
)

func newRecordNodeState(flow ProjectNodeFlow) recordNodeState {
	var state recordNodeState
	state.openAttempt(flow.StartNodeID, nodeActive, nodeActionTime())
	return state
}

func nodeActionTime() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

func (state *recordNodeState) openAttempt(nodeID, status string, now time.Time) int {
	attempt := RecordNodeAttempt{
		NodeID: nodeID, Attempt: state.nextAttempt(nodeID), State: status, OpenedAt: now,
		Votes: []RecordNodeVote{}, SelectedSuccessorIDs: []string{},
	}
	if status == nodeSkipped {
		attempt.ClosedAt = &now
	}
	state.Attempts = append(state.Attempts, attempt)
	return len(state.Attempts) - 1
}

func (state recordNodeState) nextAttempt(nodeID string) int {
	for i := len(state.Attempts) - 1; i >= 0; i-- {
		if state.Attempts[i].NodeID == nodeID {
			return state.Attempts[i].Attempt + 1
		}
	}
	return 1
}

// Index attempts instead of keeping pointers because opening a node can grow the ledger.
func (state recordNodeState) currentAttempts() map[string]int {
	current := make(map[string]int)
	for i, attempt := range state.Attempts {
		if attempt.InvalidatedAt == nil {
			current[attempt.NodeID] = i
		}
	}
	return current
}

func (attempt RecordNodeAttempt) confirmedMembers() []string {
	confirmed := make([]string, 0, len(attempt.Votes))
	for _, vote := range attempt.Votes {
		if vote.RevokedAt == nil {
			confirmed = append(confirmed, vote.MemberID)
		}
	}
	return confirmed
}

// confirm records the vote and its personal conclusion. A decided overall conclusion is kept even
// when it leaves the attempt open, so a failed review stays visible until it is revised or returned.
func (attempt *RecordNodeAttempt) confirm(memberID string, alreadyConfirmed, complete bool, input RecordNodeActionInput,
	conclusion *RecordNodeConclusion, edges []ProjectNodeEdge, values map[string]json.RawMessage, now time.Time) {
	if !alreadyConfirmed {
		attempt.Votes = append(attempt.Votes, RecordNodeVote{MemberID: memberID, ConfirmedAt: now})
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
		attempt.finish(edges, values, now)
	}
}

func (attempt *RecordNodeAttempt) finish(edges []ProjectNodeEdge, values map[string]json.RawMessage, now time.Time) {
	attempt.State = nodeCompleted
	attempt.ClosedAt = &now
	attempt.SelectedSuccessorIDs = selectRecordNodeSuccessors(edges, values, attempt.Conclusion)
}

func invalidateRecordNodeAttemptVotes(attempt *RecordNodeAttempt, memberID string) bool {
	if attempt.State != nodeActive || attempt.InvalidatedAt != nil {
		return false
	}
	for i := range attempt.Votes {
		vote := &attempt.Votes[i]
		if vote.MemberID == memberID && vote.RevokedAt == nil {
			now := nodeActionTime()
			vote.RevokedAt = &now
			// A blocked overall conclusion counted this vote; it is decided again once votes are complete.
			attempt.Conclusion = nil
			return true
		}
	}
	return false
}

type recordNodeGraph struct {
	incoming   map[string][]string
	outgoing   map[string][]ProjectNodeEdge
	ordered    []string
	restricted map[string]bool
}

func compileRecordNodeGraph(flow ProjectNodeFlow) recordNodeGraph {
	graph := recordNodeGraph{
		incoming: make(map[string][]string, len(flow.Nodes)),
		outgoing: make(map[string][]ProjectNodeEdge, len(flow.Nodes)),
		ordered:  make([]string, 0, len(flow.Nodes)),
	}
	for _, node := range flow.Nodes {
		if node.Restricted {
			if graph.restricted == nil {
				graph.restricted = make(map[string]bool)
			}
			graph.restricted[node.ID] = true
		}
	}
	remaining := make(map[string]int, len(flow.Nodes))
	for _, edge := range flow.Edges {
		graph.incoming[edge.To] = append(graph.incoming[edge.To], edge.From)
		graph.outgoing[edge.From] = append(graph.outgoing[edge.From], edge)
		remaining[edge.To]++
	}
	graph.ordered = append(graph.ordered, flow.StartNodeID)
	for i := 0; i < len(graph.ordered); i++ {
		for _, edge := range graph.outgoing[graph.ordered[i]] {
			remaining[edge.To]--
			if remaining[edge.To] == 0 {
				graph.ordered = append(graph.ordered, edge.To)
			}
		}
	}
	return graph
}

func nodeConditionMatches(condition ProjectNodeCondition, values map[string]json.RawMessage) bool {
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

func selectRecordNodeSuccessors(edges []ProjectNodeEdge, values map[string]json.RawMessage, conclusion *RecordNodeConclusion) []string {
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
		case nodeConditionMatches(*edge.Condition, values):
			matched = true
			selected = append(selected, edge.To)
		}
	}
	if !matched && fallback != "" {
		selected = append(selected, fallback)
	}
	return selected
}

// A join waits for every incoming source to resolve, including sources skipped by a branch.
func (graph recordNodeGraph) nextState(state recordNodeState, current map[string]int, nodeID string) string {
	if _, exists := current[nodeID]; exists {
		return nodeInactive
	}
	parents := graph.incoming[nodeID]
	selected := len(parents) == 0
	for _, parent := range parents {
		index, exists := current[parent]
		if !exists || state.Attempts[index].State == nodeActive {
			return nodeInactive
		}
		selected = selected || slices.Contains(state.Attempts[index].SelectedSuccessorIDs, nodeID)
	}
	if selected {
		return nodeActive
	}
	return nodeSkipped
}

func (graph recordNodeGraph) advanceWithStartGate(state *recordNodeState, current map[string]int, now time.Time, blocked map[string]bool) {
	for _, nodeID := range graph.ordered {
		status := graph.nextState(*state, current, nodeID)
		if status == nodeSkipped || (status == nodeActive && !blocked[nodeID]) {
			current[nodeID] = state.openAttempt(nodeID, status, now)
		}
	}
}

// A selected, ready node left without a current attempt is waiting at its start gate.
func recordNodeWaitingForStart(flow recordFlowSnapshot, state recordNodeState, current map[string]int) map[string]bool {
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	var waiting map[string]bool
	for _, nodeID := range graph.ordered {
		if graph.nextState(state, current, nodeID) == nodeActive {
			if waiting == nil {
				waiting = make(map[string]bool)
			}
			waiting[nodeID] = true
		}
	}
	return waiting
}

// Only selected edges from retained completed attempts make a valid return path.
func (state recordNodeState) canReturn(current map[string]int, from, target string) bool {
	visited := make(map[string]bool)
	queue := []string{target}
	for i := 0; i < len(queue); i++ {
		nodeID := queue[i]
		if nodeID == from {
			return true
		}
		index, exists := current[nodeID]
		if visited[nodeID] || !exists || state.Attempts[index].State != nodeCompleted {
			continue
		}
		visited[nodeID] = true
		queue = append(queue, state.Attempts[index].SelectedSuccessorIDs...)
	}
	return false
}

func (graph recordNodeGraph) markReturn(state *recordNodeState, current map[string]int, index int, node ProjectWorkflowNode, memberID string, input RecordNodeActionInput) error {
	if !slices.Contains(node.ReturnToNodeIDs, input.TargetNodeID) || !state.canReturn(current, node.ID, input.TargetNodeID) {
		return conflict("invalid_node_return", "只能退回到当前路径中已完成且允许退回的上游节点")
	}
	attempt := &state.Attempts[index]
	attempt.ReturningMemberID = memberID
	attempt.ReturnTargetNodeID = input.TargetNodeID
	attempt.ReturnReason = input.Reason
	return nil
}

func (graph recordNodeGraph) invalidateReturnPath(state *recordNodeState, current map[string]int, target string, now time.Time) {
	for nodeID := range graph.returnPath(target) {
		if index, exists := current[nodeID]; exists {
			state.Attempts[index].InvalidatedAt = &now
			delete(current, nodeID)
		}
	}
}

func (graph recordNodeGraph) returnPath(target string) iter.Seq[string] {
	return func(yield func(string) bool) {
		descendants := map[string]bool{target: true}
		for _, nodeID := range graph.ordered {
			if !descendants[nodeID] {
				continue
			}
			if !yield(nodeID) {
				return
			}
			for _, edge := range graph.outgoing[nodeID] {
				descendants[edge.To] = true
			}
		}
	}
}

func (graph recordNodeGraph) delegatedReturnAllowed(state recordNodeState, current map[string]int, target, role string) bool {
	if role != businessLineNodeAdmin || len(graph.restricted) == 0 {
		return true
	}
	if graph.restricted[target] {
		return false
	}
	for nodeID := range graph.returnPath(target) {
		if index, exists := current[nodeID]; exists && graph.restricted[nodeID] {
			status := state.Attempts[index].State
			if status == nodeActive || status == nodeCompleted {
				return false
			}
		}
	}
	return true
}

func (state recordNodeState) status(flow recordFlowSnapshot, current map[string]int) string {
	startIndex, started := current[flow.NodeFlow.StartNodeID]
	if !started || state.Attempts[startIndex].State == nodeActive {
		return flow.InitialStatusID
	}
	for _, node := range flow.NodeFlow.Nodes {
		if index, exists := current[node.ID]; !exists || state.Attempts[index].State == nodeActive {
			return flow.NodeFlow.InProgressStatusID
		}
	}
	return flow.NodeFlow.CompletedStatusID
}

func projectRecordNodeFlow(record Record, flow recordFlowSnapshot, state recordNodeState) RecordNodeFlow {
	current := state.currentAttempts()
	waiting := recordNodeWaitingForStart(flow, state, current)
	nodes := make([]RecordNode, 0, len(flow.NodeFlow.Nodes))
	for _, definition := range flow.NodeFlow.Nodes {
		node := RecordNode{NodeID: definition.ID, Milestone: definition.Milestone, State: nodeInactive, ConfirmedMemberIDs: []string{}}
		if index, exists := current[node.NodeID]; exists {
			attempt := state.Attempts[index]
			node.Attempt = attempt.Attempt
			node.State = attempt.State
			node.ConfirmedMemberIDs = attempt.confirmedMembers()
			node.Conclusion = attempt.Conclusion
		} else if waiting[node.NodeID] {
			node.State = nodeWaiting
			node.BlockingReason = "前置活动完成后将自动开始"
		}
		nodes = append(nodes, node)
	}
	start := max(0, len(state.Attempts)-recordNodeAttemptPage)
	forms := make(map[string]*RecordTransitionForm)
	for _, node := range flow.NodeFlow.Nodes {
		if form := flow.Forms[node.FormID]; form != nil {
			forms[node.FormID] = form
		}
	}
	status := nodeActive
	if record.Status == flow.NodeFlow.CompletedStatusID {
		status = nodeCompleted
	}
	return RecordNodeFlow{
		RecordID: record.ID, Revision: record.Revision, WorkflowID: record.WorkflowID,
		Status: record.Status, State: status,
		NodeFlow: *flow.NodeFlow, Forms: forms, Nodes: nodes, Attempts: sliceOrEmpty(state.Attempts[start:]), HasOlderAttempts: start > 0,
	}
}
