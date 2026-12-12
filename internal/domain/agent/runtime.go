package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/validate"
)

type IssueInput struct {
	Name string `json:"name"`
}

type Runtime struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Revision  int64      `json:"revision"`
	KeyEpoch  int64      `json:"keyEpoch"`
	ExpiresAt time.Time  `json:"expiresAt"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
}

// IssuedRuntime carries the one-time credential only after a successful commit.
type IssuedRuntime struct {
	Result
	Token string `json:"token"`
}

const runtimeTokenPrefix = "art1_"

func newRuntimeToken(runtimeID string) (string, [sha256.Size]byte) {
	var secret [32]byte
	rand.Read(secret[:])
	token := runtimeTokenPrefix + runtimeID + "." + base64.RawURLEncoding.EncodeToString(secret[:])
	return token, sha256.Sum256([]byte(token))
}

func runtimeTokenID(token string) (string, bool) {
	if len(token) != len(runtimeTokenPrefix)+36+1+base64.RawURLEncoding.EncodedLen(32) {
		return "", false
	}
	raw, ok := strings.CutPrefix(token, runtimeTokenPrefix)
	runtimeID, encoded, found := strings.Cut(raw, ".")
	if !ok || !found || !id.IsValidUUIDv7(runtimeID) {
		return "", false
	}
	secret, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(secret) != 32 {
		return "", false
	}
	return runtimeID, true
}

// ResolveRuntimeToken authenticates against the current row on every request.
// Control operations must recheck the returned epoch under their own row lock.
func (s *Service) ResolveRuntimeToken(ctx context.Context, tenantID, token string) (authz.Subject, int64, error) {
	invalid := errs.Unauthorized(errs.CodeUnauthenticated, "运行时凭据无效或已过期")
	runtimeID, ok := runtimeTokenID(token)
	if !ok || !validate.ConfigIdentifier(tenantID) {
		return authz.Subject{}, 0, invalid
	}
	db := s.tx.DB()
	if db == nil {
		return authz.Subject{}, 0, platformdb.ErrNilDB
	}
	var stored []byte
	var epoch int64
	err := db.QueryRowContext(ctx, `SELECT key_digest, key_epoch FROM agent_runtimes
		WHERE tenant_id = $1 AND id = $2 AND revoked_at IS NULL AND expires_at > clock_timestamp()`,
		tenantID, runtimeID).Scan(&stored, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return authz.Subject{}, 0, invalid
	}
	if err != nil {
		return authz.Subject{}, 0, err
	}
	given := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(given[:], stored) != 1 || epoch < 1 {
		return authz.Subject{}, 0, invalid
	}
	subject, err := authz.NewRuntimeSubject(tenantID, runtimeID)
	if err != nil {
		return authz.Subject{}, 0, invalid
	}
	return subject, epoch, nil
}

func issuedRuntime(result Result, token string, replay bool, err error) (IssuedRuntime, error) {
	if err != nil {
		return IssuedRuntime{}, err
	}
	if replay {
		return IssuedRuntime{}, errs.Conflict("secret_already_issued", "凭据仅签发时显示一次，遗失后请轮换").WithDetails(result)
	}
	return IssuedRuntime{Result: result, Token: token}, nil
}

func (s *Service) IssueRuntime(ctx context.Context, cmd Command, input IssueInput) (IssuedRuntime, error) {
	if !validate.StrictConfigText(input.Name, 120) || input.Name != strings.TrimSpace(input.Name) || !safeConfigText(input.Name) {
		return IssuedRuntime{}, errs.Invalid("invalid_agent_runtime_name", "运行时名称须为 1 至 120 字且不得包含凭据")
	}
	var token string
	result, replay, err := s.write(ctx, cmd, "agent_runtime.issue", "runtimes", input, func(tx *sql.Tx) (Result, error) {
		runtimeID, err := id.NewString()
		if err != nil {
			return Result{}, err
		}
		var digest [sha256.Size]byte
		token, digest = newRuntimeToken(runtimeID)
		return scanRuntimeResult(tx.QueryRowContext(ctx, `INSERT INTO agent_runtimes (tenant_id, id, name, key_digest, expires_at)
			VALUES ($1, $2, $3, $4, clock_timestamp() + interval '720 hours')
			RETURNING `+runtimeResultColumns, cmd.Subject.TenantID(), runtimeID, input.Name, digest[:]))
	})
	return issuedRuntime(result, token, replay, err)
}

const runtimeResultColumns = `id, revision, key_epoch, expires_at, revoked_at`

func runtimeNotFound() error {
	return errs.Concealed("agent_runtime_not_found", "运行时不存在或无法访问")
}

func scanRuntimeResult(row platformdb.RowScanner) (Result, error) {
	var r Result
	err := row.Scan(&r.ID, &r.Revision, &r.KeyEpoch, &r.ExpiresAt, &r.RevokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, runtimeNotFound()
	}
	if err != nil {
		return Result{}, err
	}
	*r.ExpiresAt = r.ExpiresAt.UTC()
	if r.RevokedAt != nil {
		*r.RevokedAt = r.RevokedAt.UTC()
	}
	return r, nil
}

func lockRuntime(ctx context.Context, tx *sql.Tx, tenantID, runtimeID string, expectedRevision int64) (Result, error) {
	r, err := scanRuntimeResult(tx.QueryRowContext(ctx, `SELECT `+runtimeResultColumns+` FROM agent_runtimes
		WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, runtimeID))
	if err != nil {
		return Result{}, err
	}
	if r.Revision != expectedRevision {
		return Result{}, revisionConflict()
	}
	return r, nil
}

func validateRuntimeChange(runtimeID string, expectedRevision int64) error {
	if !id.IsValidUUIDv7(runtimeID) {
		return runtimeNotFound()
	}
	if expectedRevision < 1 {
		return errs.Invalid(errs.CodeInvalidRevision, "请提供正整数运行时版本号")
	}
	return nil
}

func (s *Service) RotateRuntime(ctx context.Context, cmd Command, runtimeID string, expectedRevision int64) (IssuedRuntime, error) {
	if err := validateRuntimeChange(runtimeID, expectedRevision); err != nil {
		return IssuedRuntime{}, err
	}
	var token string
	tenantID := cmd.Subject.TenantID()
	result, replay, err := s.write(ctx, cmd, "agent_runtime.rotate", runtimeID, expectedRevision, func(tx *sql.Tx) (Result, error) {
		current, err := lockRuntime(ctx, tx, tenantID, runtimeID, expectedRevision)
		if err != nil {
			return Result{}, err
		}
		if current.RevokedAt != nil {
			return Result{}, errs.Conflict("agent_runtime_revoked", "已吊销的运行时无法轮换凭据")
		}
		// An expired D must not resurrect queued work by rotating before
		// the next cleanup pass. Compare with database time under the lock.
		var expired bool
		if err = tx.QueryRowContext(ctx, `SELECT $1::timestamptz <= clock_timestamp()`, current.ExpiresAt).Scan(&expired); err != nil {
			return Result{}, err
		}
		if err = s.cancelRuntimeRuns(ctx, tx, tenantID, runtimeID, expired); err != nil {
			return Result{}, err
		}
		var digest [sha256.Size]byte
		token, digest = newRuntimeToken(runtimeID)
		return scanRuntimeResult(tx.QueryRowContext(ctx, `UPDATE agent_runtimes SET key_digest = $3,
			revision = revision + 1, key_epoch = key_epoch + 1, expires_at = clock_timestamp() + interval '720 hours',
			instance_id = NULL, last_seen_at = NULL, capabilities = '{}', heartbeat_keys = '[]'
			WHERE tenant_id = $1 AND id = $2 RETURNING `+runtimeResultColumns, tenantID, runtimeID, digest[:]))
	})
	return issuedRuntime(result, token, replay, err)
}

func (s *Service) RevokeRuntime(ctx context.Context, cmd Command, runtimeID string, expectedRevision int64) (Result, error) {
	if err := validateRuntimeChange(runtimeID, expectedRevision); err != nil {
		return Result{}, err
	}
	tenantID := cmd.Subject.TenantID()
	result, _, err := s.write(ctx, cmd, "agent_runtime.revoke", runtimeID, expectedRevision, func(tx *sql.Tx) (Result, error) {
		current, err := lockRuntime(ctx, tx, tenantID, runtimeID, expectedRevision)
		if err != nil || current.RevokedAt != nil {
			return current, err
		}
		if err = s.cancelRuntimeRuns(ctx, tx, tenantID, runtimeID, true); err != nil {
			return Result{}, err
		}
		return scanRuntimeResult(tx.QueryRowContext(ctx, `UPDATE agent_runtimes SET revoked_at = clock_timestamp(),
			revision = revision + 1, key_epoch = key_epoch + 1,
			instance_id = NULL, last_seen_at = NULL, capabilities = '{}', heartbeat_keys = '[]'
			WHERE tenant_id = $1 AND id = $2 RETURNING `+runtimeResultColumns, tenantID, runtimeID))
	})
	return result, err
}

func scanRuntime(row platformdb.RowScanner) (Runtime, error) {
	var r Runtime
	err := row.Scan(&r.ID, &r.Revision, &r.KeyEpoch, &r.ExpiresAt, &r.RevokedAt, &r.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return Runtime{}, runtimeNotFound()
	}
	if err != nil {
		return Runtime{}, err
	}
	r.ExpiresAt = r.ExpiresAt.UTC()
	if r.RevokedAt != nil {
		*r.RevokedAt = r.RevokedAt.UTC()
	}
	return r, nil
}

func (s *Service) Runtime(ctx context.Context, subject authz.Subject, runtimeID string) (Runtime, error) {
	if !id.IsValidUUIDv7(runtimeID) {
		return Runtime{}, runtimeNotFound()
	}
	var result Runtime
	err := s.read(ctx, subject, func(tx *sql.Tx) error {
		var err error
		result, err = scanRuntime(tx.QueryRowContext(ctx, `SELECT `+runtimeResultColumns+`, name FROM agent_runtimes
			WHERE tenant_id = $1 AND id = $2`, subject.TenantID(), runtimeID))
		return err
	})
	return result, err
}

func (s *Service) ListRuntimes(ctx context.Context, subject authz.Subject) ([]Runtime, error) {
	var result []Runtime
	err := s.read(ctx, subject, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+runtimeResultColumns+`, name FROM agent_runtimes
			WHERE tenant_id = $1 ORDER BY id DESC`, subject.TenantID())
		if err != nil {
			return err
		}
		result, err = platformdb.ScanRows(rows, scanRuntime)
		return err
	})
	return result, err
}
