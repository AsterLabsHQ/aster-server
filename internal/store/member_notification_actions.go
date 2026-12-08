package store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"ones.local/backend/internal/notificationkit"
)

const (
	notificationActionPurpose      = "ones.notification.node-intent"
	notificationActionTokenVersion = 3
	notificationActionTokenPrefix  = "v3."
)

type NotificationAction = notificationkit.NotificationAction

type notificationActionClaims struct {
	Version        int                `json:"version"`
	Purpose        string             `json:"purpose"`
	TenantID       string             `json:"tenantId"`
	MemberID       string             `json:"memberId"`
	NotificationID string             `json:"notificationId"`
	ProjectID      string             `json:"projectId"`
	WorkItemID     string             `json:"workItemId"`
	NodeID         string             `json:"nodeId"`
	Attempt        int                `json:"attempt"`
	Revision       RecordNodeRevision `json:"revision"`
	Action         string             `json:"action"`
	TargetNodeID   string             `json:"targetNodeId,omitempty"`
	ExpiresAt      int64              `json:"exp"`
}

type notificationActionCandidate struct {
	id      string
	record  notificationActionTarget
	nodeID  string
	attempt int
	seed    []byte
}

func loadNotificationActionFlow(ctx context.Context, access recordAccess, recordID string) (RecordNodeFlow, error) {
	// Candidates already passed the same record audience check as the node
	// endpoint, inside the inbox transaction snapshot.
	record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	return projectNodeFlowForAccess(ctx, access, record, flow, state)
}

func (candidate notificationActionCandidate) actions(actor Principal, flow RecordNodeFlow, expires time.Time) ([]NotificationAction, error) {
	index := slices.IndexFunc(flow.Nodes, func(node RecordNode) bool {
		return node.NodeID == candidate.nodeID && node.Attempt == candidate.attempt && node.State == nodeActive
	})
	if index < 0 {
		return nil, nil
	}
	node := flow.Nodes[index]
	revision := node.SubmissionRevision
	if !revision.Valid() {
		return nil, nil
	}
	var actions []NotificationAction
	if node.CanSubmit {
		actions = append(actions, NotificationAction{Action: "confirm"})
	}
	if node.CanSubmitOverride {
		actions = append(actions, NotificationAction{Action: recordNodeOverrideAction})
	}
	for _, target := range node.ReturnTargetNodeIDs {
		actions = append(actions, NotificationAction{Action: "return", TargetNodeID: target})
	}
	for i := range actions {
		action := &actions[i]
		action.NodeID, action.Attempt, action.Revision, action.ExpiresAt = node.NodeID, node.Attempt, revision, expires
		claims := notificationActionClaims{
			Version: notificationActionTokenVersion, Purpose: notificationActionPurpose, TenantID: actor.TenantID, MemberID: actor.MemberID, NotificationID: candidate.id,
			ProjectID: candidate.record.projectID, WorkItemID: candidate.record.recordID, NodeID: action.NodeID,
			Attempt: action.Attempt, Revision: action.Revision, Action: action.Action, TargetNodeID: action.TargetNodeID, ExpiresAt: expires.Unix(),
		}
		token, err := signNotificationAction(claims, candidate.seed)
		if err != nil {
			return nil, err
		}
		action.Token = token
	}
	return actions, nil
}

func signNotificationAction(claims notificationActionClaims, seed []byte) (string, error) {
	if len(seed) != sha256.Size {
		return "", errors.New("invalid notification action signing seed")
	}
	if claims.Version != notificationActionTokenVersion || !claims.Revision.Valid() {
		return "", errors.New("invalid notification node action claims")
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	encoded := notificationActionTokenPrefix + base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + base64.RawURLEncoding.EncodeToString(notificationkit.NodeActionMAC(seed, encoded)), nil
}
