package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

type admittedNodeIntent struct {
	access    recordAccess
	admission *recordNodeActionAdmission
	job       nodeIntentJob
}

type preparedNodeIntent struct {
	access   recordAccess
	action   *preparedRecordNodeAction
	consumed []nodeIntentJob
}

type nodeIntentPeer struct {
	job  nodeIntentJob
	item nodeIntentItem
}

func (access recordAccess) revalidateNodeIntentItem(ctx context.Context, job nodeIntentJob,
	item nodeIntentItem,
) (*recordNodeActionAdmission, error) {
	if item.input.Attempt != item.attempt {
		return nil, errors.New("node intent item does not match its authorized attempt")
	}
	admitted, err := access.admitRecordNodeAction(ctx, item.recordID, item.nodeID, item.input, job.operation == batchNodeIntent)
	if err != nil {
		return nil, err
	}
	fence, err := access.nodeIntentItemFence(ctx, admitted)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(fence[:], item.fence) {
		return nil, conflict("node_intent_authority_changed", "节点提交授权已变化")
	}
	return admitted, nil
}

func prepareNodeIntentItem(ctx context.Context, rootAccess recordAccess, job nodeIntentJob, item nodeIntentItem) (preparedNodeIntent, error) {
	admission, err := rootAccess.revalidateNodeIntentItem(ctx, job, item)
	if err != nil {
		return preparedNodeIntent{}, err
	}
	primary := admittedNodeIntent{access: rootAccess, admission: admission, job: job}
	winner := primary
	var votes []admittedNodeIntent
	if admission.input.Action == "confirm" && admission.node.Completion == "all" {
		votes, err = gatherNodeIntentConsents(ctx, primary, item)
		if err != nil {
			return preparedNodeIntent{}, err
		}
		winner, err = chooseNodeIntentFinalizer(primary, votes)
		if err != nil {
			return preparedNodeIntent{}, err
		}
	}

	attempt := &winner.admission.state.Attempts[winner.admission.index]
	var earlier []recordNodeConsentEvent
	var consumed []nodeIntentJob
	for _, vote := range votes {
		if vote.job.id != job.id {
			consumed = append(consumed, vote.job)
		}
		if vote.job.id == winner.job.id {
			continue
		}
		earlier = append(earlier, materializeNodeIntentConsent(attempt, vote))
	}

	action, err := winner.access.prepareAdmittedRecordNodeAction(ctx, winner.job.projectRevision, winner.admission)
	if err != nil {
		return preparedNodeIntent{}, err
	}
	if action.mutation.data["conclusionBlocked"] == true {
		return preparedNodeIntent{}, conflict("node_intent_waiting_for_conclusion", "节点结论尚未满足")
	}
	if action.confirming && action.mutation.completionData == nil {
		return preparedNodeIntent{}, countersignaturesMissing()
	}
	action.mutation.admittedConsents = earlier
	return preparedNodeIntent{access: winner.access, action: action, consumed: consumed}, nil
}

func countersignaturesMissing() error {
	return conflict("node_intent_waiting_for_countersignatures", "节点会签尚未满足")
}

// Independently accepted, single-item consent is the only supplementary
// command. Another batch cannot participate without its entire group.
func gatherNodeIntentConsents(ctx context.Context, primary admittedNodeIntent, item nodeIntentItem) ([]admittedNodeIntent, error) {
	eligible := slices.Sorted(maps.Keys(primary.admission.eligible))
	candidates, err := queryRows(ctx, primary.access.tx, func(row scanner) (nodeIntentPeer, error) {
		var peer nodeIntentPeer
		var raw []byte
		err := row.Scan(&peer.job.id, &peer.job.memberID, &peer.job.projectRevision, &peer.job.memberFence,
			&peer.item.fence, &raw)
		if err != nil {
			return nodeIntentPeer{}, err
		}
		peer.job.tenantID, peer.job.projectID, peer.job.operation = primary.job.tenantID, primary.job.projectID, singleNodeIntent
		peer.item.recordID, peer.item.nodeID, peer.item.attempt = item.recordID, item.nodeID, item.attempt
		err = json.Unmarshal(raw, &peer.item.input)
		return peer, err
	}, `SELECT DISTINCT ON (intent.actor_member_id)
            intent.id::text,intent.actor_member_id,intent.project_config_revision,intent.member_fence,
            item.authorization_fence,item.input
        FROM record_node_intent_items item
        JOIN record_node_intents intent ON (intent.tenant_id,intent.project_id,intent.id)=(item.tenant_id,item.project_id,item.intent_id)
        WHERE (item.tenant_id,item.project_id,item.record_id,item.node_id,item.attempt)=($1,$2,$3,$4,$5)
            AND intent.actor_member_id=ANY($6::text[]) AND intent.actor_member_id<>$7
            AND intent.state='pending' AND intent.operation IN ('node_action','notification_node_action') AND intent.item_count=1
            AND intent.expires_at > statement_timestamp() AND item.input->>'action'='confirm'
        ORDER BY intent.actor_member_id,intent.accepted_at DESC,intent.id DESC`,
		primary.job.tenantID, primary.job.projectID, item.recordID, item.nodeID, item.attempt, eligible, primary.job.memberID)
	if err != nil {
		return nil, err
	}
	votes := []admittedNodeIntent{primary}
	for _, peer := range candidates {
		vote, err := revalidateNodeIntentPeer(ctx, primary, peer)
		if err != nil {
			if nodeIntentDomainError(err) {
				continue
			}
			return nil, err
		}
		votes = append(votes, vote)
	}
	confirmed := make(map[string]bool, len(eligible))
	for _, voter := range primary.admission.state.Attempts[primary.admission.index].ConfirmedMembers() {
		if primary.admission.eligible[voter] {
			confirmed[voter] = true
		}
	}
	for _, vote := range votes {
		confirmed[vote.job.memberID] = true
	}
	if len(confirmed) != len(eligible) || !primary.admission.allRolesAssigned {
		return nil, countersignaturesMissing()
	}
	return votes, nil
}

func revalidateNodeIntentPeer(ctx context.Context, primary admittedNodeIntent, peer nodeIntentPeer) (admittedNodeIntent, error) {
	actor := Principal{TenantID: peer.job.tenantID, MemberID: peer.job.memberID, RequestID: peer.job.id}
	access, revision, err := loadNodeActionMemberAccess(ctx, primary.access.tx, actor, peer.job.projectID)
	if err != nil {
		return admittedNodeIntent{}, err
	}
	fence, err := access.nodeIntentMemberFence(ctx)
	if err != nil {
		return admittedNodeIntent{}, err
	}
	if revision != peer.job.projectRevision || revision != primary.job.projectRevision || !bytes.Equal(fence[:], peer.job.memberFence) {
		return admittedNodeIntent{}, conflict("node_intent_authority_changed", "节点提交授权已变化")
	}
	admission, err := access.revalidateNodeIntentItem(ctx, peer.job, peer.item)
	if err != nil {
		return admittedNodeIntent{}, err
	}
	if admission.input.Action != "confirm" || admission.node.Completion != "all" {
		return admittedNodeIntent{}, errors.New("node intent consent lost its exact action scope")
	}
	return admittedNodeIntent{access: access, admission: admission, job: peer.job}, nil
}

func chooseNodeIntentFinalizer(primary admittedNodeIntent, votes []admittedNodeIntent) (admittedNodeIntent, error) {
	winner := primary
	var formOwner *admittedNodeIntent
	for i := range votes {
		vote := &votes[i]
		if vote.job.memberID < winner.job.memberID && isSingleNodeIntent(primary.job.operation) {
			winner = *vote
		}
		input := vote.admission.input
		if len(input.Values) == 0 && input.OverallConclusionID == "" {
			continue
		}
		if formOwner != nil || (primary.job.operation == batchNodeIntent && vote.job.id != primary.job.id) {
			return admittedNodeIntent{}, conflict("node_intent_competing_finalizers", "节点有多个完成表单提交")
		}
		formOwner = vote
	}
	if formOwner != nil {
		return *formOwner, nil
	}
	return winner, nil
}

type recordNodeConsentEvent struct {
	actor   Principal
	data    map[string]any
	changes []RecordHistoryChange
}

// Materialize the member's own accepted opinion only in the chosen final
// command's transient ledger. The caller persists those events together with
// a successfully completed node, never for a waiting or failed attempt.
func materializeNodeIntentConsent(attempt *RecordNodeAttempt, vote admittedNodeIntent) recordNodeConsentEvent {
	input, actor := vote.admission.input, vote.access.actor
	already := slices.Contains(attempt.ConfirmedMembers(), actor.MemberID)
	data := map[string]any{"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": vote.admission.record.WorkflowID, "completed": false}
	event := recordNodeConsentEvent{actor: actor, data: data}
	if vote.admission.node.Conclusion != nil {
		event.changes = []RecordHistoryChange{recordNodeReviewOpinionChange(*attempt, actor.MemberID, input)}
		data["conclusionId"] = input.ConclusionID
		if already {
			data["conclusionRevised"] = true
		}
	}
	confirmRecordNodeAttempt(attempt, actor.MemberID, already, false, input, nil, nil, nil, nodeActionTime())
	return event
}
