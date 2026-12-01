package store

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"
)

// The inbox advertises a submit path only if known record-level completion
// gates leave a possible submission. The native command still checks input
// and outcome-dependent gates before applying the action.
func filterNotificationNodeCompletionActions(ctx context.Context, access recordAccess, record Record,
	flow recordFlowSnapshot, state recordNodeState, view *RecordNodeFlow,
) error {
	current := state.currentAttempts()
	for i := range view.Nodes {
		node := &view.Nodes[i]
		if !node.ConfirmationCompletes && !node.CanOverrideConfirmation {
			continue
		}
		definition := flow.NodeFlow.Nodes[i]
		blocked, err := notificationNodeCompletionBlocked(ctx, access, record, flow, state, current, definition)
		if err != nil {
			return err
		}
		if !blocked {
			continue
		}
		node.CanOverrideConfirmation = false
		if node.CanConfirm && node.ConfirmationCompletes {
			eligible := make(map[string]bool, len(node.AssigneeIDs))
			for _, memberID := range node.AssigneeIDs {
				eligible[memberID] = true
			}
			attempt := state.Attempts[current[node.NodeID]]
			memberID := access.actor.MemberID
			already, _ := recordNodeConfirmation(attempt, memberID, definition.Completion, eligible)
			evidence, err := access.loadRecordNodeConclusionEvidence(ctx, record.ID, definition)
			if err != nil {
				return err
			}
			node.CanConfirm = recordNodeCanConfirmWithoutClosing(definition, attempt, eligible,
				memberID, already, node.OverallConclusionRequired, evidence)
		}
		node.ConfirmationCompletes = false
		node.CompletingConclusionIDs = nil
		node.WritableFieldIDs, node.OverrideWritableFieldIDs = nil, nil
	}
	return nil
}

func notificationNodeCompletionBlocked(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot,
	state recordNodeState, current map[string]int, node ProjectWorkflowNode,
) (bool, error) {
	form := flow.Forms[node.FormID]
	if !access.admin && form != nil {
		for _, field := range form.Fields {
			if !field.Required {
				continue
			}
			value := record.Values[field.ID]
			if field.Kind == compoundFieldKind && len(value) > 0 {
				currentField, err := recordFieldKind(ctx, access.tx, access.actor.TenantID, access.projectID, record.TypeID, field.ID)
				if err != nil && automationDomainCode(err) != "unknown_field" {
					return false, err
				}
				value = projectPinnedCompoundValue(field, currentField, value)
			}
			if recordFormHasRequiredValue(field, value) {
				continue
			}
			err := access.checkPinnedFieldWrites(ctx, record, form, map[string]json.RawMessage{field.ID: nil})
			if err != nil {
				if automationDomainCode(err) == "field_write_forbidden" {
					return true, nil
				}
				return false, err
			}
		}
	}
	finished, completed, next := notificationNodeCompletesRecord(record, flow, state, current, node, form)
	if !finished {
		return false, nil
	}
	prospective := record
	prospective.Status = flow.NodeFlow.CompletedStatusID
	_, err := checkRecordNodeMutationFinish(ctx, access, record, recordNodeMutation{record: prospective}, true)
	if err == nil {
		err = access.checkRecordNodeActivityFinishCandidate(ctx, record.ID, completed, next)
	}
	switch automationDomainCode(err) {
	case "task_predecessors_incomplete_for_finish", "plan_deliverable_incomplete",
		planDeliverableConclusionUnmetCode, "plan_activity_predecessors_incomplete_for_finish":
		return true, nil
	default:
		return false, err
	}
}

func notificationNodeCompletesRecord(record Record, flow recordFlowSnapshot, state recordNodeState, current map[string]int,
	node ProjectWorkflowNode, form *RecordTransitionForm,
) (bool, recordNodeState, map[string]int) {
	for id, index := range current {
		if id != node.ID && state.Attempts[index].State == nodeActive {
			return false, recordNodeState{}, nil
		}
	}
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	edges := graph.outgoing[node.ID]
	for _, edge := range edges {
		if _, exists := current[edge.To]; exists {
			continue
		}
		if len(edge.ConclusionIDs) != 0 || edge.Condition != nil && form != nil &&
			slices.ContainsFunc(form.Fields, func(field Field) bool { return field.ID == edge.Condition.FieldID }) {
			// A different legal form value or conclusion might select another
			// route and keep the record open. Leave these decisions to submit.
			return false, recordNodeState{}, nil
		}
	}
	completed := recordNodeState{Attempts: slices.Clone(state.Attempts)}
	next := maps.Clone(current)
	now := time.Time{}
	attempt := &completed.Attempts[next[node.ID]]
	attempt.Conclusion = nil
	attempt.finish(edges, record.Values, now)
	// An enabled successor stays active or waits at its start gate. Neither can
	// finish the record. Skipped successors are independent of start gates.
	graph.advanceWithStartGate(&completed, next, now, nil)
	prospective := record
	prospective.Status = completed.status(flow, next)
	return enteredRecordDone(record, prospective), completed, next
}
