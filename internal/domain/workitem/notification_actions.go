package workitem

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/configmodel"
)

type notificationActionTarget struct{ projectID, recordID string }

// MintNotificationActions projects live node actions through the caller's
// work-item runtime, on the same snapshot that authorized the inbox result.
func MintNotificationActions(pipeline workitemcontract.RecordPipeline) func(context.Context, *sql.Tx, authz.Subject, []notificationcontract.NodeActionCandidate, time.Time) (map[string][]notificationcontract.NotificationAction, error) {
	return func(ctx context.Context, tx *sql.Tx, subject authz.Subject, candidates []notificationcontract.NodeActionCandidate, expires time.Time) (map[string][]notificationcontract.NotificationAction, error) {
		if pipeline == nil && len(candidates) != 0 {
			return nil, errors.New("notification node-action work-item pipeline not configured")
		}
		flows := make(map[notificationActionTarget]RecordNodeFlow)
		result := make(map[string][]notificationcontract.NotificationAction, len(candidates))
		for _, candidate := range candidates {
			target := notificationActionTarget{projectID: candidate.ProjectID, recordID: candidate.RecordID}
			flow, loaded := flows[target]
			if !loaded {
				var err error
				flow, err = loadNotificationActionFlow(ctx, tx, pipeline, subject, candidate)
				if err != nil {
					return nil, err
				}
				flows[target] = flow
			}
			actions, err := notificationActionsForNode(subject, candidate, flow, expires)
			if err != nil {
				return nil, err
			}
			if len(actions) != 0 {
				result[candidate.NotificationID] = actions
			}
		}
		return result, nil
	}
}

func loadNotificationActionFlow(ctx context.Context, tx *sql.Tx, pipeline workitemcontract.RecordPipeline, subject authz.Subject, candidate notificationcontract.NodeActionCandidate) (RecordNodeFlow, error) {
	record, err := findFullRecord(ctx, tx, subject.TenantID(), candidate.ProjectID, candidate.RecordID)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, subject.TenantID(), candidate.ProjectID, candidate.RecordID)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	return pipeline.ProjectNodeFlowForAccessTx(ctx, tx, workitemcontract.AccessContext{
		Actor: Actor{Subject: subject}, ProjectID: candidate.ProjectID, Admin: candidate.Role == "admin", ProjectEditor: candidate.Role == "editor",
	}, record, flow, state)
}

func notificationActionsForNode(subject authz.Subject, candidate notificationcontract.NodeActionCandidate, flow RecordNodeFlow, expires time.Time) ([]notificationcontract.NotificationAction, error) {
	index := slices.IndexFunc(flow.Nodes, func(node configmodel.RecordNode) bool {
		return node.NodeID == candidate.NodeID && node.Attempt == candidate.Attempt && node.State == nodeActive
	})
	if index < 0 || !flow.Nodes[index].SubmissionRevision.Valid() {
		return nil, nil
	}
	node := flow.Nodes[index]
	revision := node.SubmissionRevision
	var actions []notificationcontract.NotificationAction
	if node.CanSubmit {
		actions = append(actions, notificationcontract.NotificationAction{Action: "confirm"})
	}
	if node.CanSubmitOverride {
		actions = append(actions, notificationcontract.NotificationAction{Action: workitemcontract.RecordNodeOverrideAction})
	}
	for _, target := range node.ReturnTargetNodeIDs {
		actions = append(actions, notificationcontract.NotificationAction{Action: "return", TargetNodeID: target})
	}
	for i := range actions {
		action := &actions[i]
		action.NodeID, action.Attempt, action.Revision, action.ExpiresAt = node.NodeID, node.Attempt, revision, expires
		token, err := notificationcontract.SignAction(notificationcontract.ActionClaims{
			Version: notificationcontract.ActionTokenVersion, Purpose: notificationcontract.ActionPurpose, TenantID: subject.TenantID(), MemberID: subject.MemberID(),
			NotificationID: candidate.NotificationID, ProjectID: candidate.ProjectID, WorkItemID: candidate.RecordID, NodeID: action.NodeID,
			Attempt: action.Attempt, Revision: action.Revision, Action: action.Action, TargetNodeID: action.TargetNodeID, ExpiresAt: expires.Unix(),
		}, candidate.Seed)
		if err != nil {
			return nil, err
		}
		action.Token = token
	}
	return actions, nil
}
