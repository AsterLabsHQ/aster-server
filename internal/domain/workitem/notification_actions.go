package workitem

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/workitemkit"
)

type notificationActionTarget struct{ projectID, recordID string }

// MintNotificationActions projects live node actions through the caller's
// work-item runtime, on the same snapshot that authorized the inbox result.
func MintNotificationActions(pipeline workitemkit.RecordPipeline) func(context.Context, *sql.Tx, authz.Subject, []notificationkit.NodeActionCandidate, time.Time) (map[string][]notificationkit.NotificationAction, error) {
	return func(ctx context.Context, tx *sql.Tx, subject authz.Subject, candidates []notificationkit.NodeActionCandidate, expires time.Time) (map[string][]notificationkit.NotificationAction, error) {
		if pipeline == nil && len(candidates) != 0 {
			return nil, errors.New("notification node-action work-item pipeline not configured")
		}
		flows := make(map[notificationActionTarget]RecordNodeFlow)
		result := make(map[string][]notificationkit.NotificationAction, len(candidates))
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

func loadNotificationActionFlow(ctx context.Context, tx *sql.Tx, pipeline workitemkit.RecordPipeline, subject authz.Subject, candidate notificationkit.NodeActionCandidate) (RecordNodeFlow, error) {
	record, err := findFullRecord(ctx, tx, subject.TenantID(), candidate.ProjectID, candidate.RecordID)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, subject.TenantID(), candidate.ProjectID, candidate.RecordID)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	return pipeline.ProjectNodeFlowForAccessTx(ctx, tx, workitemkit.AccessContext{
		Actor: Actor{Subject: subject}, ProjectID: candidate.ProjectID, Admin: candidate.Role == "admin", ProjectEditor: candidate.Role == "editor",
	}, record, flow, state)
}

func notificationActionsForNode(subject authz.Subject, candidate notificationkit.NodeActionCandidate, flow RecordNodeFlow, expires time.Time) ([]notificationkit.NotificationAction, error) {
	index := slices.IndexFunc(flow.Nodes, func(node configmodel.RecordNode) bool {
		return node.NodeID == candidate.NodeID && node.Attempt == candidate.Attempt && node.State == nodeActive
	})
	if index < 0 || !flow.Nodes[index].SubmissionRevision.Valid() {
		return nil, nil
	}
	node := flow.Nodes[index]
	revision := node.SubmissionRevision
	var actions []notificationkit.NotificationAction
	if node.CanSubmit {
		actions = append(actions, notificationkit.NotificationAction{Action: "confirm"})
	}
	if node.CanSubmitOverride {
		actions = append(actions, notificationkit.NotificationAction{Action: workitemkit.RecordNodeOverrideAction})
	}
	for _, target := range node.ReturnTargetNodeIDs {
		actions = append(actions, notificationkit.NotificationAction{Action: "return", TargetNodeID: target})
	}
	for i := range actions {
		action := &actions[i]
		action.NodeID, action.Attempt, action.Revision, action.ExpiresAt = node.NodeID, node.Attempt, revision, expires
		token, err := notificationkit.SignAction(notificationkit.ActionClaims{
			Version: notificationkit.ActionTokenVersion, Purpose: notificationkit.ActionPurpose, TenantID: subject.TenantID(), MemberID: subject.MemberID(),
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
