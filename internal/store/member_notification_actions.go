package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

const (
	notificationActionPurpose      = "ones.notification.node-intent"
	notificationActionTTL          = 5 * time.Minute
	notificationActionTokenVersion = 3
	notificationActionTokenPrefix  = "v3."
)

type NotificationAction struct {
	Action       string             `json:"action"`
	NodeID       string             `json:"nodeId"`
	Attempt      int                `json:"attempt"`
	Revision     RecordNodeRevision `json:"revision"`
	TargetNodeID string             `json:"targetNodeId,omitempty"`
	Token        string             `json:"token"`
	ExpiresAt    time.Time          `json:"expiresAt"`
}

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
	record  notificationRecordReference
	role    string
	nodeID  string
	attempt int
	seed    []byte
}

var memberNotificationActionCandidatesQuery = `SELECT notification.id,r.project_id,r.id,recipient.role,
	attempt.node_id,attempt.attempt,notification.action_seed
	` + memberNotificationFrom + `
	JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)=
		(r.tenant_id,r.project_id,r.id,COALESCE(automation.source_node_id,followed.source_node_id),
			COALESCE(automation.source_node_attempt,followed.source_node_attempt))
	WHERE notification.id=ANY($3::text[]) AND notification.action_seed IS NOT NULL
		AND recipient.role IN ('admin','editor') AND r.archived_at IS NULL AND r.deleted_at IS NULL
		AND attempt.snapshot->>'state'='active'
		AND (r.flow_key,r.flow_config_revision)=(COALESCE(automation.source_flow_key,followed.source_flow_key),
			COALESCE(automation.source_flow_config_revision,followed.source_flow_config_revision))
		AND ` + memberNotificationVisibility

func scanNotificationActionCandidate(row scanner) (notificationActionCandidate, error) {
	var item notificationActionCandidate
	err := row.Scan(&item.id, &item.record.projectID, &item.record.recordID, &item.role, &item.nodeID, &item.attempt, &item.seed)
	return item, err
}

func attachMemberNotificationActions(ctx context.Context, tx *sql.Tx, actor Principal, items []MemberNotification) error {
	selected := make([]string, 0, len(items))
	byID := make(map[string]*MemberNotification, len(items))
	for i := range items {
		item := &items[i]
		if item.Content == nil || item.Content.Link == nil {
			continue
		}
		link := item.Content.Link
		if link.NodeID != "" && link.NodeAttempt > 0 && !link.Archived && !link.RecycleBin {
			selected = append(selected, item.ID)
			byID[item.ID] = item
		}
	}
	if len(selected) == 0 {
		return nil
	}
	candidates, err := queryRows(ctx, tx, scanNotificationActionCandidate, memberNotificationActionCandidatesQuery,
		actor.TenantID, actor.MemberID, selected)
	if err != nil {
		return err
	}
	accesses := make(map[string]recordAccess)
	flows := make(map[notificationRecordReference]RecordNodeFlow)
	expires := time.Now().UTC().Truncate(time.Second).Add(notificationActionTTL)
	for _, candidate := range candidates {
		item := byID[candidate.id]
		link := item.Content.Link
		if link.ProjectID != candidate.record.projectID || link.WorkItemID != candidate.record.recordID ||
			link.NodeID != candidate.nodeID || link.NodeAttempt != candidate.attempt {
			continue
		}
		flow, loaded := flows[candidate.record]
		if !loaded {
			access, exists := accesses[candidate.record.projectID]
			if !exists {
				access = newRecordAccess(tx, actor, candidate.record.projectID)
				access.admin, access.projectEditor = candidate.role == "admin", candidate.role == "editor"
				accesses[candidate.record.projectID] = access
			}
			flow, err = loadNotificationActionFlow(ctx, access, candidate.record.recordID)
			if err != nil {
				return err
			}
			flows[candidate.record] = flow
		}
		actions, err := candidate.actions(actor, flow, expires)
		if err != nil {
			return err
		}
		if len(actions) != 0 {
			item.Content.Actions, item.Actionable = actions, true
		}
	}
	return nil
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
	return encoded + "." + base64.RawURLEncoding.EncodeToString(notificationNodeActionMAC(seed, encoded)), nil
}
