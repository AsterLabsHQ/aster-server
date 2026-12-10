package workitem

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

const (
	singleNodeIntent               = "node_action"
	notificationNodeIntent         = "notification_node_action"
	nodeIntentWorkerCandidateLimit = 16
	maxNodeIntentFailures          = 10
)

var errMissingNotificationIntentReader = errors.New("notification intent reader is required")

// Gate codes that keep a claimed intent pending: the member's command stays
// valid but waits for a predecessor, rendezvous, or completion requirement.
var pendingNodeIntentCodes = map[string]bool{
	"task_predecessors_incomplete":                     true,
	"task_predecessors_incomplete_for_finish":          true,
	"plan_activity_predecessors_incomplete_for_start":  true,
	"plan_activity_predecessors_incomplete_for_finish": true,
	"cross_space_flow_prerequisite_unmet":              true,
	"plan_deliverable_incomplete":                      true,
	"plan_deliverable_conclusion_unmet":                true,
	"review_issues_open":                               true,
	"node_work_time_required":                          true,
	"transition_required_field":                        true,
	"node_intent_waiting_for_conclusion":               true,
	"node_intent_waiting_for_countersignatures":        true,
	"node_values_requires_completion":                  true,
	"node_role_unassigned":                             true,
	"node_assignee_unassigned":                         true,
	"node_intent_competing_finalizers":                 true,
	"node_overall_conclusion_required":                 true,
}

var errNodeIntentScopeBusy = errors.New("node intent worker scope is locked")

func isSingleNodeIntent(operation string) bool {
	return operation == singleNodeIntent || operation == notificationNodeIntent
}

type notificationNodeIntentProof struct {
	claims    notificationkit.ActionClaims
	payload   string
	signature []byte
}

type nodeIntentPlan struct {
	operation        string
	idempotencyKey   string
	expectedRevision int64
	items            []RecordBatchNodeActionItem
	notification     *notificationNodeIntentProof
}

type nodeIntentClaim struct {
	tenantID  string
	projectID string
	id        string
	memberID  string
}

type nodeIntentJob struct {
	nodeIntentClaim
	operation       string
	projectRevision int64
	memberFence     []byte
	itemCount       int
	failures        int
	expired         bool
}

type nodeIntentItem struct {
	recordID string
	nodeID   string
	attempt  int
	fence    []byte
	input    RecordNodeActionInput
}

type admittedNodeIntent struct {
	access    recordAccess
	admission *recordNodeActionAdmission
	job       nodeIntentJob
}

type preparedNodeIntent struct {
	access   recordAccess
	action   *preparedRecordNodeAction
	winner   nodeIntentJob
	consumed []nodeIntentJob
}

type nodeIntentPeerError struct {
	peer  nodeIntentJob
	cause error
}

func (e nodeIntentPeerError) Error() string { return e.cause.Error() }
func (e nodeIntentPeerError) Unwrap() error { return e.cause }

type nodeIntentPeer struct {
	job  nodeIntentJob
	item nodeIntentItem
}

type recordNodeConsentEvent struct {
	actor   Actor
	data    map[string]any
	changes []RecordHistoryChange
}

// EnqueueRecordNodeIntent queues one member node action.
func (s *Service) EnqueueRecordNodeIntent(ctx context.Context, actor Actor, projectID, recordID, nodeID, idempotencyKey string,
	input RecordNodeActionInput,
) (RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	if !ValidWorkItemID(recordID) || !configIdentifier.MatchString(nodeID) {
		return RecordNodeIntentReceipt{}, invalid("invalid_identifier", "工作项或节点标识无效")
	}
	input = normalizeRecordNodeAction(input)
	if err := validateRecordNodeAction(input); err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	return s.enqueueRecordNodeIntent(ctx, actor, projectID, nodeIntentPlan{
		operation: singleNodeIntent, idempotencyKey: idempotencyKey,
		items: []RecordBatchNodeActionItem{{ID: recordID, NodeID: nodeID, RecordNodeActionInput: input}},
	})
}

// EnqueueRecordNodeNotificationIntent queues one member node action proven by
// a notification action token.
func (s *Service) EnqueueRecordNodeNotificationIntent(ctx context.Context, actor Actor, projectID, recordID, nodeID,
	idempotencyKey, notificationToken string, input RecordNodeActionInput,
) (RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	input = normalizeRecordNodeAction(input)
	if err := validateRecordNodeAction(input); err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	proof, err := parseNotificationNodeIntentProof(notificationToken, actor, projectID, recordID, nodeID, input)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	return s.enqueueRecordNodeIntent(ctx, actor, projectID, nodeIntentPlan{
		operation: notificationNodeIntent, idempotencyKey: idempotencyKey, notification: &proof,
		items: []RecordBatchNodeActionItem{{ID: recordID, NodeID: nodeID, RecordNodeActionInput: input}},
	})
}

func parseNotificationNodeIntentProof(token string, actor Actor, projectID, recordID, nodeID string,
	input RecordNodeActionInput,
) (notificationNodeIntentProof, error) {
	if len(token) > 4096 || !strings.HasPrefix(token, notificationkit.ActionTokenPrefix) || actor.IsApplication() ||
		actor.TenantID() == "" || actor.MemberID() == "" || !ValidWorkItemID(recordID) || !configIdentifier.MatchString(nodeID) {
		return notificationNodeIntentProof{}, notificationkit.MemberNotificationMissing()
	}
	encoded, signature, ok := strings.Cut(strings.TrimPrefix(token, notificationkit.ActionTokenPrefix), ".")
	if !ok {
		return notificationNodeIntentProof{}, notificationkit.MemberNotificationMissing()
	}
	decoder := base64.RawURLEncoding.Strict()
	payload, payloadErr := decoder.DecodeString(encoded)
	digest, digestErr := decoder.DecodeString(signature)
	var claims notificationkit.ActionClaims
	if payloadErr != nil || digestErr != nil || len(digest) != sha256.Size || json.Unmarshal(payload, &claims) != nil {
		return notificationNodeIntentProof{}, notificationkit.MemberNotificationMissing()
	}
	if claims.Version != notificationkit.ActionTokenVersion || claims.Purpose != notificationkit.ActionPurpose ||
		claims.TenantID != actor.TenantID() || claims.MemberID != actor.MemberID() || !configIdentifier.MatchString(claims.NotificationID) ||
		claims.ProjectID != projectID || claims.WorkItemID != recordID || claims.NodeID != nodeID ||
		claims.Attempt != input.Attempt || claims.Revision != input.Revision || claims.Action != input.Action ||
		claims.TargetNodeID != input.TargetNodeID || claims.ExpiresAt <= 0 {
		return notificationNodeIntentProof{}, notificationkit.MemberNotificationMissing()
	}
	return notificationNodeIntentProof{claims: claims, payload: notificationkit.ActionTokenPrefix + encoded, signature: digest}, nil
}

func (s *Service) verifyNotificationNodeIntent(ctx context.Context, access recordAccess, proof notificationNodeIntentProof) error {
	scope, err := recordAuthorizationContext(access.tx, access.actor, access.projectID, "node_attempt.act_from_notification")
	if err != nil {
		return err
	}
	if s.notificationIntent.Seed == nil {
		return errMissingNotificationIntentReader
	}
	seed, err := s.notificationIntent.Seed(ctx, scope.Transaction(), scope.Subject(), proof.claims.NotificationID, scope.ProjectID(), proof.claims.WorkItemID)
	if err != nil {
		return err
	}
	if len(seed) != sha256.Size || !hmac.Equal(proof.signature, notificationkit.NodeActionMAC(seed, proof.payload)) {
		return notificationkit.MemberNotificationMissing()
	}
	return nil
}

func (s *Service) requireCurrentNotificationNodeIntent(ctx context.Context, access recordAccess, proof notificationNodeIntentProof) error {
	if !time.Unix(proof.claims.ExpiresAt, 0).After(time.Now()) {
		return notificationkit.MemberNotificationMissing()
	}
	if s.notificationIntent.CheckCandidate == nil {
		return errMissingNotificationIntentReader
	}
	subject, err := recordAuthorizationSubject(access.actor)
	if err != nil {
		return err
	}
	return s.notificationIntent.CheckCandidate(ctx, access.tx, subject, proof.claims.NotificationID, proof.claims.ProjectID,
		proof.claims.WorkItemID, proof.claims.NodeID, proof.claims.Attempt)
}

func (s *Service) enqueueRecordNodeIntent(ctx context.Context, actor Actor, projectID string, plan nodeIntentPlan) (RecordNodeIntentReceipt, error) {
	if !configIdentifier.MatchString(plan.idempotencyKey) {
		return RecordNodeIntentReceipt{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	var notificationID string
	if plan.notification != nil {
		notificationID = plan.notification.claims.NotificationID
	}
	raw, err := json.Marshal(struct {
		Operation        string
		NotificationID   string
		ExpectedRevision int64
		Items            []RecordBatchNodeActionItem
	}{plan.operation, notificationID, plan.expectedRevision, plan.items})
	if err != nil || len(raw) > maxNodeIntentBytes {
		return RecordNodeIntentReceipt{}, invalid("invalid_fields", "节点提交内容无效或超过大小限制")
	}
	digest := sha256.Sum256(raw)

	var receipt RecordNodeIntentReceipt
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeNodeIntentWrite(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		memberFence, err := access.nodeIntentMemberFence(ctx)
		if err != nil {
			return err
		}
		if plan.notification != nil {
			if err := s.verifyNotificationNodeIntent(ctx, access, *plan.notification); err != nil {
				return err
			}
		}
		replayed, found, err := access.replayNodeIntent(ctx, plan.operation, plan.idempotencyKey, plan.items, digest)
		if err != nil {
			return err
		}
		if found {
			receipt = replayed
			return nil
		}
		if plan.notification != nil {
			if err := s.requireCurrentNotificationNodeIntent(ctx, access, *plan.notification); err != nil {
				return err
			}
		}
		if plan.operation == batchNodeIntent && revision != plan.expectedRevision {
			return staleRecordBatchConfig()
		}

		var expires sql.NullTime
		claims := make(map[string]string)
		type storedItem struct {
			RecordID string          `json:"record_id"`
			NodeID   string          `json:"node_id"`
			Attempt  int             `json:"attempt"`
			Fence    string          `json:"fence"`
			Input    json.RawMessage `json:"input"`
		}
		items := make([]storedItem, 0, len(plan.items))
		cosign := false
		for _, item := range plan.items {
			admitted, err := access.admitRecordNodeAction(ctx, item.ID, item.NodeID, item.RecordNodeActionInput, plan.operation == batchNodeIntent)
			if err != nil {
				return err
			}
			if isSingleNodeIntent(plan.operation) && len(plan.items) == 1 && admitted.input.Action == "confirm" && admitted.node.Completion == "all" {
				cosign = true
			}
			fence, err := access.nodeIntentItemFence(ctx, admitted)
			if err != nil {
				return err
			}
			attachmentExpiry, err := access.nodeIntentAttachments(ctx, admitted, claims)
			if err != nil {
				return err
			}
			if attachmentExpiry.Valid && (!expires.Valid || attachmentExpiry.Time.Before(expires.Time)) {
				expires = attachmentExpiry
			}
			payload, err := encodeNodeIntentItem(admitted.input)
			if err != nil {
				return err
			}
			items = append(items, storedItem{item.ID, item.NodeID, item.Attempt, hex.EncodeToString(fence[:]), payload})
		}
		id, err := newSystemID()
		if err != nil {
			return err
		}
		payload, err := json.Marshal(items)
		if err != nil {
			return err
		}
		writer := recordNodeIntentWriter{}
		receipt.ID = id
		receipt.AcceptedAt, receipt.ExpiresAt, err = writer.InsertNodeIntentTx(ctx, tx, workitemkit.NodeIntentRow{
			TenantID: actor.TenantID(), ProjectID: projectID, ID: id, ActorMemberID: actor.MemberID(),
			Operation: plan.operation, IdempotencyKey: plan.idempotencyKey, RequestDigest: digest[:],
			ProjectConfigRevision: revision, MemberFence: memberFence[:], ItemCount: len(items), ExpiresAt: expires, Cosign: cosign,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return invalidAttachmentReference()
		}
		if err != nil {
			return err
		}
		if err := writer.InsertNodeIntentItemsTx(ctx, tx, actor.TenantID(), projectID, id, payload); err != nil {
			return err
		}
		if isSingleNodeIntent(plan.operation) && plan.items[0].Action == "confirm" {
			return writer.SupersedeSingleNodeConsentTx(ctx, tx, workitemkit.NodeConsentSupersession{
				TenantID: actor.TenantID(), ProjectID: projectID, RecordID: plan.items[0].ID,
				NodeID: plan.items[0].NodeID, Attempt: plan.items[0].Attempt, ActorMemberID: actor.MemberID(), IntentID: id,
			})
		}
		return nil
	})
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	return receipt, nil
}

func authorizeNodeIntentWithdrawal(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) error {
	if _, err := recordAuthorizationContext(tx, actor, projectID, "node_attempt.withdraw_intent"); err != nil {
		return err
	}
	access, _, err := authorizeNodeIntentWrite(ctx, tx, actor, projectID)
	if err != nil {
		return err
	}
	_, err = access.nodeIntentMemberFence(ctx)
	return err
}

// WithdrawRecordNodeIntent revokes one of the caller's pending node intents
// and clears its queued payload.
func (s *Service) WithdrawRecordNodeIntent(ctx context.Context, actor Actor, projectID, id string) (RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	if !ValidWorkItemID(id) {
		return RecordNodeIntentReceipt{}, invalid("invalid_identifier", "节点提交标识无效")
	}
	var receipt RecordNodeIntentReceipt
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := authorizeNodeIntentWithdrawal(ctx, tx, actor, projectID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT id::text,accepted_at,expires_at FROM record_node_intents
        WHERE (tenant_id,project_id,id,actor_member_id)=($1,$2,$3,$4) FOR UPDATE`, actor.TenantID(), projectID, id, actor.MemberID()).
			Scan(&receipt.ID, &receipt.AcceptedAt, &receipt.ExpiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("node_intent_not_found", "节点提交不存在或无法访问")
		}
		if err != nil {
			return err
		}
		affected, err := recordNodeIntentWriter{}.WithdrawNodeIntentTx(ctx, tx, actor.TenantID(), projectID, id)
		if err != nil {
			return err
		}
		if affected != 0 {
			return clearNodeIntentPayload(ctx, tx, nodeIntentClaim{tenantID: actor.TenantID(), projectID: projectID, id: id})
		}
		return nil
	})
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	return receipt, nil
}

// RunNextRecordNodeIntent executes at most one due member node intent. The
// worker never borrows a worker or admin identity: the claimed row names a
// pending member command, and that member's current same-transaction
// authority and exact durable admission fences are still required.
func (s *Service) RunNextRecordNodeIntent(ctx context.Context) (bool, error) {
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT tenant_id,project_id,id::text,actor_member_id FROM record_node_intents
        WHERE state='pending' AND next_attempt_at <= statement_timestamp()
        ORDER BY next_attempt_at,tenant_id,project_id,id LIMIT $1`, nodeIntentWorkerCandidateLimit)
	candidates, err := scanRows(rows, err, func(row scanner) (nodeIntentClaim, error) {
		var candidate nodeIntentClaim
		err := row.Scan(&candidate.tenantID, &candidate.projectID, &candidate.id, &candidate.memberID)
		return candidate, err
	})
	if err != nil {
		return false, err
	}
	for _, candidate := range candidates {
		processed, err := s.consumeNodeIntent(ctx, candidate)
		if err != nil || processed {
			return processed, err
		}
	}
	return false, nil
}

func (s *Service) consumeNodeIntent(ctx context.Context, candidate nodeIntentClaim) (bool, error) {
	var processed bool
	var runErr error
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := lockNodeIntentWorkerScopes(ctx, tx, candidate); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errNodeIntentScopeBusy
			}
			return err
		}
		actor, err := memberActorForIntent(candidate)
		if err != nil {
			return err
		}
		access, revision, memberError := loadNodeActionMemberAccess(ctx, tx, actor, candidate.projectID)
		var memberFence [sha256.Size]byte
		if memberError == nil {
			memberFence, memberError = access.nodeIntentMemberFence(ctx)
		}
		if memberError != nil && !nodeIntentDomainError(memberError) {
			return memberError
		}
		job := nodeIntentJob{nodeIntentClaim: candidate}
		err = tx.QueryRowContext(ctx, `SELECT operation,project_config_revision,member_fence,item_count,failures,
            expires_at <= clock_timestamp()
        FROM record_node_intents
        WHERE (tenant_id,project_id,id,actor_member_id)=($1,$2,$3,$4)
            AND state='pending' AND next_attempt_at <= statement_timestamp()
        FOR UPDATE`, candidate.tenantID, candidate.projectID, candidate.id, candidate.memberID).
			Scan(&job.operation, &job.projectRevision, &job.memberFence, &job.itemCount, &job.failures, &job.expired)
		if errors.Is(err, sql.ErrNoRows) {
			return errNodeIntentScopeBusy
		}
		if err != nil {
			return err
		}

		var state, code string
		switch {
		case job.expired:
			state, code = "expired", "intent_expired"
		case memberError != nil || revision != job.projectRevision || !bytes.Equal(memberFence[:], job.memberFence):
			state, code = "revoked", "intent_authority_changed"
		default:
			state, code, runErr = s.applyClaimedNodeIntent(ctx, access, job)
			if state == "" {
				return runErr
			}
		}
		if err := persistNodeIntentOutcome(ctx, tx, job, state, code, runErr != nil); err != nil {
			return errors.Join(runErr, err)
		}
		processed = true
		return nil
	})
	if errors.Is(err, errNodeIntentScopeBusy) {
		return false, nil
	}
	if err != nil {
		if processed {
			return false, errors.Join(runErr, err)
		}
		return false, err
	}
	if runErr != nil {
		return true, fmt.Errorf("node intent technical failure: %w", runErr)
	}
	return true, nil
}

func memberActorForIntent(candidate nodeIntentClaim) (Actor, error) {
	subject, err := authz.NewMemberSubject(candidate.tenantID, candidate.memberID)
	if err != nil {
		return Actor{}, err
	}
	return Actor{Subject: subject, RequestID: candidate.id}, nil
}

func lockNodeIntentWorkerScopes(ctx context.Context, tx *sql.Tx, candidate nodeIntentClaim) error {
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id=$1 FOR SHARE SKIP LOCKED`, candidate.tenantID).Scan(&id); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE SKIP LOCKED`,
		candidate.tenantID, candidate.projectID).Scan(&id)
}

func (s *Service) applyClaimedNodeIntent(ctx context.Context, access recordAccess, job nodeIntentJob) (state, code string, technical error) {
	tx := access.tx
	if _, err := tx.ExecContext(ctx, `SAVEPOINT apply_node_intent`); err != nil {
		return "", "", err
	}
	runErr := s.executeClaimedNodeIntent(ctx, access, job)
	if runErr != nil {
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT apply_node_intent`); err != nil {
			return "", "", errors.Join(runErr, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT apply_node_intent`); err != nil {
		return "", "", errors.Join(runErr, err)
	}
	if runErr == nil {
		return "applied", "", nil
	}
	var peerErr nodeIntentPeerError
	var problem *errs.Error
	if errors.As(runErr, &peerErr) && errors.As(peerErr.cause, &problem) && nodeIntentDomainError(problem) && !pendingNodeIntentCodes[problem.Code] {
		// The offending peer finalizer failed validation; revoke that peer and keep the current valid intent pending.
		if err := persistNodeIntentOutcome(ctx, tx, peerErr.peer, "revoked", problem.Code, false); err != nil {
			return "", "", err
		}
		return "pending", "node_intent_waiting_for_countersignatures", nil
	}
	if errors.As(runErr, &problem) && nodeIntentDomainError(problem) {
		if pendingNodeIntentCodes[problem.Code] {
			return "pending", problem.Code, nil
		}
		return "revoked", problem.Code, nil
	}
	if job.failures+1 >= maxNodeIntentFailures {
		return "blocked", "intent_technical_failure_limit", runErr
	}
	return "pending", "intent_technical_failure", runErr
}

func (s *Service) executeClaimedNodeIntent(ctx context.Context, access recordAccess, job nodeIntentJob) error {
	if access.tx == nil || access.actor.TenantID() != job.tenantID || access.actor.MemberID() != job.memberID || access.projectID != job.projectID {
		return errors.New("node intent does not match its transaction authority")
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT record_id::text,node_id,attempt,authorization_fence,input FROM record_node_intent_items
        WHERE (tenant_id,project_id,intent_id)=($1,$2,$3) ORDER BY record_id`, job.tenantID, job.projectID, job.id)
	items, err := scanRows(rows, err, func(row scanner) (nodeIntentItem, error) {
		var item nodeIntentItem
		var raw []byte
		if err := row.Scan(&item.recordID, &item.nodeID, &item.attempt, &item.fence, &raw); err != nil {
			return nodeIntentItem{}, err
		}
		err := json.Unmarshal(raw, &item.input)
		return item, err
	})
	if err != nil {
		return err
	}
	if len(items) != job.itemCount || len(items) == 0 {
		return errors.New("node intent has incomplete item scope")
	}
	attachments := make(map[string]string)
	for _, item := range items {
		prepared, err := s.prepareNodeIntentItem(ctx, access, job, item)
		if err != nil {
			return err
		}
		if err := s.previewPreparedRecordNodeAction(ctx, prepared.access, prepared.action, attachments); err != nil {
			if prepared.winner.id != "" && prepared.winner.id != job.id {
				return nodeIntentPeerError{peer: prepared.winner, cause: err}
			}
			return err
		}
	}
	for _, item := range items {
		prepared, err := s.prepareNodeIntentItem(ctx, access, job, item)
		if err != nil {
			return err
		}
		if _, err := s.applyPreparedRecordNodeAction(ctx, prepared.access, prepared.action); err != nil {
			if prepared.winner.id != "" && prepared.winner.id != job.id {
				return nodeIntentPeerError{peer: prepared.winner, cause: err}
			}
			return err
		}
		for _, consent := range prepared.consumed {
			if err := persistNodeIntentOutcome(ctx, access.tx, consent, "applied", "", false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (access recordAccess) revalidateNodeIntentItem(ctx context.Context, job nodeIntentJob, item nodeIntentItem) (*recordNodeActionAdmission, error) {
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

func (s *Service) prepareNodeIntentItem(ctx context.Context, rootAccess recordAccess, job nodeIntentJob, item nodeIntentItem) (preparedNodeIntent, error) {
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

	action, err := s.prepareAdmittedRecordNodeAction(ctx, winner.access, winner.job.projectRevision, winner.admission)
	if err != nil {
		if winner.job.id != job.id {
			return preparedNodeIntent{}, nodeIntentPeerError{peer: winner.job, cause: err}
		}
		return preparedNodeIntent{}, err
	}
	if action.mutation.data["conclusionBlocked"] == true {
		return preparedNodeIntent{}, conflict("node_intent_waiting_for_conclusion", "节点结论尚未满足")
	}
	if action.confirming && action.mutation.completionData == nil {
		return preparedNodeIntent{}, countersignaturesMissing()
	}
	action.mutation.admittedConsents = earlier
	return preparedNodeIntent{access: winner.access, action: action, winner: winner.job, consumed: consumed}, nil
}

// notifyRevokedCosignSubmittersTx delivers an in-app notification to each active
// submitter whose pending cosign confirmation was invalidated by an event.
func (s *Service) notifyRevokedCosignSubmittersTx(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID, nodeID string, attempt int, eventType string, revokedMemberIDs []string) error {
	if len(revokedMemberIDs) == 0 {
		return nil
	}
	writer := s.notifications
	if writer.WriteFollowerNotifications == nil {
		if ctxWriter, ok := notificationkit.WriterFrom(ctx); ok {
			writer = ctxWriter
		}
	}
	if writer.WriteFollowerNotifications == nil {
		return nil
	}
	var eventID string
	var occurredAt time.Time
	err := tx.QueryRowContext(ctx, `SELECT id, occurred_at FROM audit_events
		WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'work_item' AND resource_id = $3 AND event_type = $4
		ORDER BY occurred_at DESC, id DESC LIMIT 1`,
		actor.TenantID(), projectID, recordID, eventType).Scan(&eventID, &occurredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id FROM unnest($4::text[]) candidate(member_id)
		JOIN project_members pm ON (pm.tenant_id, pm.project_id, pm.member_id) = ($1, $2, candidate.member_id)
		JOIN tenant_members tm ON (tm.tenant_id, tm.id) = (pm.tenant_id, pm.member_id)
		LEFT JOIN users u ON u.id = tm.user_id
		JOIN records item ON (item.tenant_id, item.project_id, item.id) = ($1, $2, $3::uuid)
		WHERE pm.member_id <> $5 AND tm.disabled_at IS NULL AND (tm.user_id IS NULL OR u.status = 'active')
			AND project_scope_is_active($1, $2)
			AND `+authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted)+`
		ORDER BY pm.member_id COLLATE "C"`,
		actor.TenantID(), projectID, recordID, revokedMemberIDs, actor.MemberID())
	recipients, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil || len(recipients) == 0 {
		return err
	}
	return writer.WriteFollowerNotifications(ctx, tx, notificationkit.FollowerWrite{
		Event: notificationkit.NotificationEvent{
			ID:            eventID,
			Type:          eventType,
			TenantID:      actor.TenantID(),
			ProjectID:     projectID,
			ActorMemberID: actor.MemberID(),
			OccurredAt:    occurredAt,
		},
		RecordID: recordID,
		NodeID:   nodeID,
		Attempt:  attempt,
	}, recipients)
}

func countersignaturesMissing() error {
	return conflict("node_intent_waiting_for_countersignatures", "节点会签尚未满足")
}

func gatherNodeIntentConsents(ctx context.Context, primary admittedNodeIntent, item nodeIntentItem) ([]admittedNodeIntent, error) {
	eligible := slices.Sorted(maps.Keys(primary.admission.eligible))
	rows, err := primary.access.tx.QueryContext(ctx, `SELECT DISTINCT ON (intent.actor_member_id)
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
	candidates, err := scanRows(rows, err, func(row scanner) (nodeIntentPeer, error) {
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
	})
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
	actor, err := memberActorForIntent(peer.job.nodeIntentClaim)
	if err != nil {
		return admittedNodeIntent{}, err
	}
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

func materializeNodeIntentConsent(attempt *configmodel.RecordNodeAttempt, vote admittedNodeIntent) recordNodeConsentEvent {
	input, actor := vote.admission.input, vote.access.actor
	already := slices.Contains(attempt.ConfirmedMembers(), actor.MemberID())
	data := map[string]any{"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": vote.admission.record.WorkflowID, "completed": false}
	event := recordNodeConsentEvent{actor: actor, data: data}
	if vote.admission.node.Conclusion != nil {
		event.changes = []RecordHistoryChange{recordNodeReviewOpinionChange(*attempt, actor.MemberID(), input)}
		data["conclusionId"] = input.ConclusionID
		if already {
			data["conclusionRevised"] = true
		}
	}
	workitemkit.ConfirmRecordNodeAttempt(attempt, actor.MemberID(), already, false, input, nil, nil, nil, nodeActionTime())
	return event
}

func nodeIntentDomainError(err error) bool {
	var problem *errs.Error
	return errors.As(err, &problem) && (problem.Status >= 400 && problem.Status < 500)
}

func persistNodeIntentOutcome(ctx context.Context, tx *sql.Tx, job nodeIntentJob, state, diagnostic string, technical bool) error {
	failures := 0
	delay := 30
	if technical {
		failures = job.failures + 1
		delay = min(120, 1<<min(failures, 7))
	}
	return recordNodeIntentWriter{}.PersistNodeIntentOutcomeTx(ctx, tx, workitemkit.NodeIntentOutcome{
		TenantID: job.tenantID, ProjectID: job.projectID, ID: job.id,
		State: state, Diagnostic: diagnostic, Failures: failures, DelaySeconds: delay,
	})
}

func clearNodeIntentPayload(ctx context.Context, tx *sql.Tx, claim nodeIntentClaim) error {
	return recordNodeIntentWriter{}.ClearNodeIntentPayloadTx(ctx, tx, claim.tenantID, claim.projectID, claim.id)
}
