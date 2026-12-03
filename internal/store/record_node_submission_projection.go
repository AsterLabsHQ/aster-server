package store

import (
	"context"
	"slices"
)

// Submission revisions include changes to the actor's own opinion and writable
// fields the actor can read in both the current type and pinned form. They do
// not encode other votes, hidden field clocks, conditional branches or readiness.
func (access recordAccess) nodeSubmissionRevisionRequest(ctx context.Context, record Record, node ProjectWorkflowNode,
	attempt int, flow recordFlowSnapshot,
) (recordNodeRevisionRequest, error) {
	request := recordNodeRevisionRequest{recordNodeRevisionKey: recordNodeRevisionKey{
		NodeID: node.ID, Attempt: attempt, Purpose: recordNodeSubmitRevision,
	}}
	form, err := access.projectFieldForm(ctx, record, flow.Forms[node.FormID])
	if err != nil || form == nil || len(form.Fields) == 0 {
		return request, err
	}
	policies, err := access.fieldPolicies(ctx, record.TypeID)
	if err != nil {
		return request, err
	}
	for _, field := range form.Fields {
		current, exists := policies[field.ID]
		if !exists || field.Kind == formulaFieldKind {
			continue
		}
		allowed, err := access.allowsFieldWrite(ctx, record, current, false)
		if err != nil {
			return request, err
		}
		if !allowed {
			continue
		}
		allowed, err = access.allowsFieldWrite(ctx, record, fieldDefinitionAccess(field), false)
		if err != nil {
			return request, err
		}
		if allowed {
			request.FieldIDs = append(request.FieldIDs, field.ID)
		}
	}
	request.FieldIDs = normalizeRecordNodeRevisionIDs(request.FieldIDs)
	return request, nil
}

func projectRecordNodeSubmissions(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot,
	state recordNodeState, result *RecordNodeFlow,
) error {
	profile, err := access.nodeSubmissionProfile(ctx, record.TypeID)
	if err != nil {
		return err
	}
	result.SubmissionProfile = profile
	if record.ArchivedAt != nil || access.actor.IsApplication() || (!access.admin && !access.projectEditor) || result.State != nodeActive ||
		(profile == nodeSubmissionDirectAdministrator && !access.admin) {
		return nil
	}
	access.writing = false
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	allowed, err := action.allows(ctx, access, record, action.policy.Transition, false)
	if err != nil || !allowed {
		return err
	}
	delegationRole, err := resolveBusinessLineNodeGrant(ctx, access, record)
	if err != nil {
		return err
	}
	current := state.currentAttempts()
	var graph recordNodeGraph
	if delegationRole == businessLineNodeAdmin {
		graph = compileRecordNodeGraph(*flow.NodeFlow)
	}
	var requests []recordNodeRevisionRequest
	for i := range result.Nodes {
		node := &result.Nodes[i]
		if node.State != nodeActive {
			continue
		}
		definition := flow.NodeFlow.Nodes[i]
		assigned := slices.Contains(node.AssigneeIDs, access.actor.MemberID)
		node.CanSubmit, node.CanSubmitOverride = nodeActionAccess(assigned, delegationRole, definition)
		node.ConclusionRequired = node.CanSubmit && definition.Conclusion != nil
		if !node.CanSubmit && !node.CanSubmitOverride {
			continue
		}
		// Return admission depends on the currently visible completed path.
		// Whether a return opens a node is decided only by the native command.
		for _, target := range definition.ReturnToNodeIDs {
			if state.canReturn(current, node.NodeID, target) &&
				(node.CanSubmit || graph.delegatedReturnAllowed(state, current, target, delegationRole)) {
				node.ReturnTargetNodeIDs = append(node.ReturnTargetNodeIDs, target)
			}
		}
		request, err := access.nodeSubmissionRevisionRequest(ctx, record, definition, node.Attempt, flow)
		if err != nil {
			return err
		}
		node.SubmitFieldIDs = request.FieldIDs
		requests = append(requests, request)
	}
	revisions, err := access.loadRecordNodeRevisions(ctx, record, requests)
	if err != nil {
		return err
	}
	for i := range result.Nodes {
		node := &result.Nodes[i]
		node.SubmissionRevision = revisions[recordNodeRevisionKey{NodeID: node.NodeID, Attempt: node.Attempt, Purpose: recordNodeSubmitRevision}]
	}
	return nil
}
