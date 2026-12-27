package workitem

import (
	"context"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// recordNodeTargets checks the confirmation and every possible return of each
// active node without changing the work item.
func (s *Service) recordNodeTargets(ctx context.Context, access recordAccess, configRevision int64, record workitembiz.Record) ([]workitembiz.RecordNodeTarget, error) {
	if err := access.requireNodeSubmissionProfile(ctx, record.TypeID); err != nil {
		return nil, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID)
	if err != nil {
		return nil, err
	}
	names := make(map[string]workitembiz.RecordNodeReference, len(flow.NodeFlow.Nodes))
	for _, node := range flow.NodeFlow.Nodes {
		names[node.ID] = workitembiz.RecordNodeReference{ID: node.ID, Name: node.Name}
	}
	var targets []workitembiz.RecordNodeTarget
	var requests []recordNodeRevisionRequest
	current := state.CurrentAttempts()
	for _, node := range flow.NodeFlow.Nodes {
		index, exists := current[node.ID]
		if !exists || state.Attempts[index].State != nodeActive {
			continue
		}
		attempt := state.Attempts[index].Attempt
		actions := []workitembiz.RecordNodeActionInput{{Action: "confirm", Attempt: attempt}}
		if node.Completion != automaticNodeCompletion {
			for _, target := range node.ReturnToNodeIDs {
				if state.CanReturn(current, node.ID, target) {
					actions = append(actions, workitembiz.RecordNodeActionInput{Action: "return", Attempt: attempt, TargetNodeID: target})
				}
			}
			request, err := access.nodeSubmissionRevisionRequest(ctx, record, node, attempt, flow)
			if err != nil {
				return nil, err
			}
			requests = append(requests, request)
		}
		for _, input := range actions {
			target := workitembiz.RecordNodeTarget{Node: names[node.ID], Attempt: attempt, Action: input.Action}
			if input.Action == "confirm" && node.Completion != automaticNodeCompletion {
				target.CompletionTips = node.CompletionTips
			}
			if input.TargetNodeID != "" {
				returnTo := names[input.TargetNodeID]
				target.ReturnTo = &returnTo
			}
			outcome := expectedNodeOutcome(flow, state, node.ID, input, record)
			prepared, err := s.checkRecordNodeTarget(ctx, access, configRevision, record.ID, node, flow, input, &target)
			target.Code, target.Message, err = rejectionReason(err)
			if err != nil {
				return nil, err
			}
			switch {
			case target.Code == "transition_required_field":
				target.RequiresForm = true
				visibleForm, err := access.visibleTransitionForm(ctx, configRevision, record, flow.Forms[node.FormID])
				if err != nil {
					return nil, err
				}
				target.Code, target.Message, err = rejectionReason(access.checkMissingFormFields(ctx, record, visibleForm))
				if err != nil {
					return nil, err
				}
			case pendingNodeIntentCodes[target.Code]:
				target.Waits = true
			}
			target.Allowed = target.Code == "" || target.Waits
			if prepared != nil {
				outcome = nodeOutcome{state: prepared.state, current: prepared.current, openedFrom: prepared.mutation.openedFrom}
			}
			if target.Allowed && !target.RequiresConclusion {
				target.Status = outcome.state.Status(flow, outcome.current)
				for _, opened := range outcome.state.Attempts[outcome.openedFrom:] {
					if opened.State == nodeActive {
						target.Opens = append(target.Opens, names[opened.NodeID])
					}
				}
			}
			targets = append(targets, target)
		}
	}
	revisions, err := access.loadRecordNodeRevisions(ctx, record, requests)
	if err != nil {
		return nil, err
	}
	for i := range targets {
		if target := &targets[i]; target.Allowed {
			target.Revision = revisions[recordNodeRevisionKey{NodeID: target.Node.ID, Attempt: target.Attempt, Purpose: recordNodeSubmitRevision}]
		}
	}
	return targets, nil
}

// checkRecordNodeTarget returns the prepared action, or none when its result
// is not known yet.
func (s *Service) checkRecordNodeTarget(ctx context.Context, access recordAccess, configRevision int64, recordID string,
	node configmodel.ProjectWorkflowNode, flow recordFlowSnapshot, input workitembiz.RecordNodeActionInput, target *workitembiz.RecordNodeTarget,
) (*preparedRecordNodeAction, error) {
	admission, err := access.loadRecordNodeActionAdmission(ctx, recordID, node.ID, input, false)
	if err != nil {
		return nil, err
	}
	if input.Action == "return" {
		if err := admission.validateReturn(input.TargetNodeID); err != nil {
			return nil, err
		}
	} else {
		target.HasForm = flow.Forms[node.FormID] != nil
		if node.Conclusion != nil {
			target.RequiresConclusion = true
			visibleForm, err := access.visibleTransitionForm(ctx, configRevision, admission.record, flow.Forms[node.FormID])
			if err != nil {
				return nil, err
			}
			target.RequiresForm = target.HasForm && len(missingFormFields(admission.record, visibleForm)) > 0
			return nil, s.checkRecordNodeConclusionStart(ctx, access, configRevision, admission)
		}
	}
	prepared, err := s.prepareAdmittedRecordNodeAction(ctx, access, configRevision, admission)
	if err != nil {
		return nil, err
	}
	if prepared.confirming && prepared.mutation.completionData == nil {
		return nil, countersignaturesMissing()
	}
	return prepared, s.previewPreparedRecordNodeAction(ctx, access, prepared, make(map[string]string))
}

// checkRecordNodeConclusionStart checks what does not depend on the conclusion.
// A conclusion that blocks the node needs neither its form nor its other
// completion requirements, so those are not reasons to refuse or to wait. They
// are when every conclusion completes the node.
func (s *Service) checkRecordNodeConclusionStart(ctx context.Context, access recordAccess, configRevision int64, admission *recordNodeActionAdmission) error {
	node := admission.node
	if node.Completion == "all" && !admission.allRolesAssigned {
		return workitemmodel.RecordNodeOwnerUnassigned(node)
	}
	if err := s.validateRecordNodeCompletionStart(ctx, access, admission.record); err != nil {
		return err
	}
	confirmed, complete := workitemmodel.RecordNodeConfirmation(admission.state.Attempts[admission.index],
		access.actor.MemberID(), node.Completion, admission.eligible)
	switch {
	case !workitemmodel.RecordNodeNeedsConfirmation(confirmed, complete):
		return conflict("node_already_confirmed", "当前成员已确认本轮节点")
	case complete && node.Conclusion.RequirePass:
		return nil
	case complete:
		return s.checkRecordNodeCompletion(ctx, access, configRevision, admission)
	default:
		return countersignaturesMissing()
	}
}

// checkRecordNodeCompletion checks what the last confirmation needs besides
// its conclusion.
func (s *Service) checkRecordNodeCompletion(ctx context.Context, access recordAccess, configRevision int64, admission *recordNodeActionAdmission) error {
	record, node := admission.record, admission.node
	if check := s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessors; check != nil {
		if _, err := check(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID, node.ID, false, true, false); err != nil {
			return err
		}
	}
	if form := admission.flow.Forms[node.FormID]; form != nil {
		visibleForm, err := access.visibleTransitionForm(ctx, configRevision, record, form)
		if err != nil {
			return err
		}
		if err := access.checkMissingFormFields(ctx, record, visibleForm); err != nil {
			return err
		}
	}
	return s.requireRecordNodeCompletionRequirements(ctx, access, record, node, admission.state.Attempts[admission.index].Attempt)
}

type nodeOutcome struct {
	state      recordNodeState
	current    map[string]int
	openedFrom int
}

// expectedNodeOutcome applies an action to the workflow alone. It answers what
// comes next while required values or other conditions are still missing.
func expectedNodeOutcome(flow recordFlowSnapshot, before recordNodeState, nodeID string, input workitembiz.RecordNodeActionInput, record workitembiz.Record) nodeOutcome {
	outcome := nodeOutcome{state: recordNodeState{Attempts: slices.Clone(before.Attempts)}, openedFrom: len(before.Attempts)}
	outcome.current = before.CurrentAttempts()
	graph, now := compileRecordNodeGraph(*flow.NodeFlow), nodeActionTime()
	if input.Action == "return" {
		graph.InvalidateReturnPath(&outcome.state, outcome.current, input.TargetNodeID, now)
	} else {
		workitemmodel.FinishRecordNodeAttempt(&outcome.state.Attempts[outcome.current[nodeID]], graph.Outgoing[nodeID], record.Values, now)
	}
	graph.AdvanceWithStartGate(&outcome.state, outcome.current, now, nil)
	return outcome
}
