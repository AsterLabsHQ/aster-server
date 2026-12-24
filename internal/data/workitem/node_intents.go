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
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	singleNodeIntent               = "node_action"
	notificationNodeIntent         = "notification_node_action"
	nodeIntentWorkerCandidateLimit = 16
	maxNodeIntentFailures          = 10
	nodeSubmissionFailedCode       = "node_submission_failed"
	nodeSubmissionRetryPendingCode = "node_submission_retry_pending"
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

var ErrNodeIntentScopeBusy = errors.New("node intent worker scope is locked")

// ErrNodeIntentNeedsExclusiveProject asks the use case to restart before acquiring an exclusive project lock.
var ErrNodeIntentNeedsExclusiveProject = errors.New("node intent requires the exclusive project lock")

func isSingleNodeIntent(operation string) bool {
	return operation == singleNodeIntent || operation == notificationNodeIntent
}

type notificationNodeIntentProof struct {
	claims    notificationmodel.ActionClaims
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

// NodeIntentCandidate is a pending job identifier read from the queue. Its
// member and project are revalidated when the worker obtains its locks.
type NodeIntentCandidate struct {
	claim nodeIntentClaim
}

func (candidate NodeIntentCandidate) BackgroundJobKey() jobs.Key {
	return jobs.Key{Queue: "record_node_intent", TenantID: candidate.claim.tenantID,
		ScopeID: candidate.claim.projectID, ID: candidate.claim.id}
}

type nodeIntentJob struct {
	nodeIntentClaim
	operation       string
	projectRevision int64
	memberFence     []byte
	itemCount       int
	failures        int
	expired         bool
	durableConsent  bool
}

type nodeIntentItem struct {
	recordID string
	nodeID   string
	attempt  int
	fence    []byte
	input    workitembiz.RecordNodeActionInput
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
	actor   workitembiz.Actor
	data    map[string]any
	changes []RecordHistoryChange
}

// EnqueueRecordNodeIntent queues one member node action.
func (s *Service) EnqueueRecordNodeIntent(ctx context.Context, actor workitembiz.Actor, projectID, recordID, nodeID, idempotencyKey string,
	input workitembiz.RecordNodeActionInput,
) (workitembiz.RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return workitembiz.RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	if !workitembiz.ValidWorkItemID(recordID) || !workitembiz.ConfigIdentifier.MatchString(nodeID) {
		return workitembiz.RecordNodeIntentReceipt{}, invalid("invalid_identifier", "工作项或节点标识无效")
	}
	input = normalizeRecordNodeAction(input)
	if err := validateRecordNodeAction(input); err != nil {
		return workitembiz.RecordNodeIntentReceipt{}, err
	}
	return s.enqueueRecordNodeIntent(ctx, actor, projectID, nodeIntentPlan{
		operation: singleNodeIntent, idempotencyKey: idempotencyKey,
		items: []RecordBatchNodeActionItem{{ID: recordID, NodeID: nodeID, RecordNodeActionInput: input}},
	})
}

// EnqueueRecordNodeNotificationIntent queues one member node action proven by
// a notification action token.
func (s *Service) EnqueueRecordNodeNotificationIntent(ctx context.Context, actor workitembiz.Actor, projectID, recordID, nodeID,
	idempotencyKey, notificationToken string, input workitembiz.RecordNodeActionInput,
) (workitembiz.RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return workitembiz.RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	input = normalizeRecordNodeAction(input)
	if err := validateRecordNodeAction(input); err != nil {
		return workitembiz.RecordNodeIntentReceipt{}, err
	}
	proof, err := parseNotificationNodeIntentProof(notificationToken, actor, projectID, recordID, nodeID, input)
	if err != nil {
		return workitembiz.RecordNodeIntentReceipt{}, err
	}
	return s.enqueueRecordNodeIntent(ctx, actor, projectID, nodeIntentPlan{
		operation: notificationNodeIntent, idempotencyKey: idempotencyKey, notification: &proof,
		items: []RecordBatchNodeActionItem{{ID: recordID, NodeID: nodeID, RecordNodeActionInput: input}},
	})
}

func parseNotificationNodeIntentProof(token string, actor workitembiz.Actor, projectID, recordID, nodeID string,
	input workitembiz.RecordNodeActionInput,
) (notificationNodeIntentProof, error) {
	if len(token) > 4096 || !strings.HasPrefix(token, notificationmodel.ActionTokenPrefix) || actor.IsApplication() ||
		actor.TenantID() == "" || actor.MemberID() == "" || !workitembiz.ValidWorkItemID(recordID) || !workitembiz.ConfigIdentifier.MatchString(nodeID) {
		return notificationNodeIntentProof{}, notificationmodel.MemberNotificationMissing()
	}
	encoded, signature, ok := strings.Cut(strings.TrimPrefix(token, notificationmodel.ActionTokenPrefix), ".")
	if !ok {
		return notificationNodeIntentProof{}, notificationmodel.MemberNotificationMissing()
	}
	decoder := base64.RawURLEncoding.Strict()
	payload, payloadErr := decoder.DecodeString(encoded)
	digest, digestErr := decoder.DecodeString(signature)
	var claims notificationmodel.ActionClaims
	if payloadErr != nil || digestErr != nil || len(digest) != sha256.Size || json.Unmarshal(payload, &claims) != nil {
		return notificationNodeIntentProof{}, notificationmodel.MemberNotificationMissing()
	}
	if claims.Version != notificationmodel.ActionTokenVersion || claims.Purpose != notificationmodel.ActionPurpose ||
		claims.TenantID != actor.TenantID() || claims.MemberID != actor.MemberID() || !workitembiz.ConfigIdentifier.MatchString(claims.NotificationID) ||
		claims.ProjectID != projectID || claims.WorkItemID != recordID || claims.NodeID != nodeID ||
		claims.Attempt != input.Attempt || claims.Revision != input.Revision || claims.Action != input.Action ||
		claims.TargetNodeID != input.TargetNodeID || claims.ExpiresAt <= 0 {
		return notificationNodeIntentProof{}, notificationmodel.MemberNotificationMissing()
	}
	return notificationNodeIntentProof{claims: claims, payload: notificationmodel.ActionTokenPrefix + encoded, signature: digest}, nil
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
	if len(seed) != sha256.Size || !hmac.Equal(proof.signature, notificationmodel.NodeActionMAC(seed, proof.payload)) {
		return notificationmodel.MemberNotificationMissing()
	}
	return nil
}

func (s *Service) requireCurrentNotificationNodeIntent(ctx context.Context, access recordAccess, proof notificationNodeIntentProof) error {
	if !time.Unix(proof.claims.ExpiresAt, 0).After(time.Now()) {
		return notificationmodel.MemberNotificationMissing()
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

func (s *Service) enqueueRecordNodeIntent(ctx context.Context, actor workitembiz.Actor, projectID string, plan nodeIntentPlan) (workitembiz.RecordNodeIntentReceipt, error) {
	if !workitembiz.ConfigIdentifier.MatchString(plan.idempotencyKey) {
		return workitembiz.RecordNodeIntentReceipt{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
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
		return workitembiz.RecordNodeIntentReceipt{}, invalid("invalid_fields", "节点提交内容无效或超过大小限制")
	}
	digest := sha256.Sum256(raw)

	var receipt workitembiz.RecordNodeIntentReceipt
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
		receipt.AcceptedAt, receipt.ExpiresAt, err = writer.InsertNodeIntentTx(ctx, tx, workitemtx.NodeIntentRow{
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
			return writer.SupersedeSingleNodeConsentTx(ctx, tx, workitemmodel.NodeConsentSupersession{
				TenantID: actor.TenantID(), ProjectID: projectID, RecordID: plan.items[0].ID,
				NodeID: plan.items[0].NodeID, Attempt: plan.items[0].Attempt, ActorMemberID: actor.MemberID(), IntentID: id,
			})
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordNodeIntentReceipt{}, err
	}
	return receipt, nil
}

func authorizeNodeIntentWithdrawal(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) error {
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
func (s *Service) WithdrawRecordNodeIntent(ctx context.Context, actor workitembiz.Actor, projectID, id string) (workitembiz.RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return workitembiz.RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	if !workitembiz.ValidWorkItemID(id) {
		return workitembiz.RecordNodeIntentReceipt{}, invalid("invalid_identifier", "节点提交标识无效")
	}
	var receipt workitembiz.RecordNodeIntentReceipt
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := authorizeNodeIntentWithdrawal(ctx, tx, actor, projectID); err != nil {
			return err
		}
		var expiresAt sql.NullTime
		err := tx.QueryRowContext(ctx, `SELECT id::text,accepted_at,NULLIF(expires_at,'infinity'::timestamptz) FROM record_node_intents
        WHERE (tenant_id,project_id,id,actor_member_id)=($1,$2,$3,$4) FOR UPDATE`, actor.TenantID(), projectID, id, actor.MemberID()).
			Scan(&receipt.ID, &receipt.AcceptedAt, &expiresAt)
		receipt.ExpiresAt = expiresAt.Time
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
		return workitembiz.RecordNodeIntentReceipt{}, err
	}
	return receipt, nil
}

// DueNodeIntentCandidates reads a bounded candidate list in deterministic
// order. Selecting candidates does not claim rows.
func (s *Service) DueNodeIntentCandidates(ctx context.Context) ([]NodeIntentCandidate, error) {
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT i.tenant_id,i.project_id,i.id::text,i.actor_member_id FROM record_node_intents i
        WHERE i.state='pending' AND i.next_attempt_at <= statement_timestamp()
        AND NOT EXISTS (SELECT 1 FROM background_job_leases lease
			WHERE (lease.queue_kind,lease.tenant_id,lease.scope_id,lease.job_key)=('record_node_intent',i.tenant_id,i.project_id,i.id::text)
			AND (lease.blocked_at IS NOT NULL OR lease.available_at>statement_timestamp() OR lease.leased_until>statement_timestamp()))
        ORDER BY i.next_attempt_at,i.tenant_id,i.project_id,i.id LIMIT $1`, nodeIntentWorkerCandidateLimit)
	return scanRows(rows, err, func(row scanner) (NodeIntentCandidate, error) {
		var result NodeIntentCandidate
		candidate := &result.claim
		err := row.Scan(&candidate.tenantID, &candidate.projectID, &candidate.id, &candidate.memberID)
		return result, err
	})
}

// SettleNodeIntentFailureTx records a failed execution after its business
// transaction rolled back, without replaying the member command.
func (s *Service) SettleNodeIntentFailureTx(ctx context.Context, tx *sql.Tx, selected NodeIntentCandidate, store *jobs.Store, lease *jobs.Lease) error {
	job := nodeIntentJob{nodeIntentClaim: selected.claim}
	err := tx.QueryRowContext(ctx, `SELECT failures,expires_at='infinity'::timestamptz FROM record_node_intents
		WHERE (tenant_id,project_id,id,actor_member_id)=($1,$2,$3,$4) AND state='pending' FOR UPDATE`,
		job.tenantID, job.projectID, job.id, job.memberID).Scan(&job.failures, &job.durableConsent)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Complete(ctx, tx, lease)
	}
	if err != nil {
		return err
	}
	failure, err := store.FailTx(ctx, tx, lease, "node_intent_technical_failure")
	if err != nil {
		return err
	}
	state, code := "pending", "intent_technical_failure"
	if (failure.Blocked || job.failures+1 >= maxNodeIntentFailures) && !job.durableConsent {
		state, code = "blocked", "intent_technical_failure_limit"
	}
	return persistNodeIntentOutcome(ctx, tx, job, state, code, true)
}

// ApplyNodeIntentTx revalidates the submitting member and exact admission
// fences before applying a claimed job, writing the receipt in the same
// transaction. Technical errors may have a durable retry outcome.
func (s *Service) ApplyNodeIntentTx(ctx context.Context, tx *sql.Tx, selected NodeIntentCandidate, shared bool,
	executeBatch func([]workitembiz.NodeIntentStep) error,
) (processed bool, runErr error, txErr error) {
	candidate := selected.claim
	txErr = func() error {
		if err := lockNodeIntentWorkerScopes(ctx, tx, candidate, shared); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNodeIntentScopeBusy
			}
			return err
		}
		actor, err := memberActorForIntent(candidate)
		if err != nil {
			return err
		}
		access, revision, memberError := lockNodeActionMemberAccess(ctx, tx, actor, candidate.projectID, shared)
		var memberFence [sha256.Size]byte
		if memberError == nil {
			memberFence, memberError = access.nodeIntentMemberFence(ctx)
		}
		if memberError != nil && !nodeIntentDomainError(memberError) {
			return memberError
		}
		var rootsVisible bool
		if memberError == nil {
			rootsVisible, err = access.lockNodeIntentRoots(ctx, candidate.id, shared)
			if err != nil {
				return err
			}
		}
		job := nodeIntentJob{nodeIntentClaim: candidate}
		err = tx.QueryRowContext(ctx, `SELECT operation,project_config_revision,member_fence,item_count,failures,
            expires_at <= clock_timestamp(), expires_at = 'infinity'::timestamptz
        FROM record_node_intents
        WHERE (tenant_id,project_id,id,actor_member_id)=($1,$2,$3,$4)
            AND state='pending' AND next_attempt_at <= statement_timestamp()
        FOR UPDATE`, candidate.tenantID, candidate.projectID, candidate.id, candidate.memberID).
			Scan(&job.operation, &job.projectRevision, &job.memberFence, &job.itemCount, &job.failures, &job.expired, &job.durableConsent)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNodeIntentScopeBusy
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
		case !rootsVisible:
			state, code = "revoked", "record_not_found"
		default:
			state, code, runErr = s.applyClaimedNodeIntent(ctx, access, job, executeBatch)
			if state == "" {
				return runErr
			}
		}
		if err := persistNodeIntentOutcome(ctx, tx, job, state, code, runErr != nil); err != nil {
			return errors.Join(runErr, err)
		}
		if state == "revoked" && job.durableConsent {
			if err := writeRevokedConsentNotices(ctx, tx, s.notifications, job.tenantID, []string{job.memberID}); err != nil {
				return err
			}
		}
		processed = true
		return nil
	}()
	return processed, runErr, txErr
}

func memberActorForIntent(candidate nodeIntentClaim) (workitembiz.Actor, error) {
	subject, err := authz.NewMemberSubject(candidate.tenantID, candidate.memberID)
	if err != nil {
		return workitembiz.Actor{}, err
	}
	return workitembiz.Actor{Subject: subject, RequestID: candidate.id}, nil
}

func lockNodeIntentWorkerScopes(ctx context.Context, tx *sql.Tx, candidate nodeIntentClaim, shared bool) error {
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id=$1 FOR SHARE SKIP LOCKED`, candidate.tenantID).Scan(&id); err != nil {
		return err
	}
	if err := authzread.ShareMemberIdentities(ctx, tx, candidate.tenantID, candidate.memberID); err != nil {
		return err
	}
	if shared {
		return tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR SHARE SKIP LOCKED`,
			candidate.tenantID, candidate.projectID).Scan(&id)
	}
	return tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE SKIP LOCKED`,
		candidate.tenantID, candidate.projectID).Scan(&id)
}

func (s *Service) applyClaimedNodeIntent(ctx context.Context, access recordAccess, job nodeIntentJob,
	executeBatch func([]workitembiz.NodeIntentStep) error,
) (state, code string, technical error) {
	tx := access.tx
	if _, err := tx.ExecContext(ctx, `SAVEPOINT apply_node_intent`); err != nil {
		return "", "", err
	}
	steps, runErr := s.nodeIntentSteps(ctx, access, job)
	if runErr == nil {
		runErr = executeBatch(steps)
	}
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
		reason := problem.Code
		if reason == "" {
			reason = nodeSubmissionFailedCode
		}
		if err := persistNodeIntentOutcome(ctx, tx, peerErr.peer, "revoked", reason, false); err != nil {
			return "", "", err
		}
		if peerErr.peer.durableConsent {
			if err := writeRevokedConsentNotices(ctx, tx, s.notifications, peerErr.peer.tenantID, []string{peerErr.peer.memberID}); err != nil {
				return "", "", err
			}
		}
		return "pending", "node_intent_waiting_for_countersignatures", nil
	}
	if errors.As(runErr, &problem) && nodeIntentDomainError(problem) {
		if pendingNodeIntentCodes[problem.Code] {
			return "pending", problem.Code, nil
		}
		if problem.Code == "" {
			return "revoked", nodeSubmissionFailedCode, nil
		}
		return "revoked", problem.Code, nil
	}
	if job.failures+1 >= maxNodeIntentFailures && !job.durableConsent {
		return "blocked", "intent_technical_failure_limit", runErr
	}
	return "pending", "intent_technical_failure", runErr
}

func (s *Service) nodeIntentSteps(ctx context.Context, access recordAccess, job nodeIntentJob) ([]workitembiz.NodeIntentStep, error) {
	if access.tx == nil || access.actor.TenantID() != job.tenantID || access.actor.MemberID() != job.memberID || access.projectID != job.projectID {
		return nil, errors.New("node intent does not match its transaction authority")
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
		return nil, err
	}
	if len(items) != job.itemCount || len(items) == 0 {
		return nil, errors.New("node intent has incomplete item scope")
	}
	steps := make([]workitembiz.NodeIntentStep, 0, len(items))
	for _, item := range items {
		steps = append(steps, workitembiz.NodeIntentStep{
			Preview: func(attachments map[string]string) error {
				return s.previewNodeIntentStep(ctx, access, job, item, attachments)
			},
			Apply: func() error {
				return s.applyNodeIntentStep(ctx, access, job, item)
			},
		})
	}
	return steps, nil
}

func (s *Service) previewNodeIntentStep(ctx context.Context, access recordAccess, job nodeIntentJob, item nodeIntentItem, attachments map[string]string) error {
	prepared, err := s.prepareNodeIntentItem(ctx, access, job, item)
	if err != nil {
		return err
	}
	err = s.previewPreparedRecordNodeAction(ctx, prepared.access, prepared.action, attachments)
	if err != nil && prepared.winner.id != "" && prepared.winner.id != job.id {
		return nodeIntentPeerError{peer: prepared.winner, cause: err}
	}
	return err
}

func (s *Service) applyNodeIntentStep(ctx context.Context, access recordAccess, job nodeIntentJob, item nodeIntentItem) error {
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

// writeRevokedConsentNotices issues a recipient-only notice. The recipient
// might have lost access to the work item in the same transaction.
func writeRevokedConsentNotices(ctx context.Context, tx *sql.Tx, writer notificationtx.Writer, tenantID string, memberIDs []string) error {
	if len(memberIDs) == 0 {
		return nil
	}
	if writer.NotifyNodeConsentRevoked == nil {
		writer, _ = notificationtx.WriterFrom(ctx)
	}
	if writer.NotifyNodeConsentRevoked == nil {
		return nil
	}
	return writer.NotifyNodeConsentRevoked(ctx, tx, tenantID, memberIDs)
}

func countersignaturesMissing() error {
	return conflict("node_intent_waiting_for_countersignatures", "节点会签尚未满足")
}

func gatherNodeIntentConsents(ctx context.Context, primary admittedNodeIntent, item nodeIntentItem) ([]admittedNodeIntent, error) {
	eligible := slices.Sorted(maps.Keys(primary.admission.eligible))
	rows, err := primary.access.tx.QueryContext(ctx, `SELECT DISTINCT ON (intent.actor_member_id)
            intent.id::text,intent.actor_member_id,intent.project_config_revision,intent.member_fence,
            item.authorization_fence,item.input,intent.expires_at = 'infinity'::timestamptz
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
			&peer.item.fence, &raw, &peer.job.durableConsent)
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
	workitemmodel.ConfirmRecordNodeAttempt(attempt, actor.MemberID(), already, false, input, nil, nil, nil, nodeActionTime())
	return event
}

func nodeIntentDomainError(err error) bool {
	var problem *errs.Error
	return errors.As(err, &problem) && (problem.Status >= 400 && problem.Status < 500)
}

func persistNodeIntentOutcome(ctx context.Context, tx *sql.Tx, job nodeIntentJob, state, diagnostic string, technical bool) error {
	failures := 0
	delay := 30
	if job.durableConsent && diagnostic == "node_intent_waiting_for_countersignatures" {
		// New submissions check their peers immediately. Revisit a waiting
		// signature only to catch changes outside direct invalidation hooks.
		delay = 300
	}
	if technical {
		failures = min(maxNodeIntentFailures, job.failures+1)
		delay = min(120, 1<<min(failures, 7))
		if job.durableConsent && failures == maxNodeIntentFailures {
			// An execution outage cannot erase an otherwise valid vote.
			// Another participant can still finish the round on a fresh job.
			delay = 300
		}
	}
	return recordNodeIntentWriter{}.PersistNodeIntentOutcomeTx(ctx, tx, workitemmodel.NodeIntentOutcome{
		TenantID: job.tenantID, ProjectID: job.projectID, ID: job.id,
		State: state, Diagnostic: diagnostic, Failures: failures, DelaySeconds: delay,
	})
}

func clearNodeIntentPayload(ctx context.Context, tx *sql.Tx, claim nodeIntentClaim) error {
	return recordNodeIntentWriter{}.ClearNodeIntentPayloadTx(ctx, tx, claim.tenantID, claim.projectID, claim.id)
}

type nodeSubmissionDiagnostic struct {
	code    string
	message string
}

// Explicit allowlist of public submission codes so internal errors never cross the API boundary.
var nodeSubmissionDiagnostics = map[string]nodeSubmissionDiagnostic{
	"intent_expired":                                   {code: "intent_expired", message: "节点提交已过期，请刷新后重新提交"},
	"intent_authority_changed":                         {code: "node_intent_authority_changed", message: "节点提交授权已变化，请刷新后重新提交"},
	"node_intent_authority_changed":                    {code: "node_intent_authority_changed", message: "节点提交授权已变化，请刷新后重新提交"},
	"intent_technical_failure_limit":                   {code: nodeSubmissionFailedCode, message: "节点操作未能完成，请刷新后重试"},
	"withdrawn":                                        {code: "node_intent_withdrawn", message: "节点提交已撤回"},
	"superseded":                                       {code: "node_intent_superseded", message: "节点提交已被新的提交覆盖"},
	"role_removed":                                     {code: "node_role_required", message: "当前节点角色权限已变更，请刷新后重新提交"},
	"node_assignee_removed":                            {code: "node_assignee_required", message: "当前节点负责人已变更，请刷新后重新提交"},
	"node_returned":                                    {code: "node_returned", message: "节点已被退回，原提交已失效"},
	"workflow_migrated":                                {code: "workflow_migrated", message: "工作项流程已升级，原提交已失效"},
	"task_predecessors_incomplete":                     {code: "task_predecessors_incomplete", message: "前置任务完成后才能开始此任务"},
	"task_predecessors_incomplete_for_finish":          {code: "task_predecessors_incomplete_for_finish", message: "前置任务完成后才能完成此任务"},
	"plan_activity_predecessors_incomplete_for_start":  {code: "plan_activity_predecessors_incomplete_for_start", message: "前置活动完成后才能开始此任务"},
	"plan_activity_predecessors_incomplete_for_finish": {code: "plan_activity_predecessors_incomplete_for_finish", message: "前置活动完成后才能结束此活动"},
	"cross_space_flow_prerequisite_unmet":              {code: "cross_space_flow_prerequisite_unmet", message: "跨空间流程前置条件尚未满足"},
	"plan_deliverable_incomplete":                      {code: "plan_deliverable_incomplete", message: "请先完成要求的交付物"},
	"plan_deliverable_conclusion_unmet":                {code: "plan_deliverable_conclusion_unmet", message: "要求的交付物尚未给出符合要求的结论"},
	"review_issues_open":                               {code: "review_issues_open", message: "请先关闭节点中尚未处理完的评审问题"},
	"node_work_time_required":                          {code: "node_work_time_required", message: "完成此节点前须先登记本轮实际工时"},
	"transition_required_field":                        {code: "transition_required_field", message: "请填写流转表单的必填字段"},
	"node_intent_waiting_for_conclusion":               {code: "node_intent_waiting_for_conclusion", message: "节点结论尚未满足"},
	"node_intent_waiting_for_countersignatures":        {code: "node_intent_waiting_for_countersignatures", message: "节点会签尚未满足"},
	"node_values_requires_completion":                  {code: "node_values_requires_completion", message: "只可在完成节点的最后一次确认中提交表单"},
	"node_role_unassigned":                             {code: "node_role_unassigned", message: "会签节点的每个负责人角色须至少分配一名具有项目写权限的成员"},
	"node_assignee_unassigned":                         {code: "node_assignee_unassigned", message: "请先为会签节点分配至少一名有效负责人"},
	"node_intent_competing_finalizers":                 {code: "node_intent_competing_finalizers", message: "节点有多个完成表单提交"},
	"node_overall_conclusion_required":                 {code: "node_overall_conclusion_required", message: "请选择本节点的整体结论"},
	"record_not_found":                                 {code: "record_not_found", message: "工作项不存在或无法访问"},
	"project_not_found":                                {code: "project_not_found", message: "项目不存在或无法访问"},
	"project_read_only":                                {code: "project_read_only", message: "当前成员没有项目写权限"},
	"project_admin_required":                           {code: "project_admin_required", message: "需要项目管理员权限"},
	"node_not_found":                                   {code: "node_not_found", message: "节点不存在"},
	"node_not_active":                                  {code: "node_not_active", message: "只有进行中的节点可执行此操作"},
	"node_attempt_conflict":                            {code: "node_attempt_conflict", message: "节点已进入别的处理轮次，请刷新后重试"},
	"stale_revision":                                   {code: "stale_revision", message: "流程节点已更新，请刷新后重试"},
	"node_intent_profile_requires_project_admin":       {code: "node_intent_profile_requires_project_admin", message: "此工作项类型需要项目直属管理员提交节点操作"},
	"node_role_required":                               {code: "node_role_required", message: "当前成员没有此节点的操作权限"},
	"node_action_forbidden":                            {code: "node_action_forbidden", message: "当前成员无权执行此节点操作"},
	"transition_forbidden":                             {code: "transition_forbidden", message: "当前成员无权执行此节点操作"},
	"business_line_node_return_forbidden":              {code: "business_line_node_return_forbidden", message: "此退回影响限制节点，须具有业务线超级管理员权限"},
	"field_write_forbidden":                            {code: "field_write_forbidden", message: "没有修改部分字段的权限"},
	"invalid_member_reference":                         {code: "invalid_member_reference", message: "人员字段新引用的人员必须是当前项目的有效成员"},
	"invalid_attachment":                               {code: "invalid_attachment", message: "附件无效或已过期，请重新上传"},
	"invalid_fields":                                   {code: "invalid_fields", message: "提交的字段值无效"},
	"unknown_transition_field":                         {code: "unknown_transition_field", message: "请选择该流转表单中的字段"},
	"unexpected_transition_values":                     {code: "unexpected_transition_values", message: "当前流转未配置表单"},
	"invalid_node_conclusion":                          {code: "invalid_node_conclusion", message: "节点完成结论无效"},
	"node_conclusion_required":                         {code: "node_conclusion_required", message: "请选择本节点的个人完成结论"},
	"invalid_node_conclusion_comment":                  {code: "invalid_node_conclusion_comment", message: "完成意见无效"},
	"node_conclusion_comment_required":                 {code: "node_conclusion_comment_required", message: "请填写完成意见"},
	"invalid_node_overall_conclusion":                  {code: "invalid_node_overall_conclusion", message: "节点整体结论无效"},
	"invalid_node_return":                              {code: "invalid_node_return", message: "退回目标或原因无效"},
	"invalid_node_confirmation_override":               {code: "invalid_node_confirmation_override", message: "代为完成节点的原因无效"},
	"node_automatic_completion_required":               {code: "node_automatic_completion_required", message: "自动完成节点由系统处理，不可手动操作"},
	"record_archived":                                  {code: "record_archived", message: "工作项已归档，无法执行此操作"},
	"work_item_type_disabled":                          {code: "work_item_type_disabled", message: "工作项类型已停用，无法执行此操作"},
}

func publicNodeSubmissionOutcome(rawState, diagnosticCode string) (state, code, message string) {
	switch rawState {
	case "applied":
		return "applied", "", ""
	case "pending":
		if diagnosticCode == "" {
			return "pending", "", ""
		}
		if entry, ok := nodeSubmissionDiagnostics[diagnosticCode]; ok {
			return "pending", entry.code, entry.message
		}
		return "pending", nodeSubmissionRetryPendingCode, "节点操作暂时未能执行，系统将自动重试"
	default:
		if entry, ok := nodeSubmissionDiagnostics[diagnosticCode]; ok {
			return "rejected", entry.code, entry.message
		}
		return "rejected", nodeSubmissionFailedCode, "节点操作未能完成，请刷新后重试"
	}
}

type nodeSubmissionRow struct {
	nodeID      string
	receiptID   string
	action      string
	rawState    string
	diagnostic  string
	submittedAt time.Time
}

// projectRecordNodeLatestSubmissions attaches only the caller's latest submission
// for each node's current attempt, without leaking peer submissions or internal errors.
func projectRecordNodeLatestSubmissions(ctx context.Context, access recordAccess, recordID string, result *workitembiz.RecordNodeFlow) error {
	if access.actor.IsApplication() || access.actor.MemberID() == "" || len(result.Nodes) == 0 {
		return nil
	}
	nodeIDs := make([]string, 0, len(result.Nodes))
	attempts := make([]int, 0, len(result.Nodes))
	positions := make(map[string]int, len(result.Nodes))
	for i := range result.Nodes {
		node := &result.Nodes[i]
		if node.Attempt < 1 {
			continue
		}
		nodeIDs = append(nodeIDs, node.NodeID)
		attempts = append(attempts, node.Attempt)
		positions[node.NodeID] = i
	}
	if len(nodeIDs) == 0 {
		return nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT DISTINCT ON (item.node_id)
			item.node_id, intent.id::text, item.input->>'action', intent.state,
			COALESCE(intent.diagnostic_code, ''), intent.accepted_at
		FROM record_node_intent_items item
		JOIN record_node_intents intent
			ON (intent.tenant_id, intent.project_id, intent.id) = (item.tenant_id, item.project_id, item.intent_id)
		JOIN unnest($4::text[], $5::integer[]) AS current_node(node_id, attempt)
			ON (item.node_id, item.attempt) = (current_node.node_id, current_node.attempt)
		WHERE (item.tenant_id, item.project_id, item.record_id) = ($1, $2, $3)
			AND intent.actor_member_id = $6
		ORDER BY item.node_id, intent.accepted_at DESC, intent.id DESC`,
		access.actor.TenantID(), access.projectID, recordID, nodeIDs, attempts, access.actor.MemberID())
	items, err := scanRows(rows, err, func(row scanner) (nodeSubmissionRow, error) {
		var entry nodeSubmissionRow
		err := row.Scan(&entry.nodeID, &entry.receiptID, &entry.action, &entry.rawState, &entry.diagnostic, &entry.submittedAt)
		return entry, err
	})
	if err != nil {
		return err
	}
	for _, item := range items {
		index, ok := positions[item.nodeID]
		if !ok {
			continue
		}
		state, code, message := publicNodeSubmissionOutcome(item.rawState, item.diagnostic)
		result.Nodes[index].Submission = &configmodel.RecordNodeSubmission{
			ReceiptID:   item.receiptID,
			Action:      item.action,
			State:       state,
			Code:        code,
			Message:     message,
			SubmittedAt: item.submittedAt.UTC(),
		}
	}
	return nil
}
