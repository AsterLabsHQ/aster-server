package store

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const notificationNodeIntent = "notification_node_action"

func isSingleNodeIntent(operation string) bool {
	return operation == singleNodeIntent || operation == notificationNodeIntent
}

type notificationNodeIntentProof struct {
	claims    notificationActionClaims
	payload   string
	signature []byte
}

func (s *Store) EnqueueRecordNodeNotificationIntent(ctx context.Context, actor Principal, projectID, recordID, nodeID,
	key, token string, input RecordNodeActionInput,
) (RecordNodeIntentReceipt, error) {
	input = normalizeRecordNodeAction(input)
	if err := validateRecordNodeAction(input); err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	proof, err := parseNotificationNodeIntentProof(token, actor, projectID, recordID, nodeID, input)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	return s.enqueueRecordNodeIntent(ctx, actor, projectID, nodeIntentPlan{
		operation: notificationNodeIntent, idempotencyKey: key, notification: &proof,
		items: []RecordBatchNodeActionItem{{ID: recordID, NodeID: nodeID, RecordNodeActionInput: input}},
	})
}

func parseNotificationNodeIntentProof(token string, actor Principal, projectID, recordID, nodeID string,
	input RecordNodeActionInput,
) (notificationNodeIntentProof, error) {
	if len(token) > 4096 || !strings.HasPrefix(token, notificationActionTokenPrefix) || actor.IsApplication() ||
		actor.TenantID == "" || actor.MemberID == "" || !ValidWorkItemID(recordID) || !configIdentifier.MatchString(nodeID) {
		return notificationNodeIntentProof{}, memberNotificationMissing()
	}
	encoded, signature, ok := strings.Cut(strings.TrimPrefix(token, notificationActionTokenPrefix), ".")
	if !ok {
		return notificationNodeIntentProof{}, memberNotificationMissing()
	}
	decoder := base64.RawURLEncoding.Strict()
	payload, payloadErr := decoder.DecodeString(encoded)
	digest, digestErr := decoder.DecodeString(signature)
	var claims notificationActionClaims
	if payloadErr != nil || digestErr != nil || len(digest) != sha256.Size || json.Unmarshal(payload, &claims) != nil {
		return notificationNodeIntentProof{}, memberNotificationMissing()
	}
	if claims.Version != notificationActionTokenVersion || claims.Purpose != notificationActionPurpose ||
		claims.TenantID != actor.TenantID || claims.MemberID != actor.MemberID || !configIdentifier.MatchString(claims.NotificationID) ||
		claims.ProjectID != projectID || claims.WorkItemID != recordID || claims.NodeID != nodeID ||
		claims.Attempt != input.Attempt || claims.Revision != input.Revision || claims.Action != input.Action ||
		claims.TargetNodeID != input.TargetNodeID || claims.ExpiresAt <= 0 {
		return notificationNodeIntentProof{}, memberNotificationMissing()
	}
	return notificationNodeIntentProof{claims: claims, payload: notificationActionTokenPrefix + encoded, signature: digest}, nil
}

func (access recordAccess) verifyNotificationNodeIntent(ctx context.Context, proof notificationNodeIntentProof) error {
	scope, err := recordAuthorizationContext(access.tx, access.actor, access.projectID, "node_attempt.act_from_notification")
	if err != nil {
		return err
	}
	// Take the exact recipient header under the project and source locks
	// already held by node admission. Receipt replay can use a retained
	// visible notification even when the original attempt closed or expired.
	var seed []byte
	err = scope.Transaction().QueryRowContext(ctx, `SELECT notification.action_seed`+memberNotificationFrom+
		` WHERE `+memberNotificationVisibility+` AND notification.id=$3
            AND (r.project_id,r.id)=($4,$5) AND notification.action_seed IS NOT NULL
            FOR SHARE OF notification`,
		scope.Subject().TenantID(), scope.Subject().MemberID(), proof.claims.NotificationID, scope.ProjectID(), proof.claims.WorkItemID).Scan(&seed)
	if errors.Is(err, sql.ErrNoRows) {
		return memberNotificationMissing()
	}
	if err != nil {
		return err
	}
	if len(seed) != sha256.Size || !hmac.Equal(proof.signature, notificationNodeActionMAC(seed, proof.payload)) {
		return memberNotificationMissing()
	}
	return nil
}

func (access recordAccess) requireCurrentNotificationNodeIntent(ctx context.Context, proof notificationNodeIntentProof) error {
	if !time.Unix(proof.claims.ExpiresAt, 0).After(time.Now()) {
		return memberNotificationMissing()
	}
	candidate, err := scanNotificationActionCandidate(access.tx.QueryRowContext(ctx, memberNotificationActionCandidatesQuery,
		access.actor.TenantID, access.actor.MemberID, []string{proof.claims.NotificationID}))
	if errors.Is(err, sql.ErrNoRows) {
		return memberNotificationMissing()
	}
	if err != nil {
		return err
	}
	if candidate.record.projectID != proof.claims.ProjectID || candidate.record.recordID != proof.claims.WorkItemID ||
		candidate.nodeID != proof.claims.NodeID || candidate.attempt != proof.claims.Attempt {
		return memberNotificationMissing()
	}
	return nil
}

func notificationNodeActionMAC(seed []byte, payload string) []byte {
	mac := hmac.New(sha256.New, seed)
	mac.Write([]byte(notificationActionPurpose + "\x00" + payload))
	return mac.Sum(nil)
}
