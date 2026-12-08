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

	"ones.local/backend/internal/authz"
)

type notificationIntentSeedReader func(context.Context, *sql.Tx, authz.Subject, string, string, string) ([]byte, error)
type notificationIntentCandidateChecker func(context.Context, *sql.Tx, authz.Subject, string, string, string, string, int) error

type notificationIntentReader struct {
	seed           notificationIntentSeedReader
	checkCandidate notificationIntentCandidateChecker
}

type notificationIntentReaderKey struct{}

var errMissingNotificationIntentReader = errors.New("notification intent reader is required")

// WithNotificationIntentReader binds the retained workitem intent operation to
// notification's read-only authority checks on the caller's transaction.
func WithNotificationIntentReader(seed notificationIntentSeedReader, check notificationIntentCandidateChecker) StoreOption {
	return func(s *Store) { s.notificationIntent = notificationIntentReader{seed: seed, checkCandidate: check} }
}

const notificationNodeIntent = "notification_node_action"

func isSingleNodeIntent(operation string) bool {
	return operation == singleNodeIntent || operation == notificationNodeIntent
}

type notificationNodeIntentProof struct {
	claims    notificationActionClaims
	payload   string
	signature []byte
}

func (s *Store) enqueueRecordNodeNotificationIntentCommand(ctx context.Context, actor Principal, projectID, recordID, nodeID,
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
	ctx = context.WithValue(ctx, notificationIntentReaderKey{}, s.notificationIntent)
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
	reader, _ := ctx.Value(notificationIntentReaderKey{}).(notificationIntentReader)
	if reader.seed == nil {
		return errMissingNotificationIntentReader
	}
	seed, err := reader.seed(ctx, scope.Transaction(), scope.Subject(), proof.claims.NotificationID, scope.ProjectID(), proof.claims.WorkItemID)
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
	reader, _ := ctx.Value(notificationIntentReaderKey{}).(notificationIntentReader)
	if reader.checkCandidate == nil {
		return errMissingNotificationIntentReader
	}
	subject, err := access.actor.AuthorizationSubject()
	if err != nil {
		return err
	}
	return reader.checkCandidate(ctx, access.tx, subject, proof.claims.NotificationID, proof.claims.ProjectID,
		proof.claims.WorkItemID, proof.claims.NodeID, proof.claims.Attempt)
}

func notificationNodeActionMAC(seed []byte, payload string) []byte {
	mac := hmac.New(sha256.New, seed)
	mac.Write([]byte(notificationActionPurpose + "\x00" + payload))
	return mac.Sum(nil)
}

func memberNotificationMissing() error {
	return missing("member_notification_not_found", "通知不存在或无法访问")
}
