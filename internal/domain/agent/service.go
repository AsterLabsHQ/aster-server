// Package agent manages tenant-scoped runtime credentials and agent configuration.
package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzread"
	"ones.local/backend/internal/notificationkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/jobs"
	"ones.local/backend/internal/platform/validate"
)

type Service struct {
	writer        ToolWriter
	tx            *platformdb.TxManager
	leases        *jobs.Store
	notifications notificationkit.Writer
	policy        RuntimePolicy
	reader        ToolReader
}

func NewService(tx *platformdb.TxManager) *Service {
	return &Service{tx: tx, leases: jobs.NewStore(tx.DB(), jobs.Policy{}), policy: RuntimePolicy{OfflineAfter: 45 * time.Second, PollRetrySeconds: 5}}
}

type RuntimePolicy struct {
	OfflineAfter     time.Duration
	PollRetrySeconds int
}

func (s Service) WithRuntimePolicy(policy RuntimePolicy) *Service {
	// Leave room for at least three whole-second machine heartbeats.
	if policy.OfflineAfter >= 3*time.Second {
		s.policy.OfflineAfter = policy.OfflineAfter
	}
	if policy.PollRetrySeconds > 0 {
		s.policy.PollRetrySeconds = policy.PollRetrySeconds
	}
	return &s
}

func (s *Service) PollRetrySeconds() int { return s.policy.PollRetrySeconds }

func (s *Service) heartbeatSeconds() int {
	return min(15, int(s.policy.OfflineAfter/(3*time.Second)))
}

func (s Service) WithNotifications(writer notificationkit.Writer) *Service {
	s.notifications = writer
	return &s
}

// Command carries server-resolved coordinates. HTTP management commands require
// a browser session and CSRF proof before they enter the domain.
type Command struct {
	Subject        authz.Subject
	RequestID      string
	IdempotencyKey string
}

// Result is the complete set of fields safe to keep in a receipt or audit.
// Never persist the HTTP response, credentials or configuration body here.
type Result struct {
	ID        string     `json:"id"`
	Revision  int64      `json:"revision"`
	KeyEpoch  int64      `json:"keyEpoch,omitempty"`
	Version   int64      `json:"version,omitempty"`
	Digest    string     `json:"digest,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
}

func revisionConflict() error {
	return errs.Conflict("revision_conflict", "配置版本已变化，请刷新后重试")
}

func requireAdmin(ctx context.Context, tx *sql.Tx, subject authz.Subject, write bool) error {
	denied := errs.Forbidden(errs.CodeTenantAdminRequired, "需要有效的人类组织管理员身份")
	scope, err := authz.NewTenantContext(tx, subject, subject.TenantID(), "tenant.manage")
	if err != nil {
		return denied
	}
	tenantID, memberID := scope.TenantID(), subject.MemberID()
	if write {
		// Match the existing directory → member → account → role lock order.
		if _, err := tx.ExecContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR SHARE`, tenantID); err != nil {
			return err
		}
		if err := authzread.ShareMemberIdentities(ctx, tx, tenantID, memberID); err != nil {
			return err
		}
		var locked string
		err := tx.QueryRowContext(ctx, `SELECT member_id FROM tenant_admins
			WHERE tenant_id = $1 AND member_id = $2 FOR SHARE`, tenantID, memberID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return denied
		}
		if err != nil {
			return err
		}
	}
	var allowed bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id,m.id)=(a.tenant_id,a.member_id)
		JOIN users u ON u.id=m.user_id
		WHERE a.tenant_id=$1 AND a.member_id=$2 AND a.role IN ('owner','admin')
			AND m.kind='human' AND m.status='active' AND u.status='active'
	)`, tenantID, memberID).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return denied
	}
	return nil
}

func (s *Service) read(ctx context.Context, subject authz.Subject, load func(*sql.Tx) error) error {
	return s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireAdmin(ctx, tx, subject, false); err != nil {
			return err
		}
		return load(tx)
	})
}

// write serializes retries on one command key. Reauthorization also applies to
// replays. Only the first successful execution writes a receipt and an audit.
func (s *Service) write(ctx context.Context, cmd Command, operation, scope string, input any, mutate func(*sql.Tx) (Result, error)) (Result, bool, error) {
	if !validate.ConfigIdentifier(cmd.IdempotencyKey) {
		return Result{}, false, errs.Invalid("invalid_idempotency_key", "请提供有效的幂等键")
	}
	if !validate.ConfigIdentifier(cmd.RequestID) || configCredential.MatchString(cmd.RequestID) {
		return Result{}, false, errs.Invalid("invalid_request_id", "请求标识无效")
	}
	body, err := json.Marshal(input)
	if err != nil {
		return Result{}, false, err
	}
	hash := sha256.Sum256(body)
	tenantID, memberID := cmd.Subject.TenantID(), cmd.Subject.MemberID()
	principal := "member:" + memberID
	// The key is opaque client input. Only a fingerprint belongs in storage.
	keyHash := sha256.Sum256([]byte(cmd.IdempotencyKey))
	key := hex.EncodeToString(keyHash[:])
	lock := sha256.Sum256([]byte(strings.Join([]string{"agent", tenantID, principal, scope, operation, key}, "\x00")))
	var result Result
	var replay bool
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(binary.BigEndian.Uint64(lock[:8]))); err != nil {
			return err
		}
		if err := requireAdmin(ctx, tx, cmd.Subject, true); err != nil {
			return err
		}
		var previous, outcome []byte
		err := tx.QueryRowContext(ctx, `SELECT request_hash,outcome FROM agent_receipts
			WHERE (tenant_id,principal,scope,operation,request_key)=($1,$2,$3,$4,$5)`,
			tenantID, principal, scope, operation, key).Scan(&previous, &outcome)
		if err == nil {
			if !bytes.Equal(previous, hash[:]) {
				return errs.Conflict("idempotency_conflict", "该幂等键已用于不同的请求")
			}
			replay = true
			return json.Unmarshal(outcome, &result)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		result, err = mutate(tx)
		if err != nil {
			return err
		}
		outcome, err = json.Marshal(result)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO agent_receipts
			(tenant_id,principal,scope,operation,request_key,request_hash,outcome)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, tenantID, principal, scope, operation, key, hash[:], outcome); err != nil {
			return err
		}
		auditID, err := platformid.NewString()
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_audits
			(tenant_id,id,actor_kind,actor_id,operation,request_id,target)
			VALUES ($1,$2,'member',$3,$4,$5,$6)`, tenantID, auditID, memberID, operation, cmd.RequestID, outcome)
		return err
	})
	if err != nil {
		return Result{}, false, err
	}
	return result, replay, nil
}
