package store

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

const memberOIDCIdentityLockNamespace = 20261129

func validMemberOIDCIssuer(issuer string) bool {
	if len(issuer) == 0 || len(issuer) > 2048 || strings.Contains(issuer, "#") || strings.IndexFunc(issuer, unicode.IsSpace) >= 0 {
		return false
	}
	parsed, err := url.Parse(issuer)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	host := parsed.Hostname()
	return parsed.Scheme == "http" && (strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback())
}

func validateMemberOIDCIdentity(issuer, subject string) error {
	if !validMemberOIDCIssuer(issuer) || len(subject) == 0 || len(subject) > 255 ||
		strings.IndexFunc(subject, func(r rune) bool { return r < 0x20 || r > 0x7e }) >= 0 {
		return invalid("invalid_member_oidc_identity", "OIDC 签发者或主体标识无效")
	}
	return nil
}

// BindMemberOIDC is a trusted operator command. It binds an explicit issuer/subject pair to the existing global user.
func (s *Store) BindMemberOIDC(ctx context.Context, tenantID, memberID, issuer, subject string) error {
	if err := validateMemberOIDCIdentity(issuer, subject); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockMemberOIDCIdentity(ctx, tx, issuer, subject); err != nil {
		return err
	}
	if err := bindMemberOIDC(ctx, tx, tenantID, memberID, issuer, subject); err != nil {
		return err
	}
	return tx.Commit()
}

// Take the identity lock before looking up the global account or locking a member row.
func lockMemberOIDCIdentity(ctx context.Context, tx *sql.Tx, issuer, subject string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1::integer,
		hashtext(jsonb_build_array($2::text,$3::text)::text))`, memberOIDCIdentityLockNamespace, issuer, subject)
	return err
}

func bindMemberOIDC(ctx context.Context, tx *sql.Tx, tenantID, memberID, issuer, subject string) error {
	var userID uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE tenant_id = $1 AND id = $2
		AND kind = 'human' AND disabled_at IS NULL FOR UPDATE`, tenantID, memberID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return missing("tenant_member_not_found", "启用的租户成员不存在")
	}
	if err != nil {
		return err
	}
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID).Scan(&status); err != nil {
		return err
	}
	if status != "active" {
		return conflict("member_account_inactive", "该成员的全局账号未启用")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO member_oidc_identities (issuer, subject, user_id) VALUES ($1, $2, $3)
		ON CONFLICT (issuer, subject) DO NOTHING`, issuer, subject, userID)
	if err != nil {
		return err
	}
	var boundUser uuid.UUID
	var revoked bool
	err = tx.QueryRowContext(ctx, `SELECT user_id, revoked_at IS NOT NULL FROM member_oidc_identities
		WHERE (issuer, subject) = ($1, $2) FOR NO KEY UPDATE`, issuer, subject).Scan(&boundUser, &revoked)
	if err != nil {
		return err
	}
	if boundUser != userID {
		return conflict("member_identity_conflict", "该 OIDC 身份已绑定到其他用户")
	}
	if revoked {
		return conflict("member_identity_revoked", "该 OIDC 身份已撤销")
	}
	return nil
}
