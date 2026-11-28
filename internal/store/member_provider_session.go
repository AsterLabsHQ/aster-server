package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"strings"
	"unicode"
	"unicode/utf8"
)

func validMemberProviderSessionClaim(value string) bool {
	return len(value) > 0 && len(value) <= 512 && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func memberProviderSessionScope(issuer string, provider MemberSessionProvider) ([32]byte, bool) {
	if !validMemberOIDCIssuer(issuer) || !validMemberProviderSessionClaim(provider.ClientID) || !validMemberProviderSessionClaim(provider.SessionID) {
		return [32]byte{}, false
	}
	// Length prefixes keep different issuer, client and session tuples distinct before hashing.
	var encoded []byte
	for _, value := range []string{issuer, provider.ClientID, provider.SessionID} {
		encoded = binary.BigEndian.AppendUint32(encoded, uint32(len(value)))
		encoded = append(encoded, value...)
	}
	return sha256.Sum256(encoded), true
}

func lockMemberProviderSession(ctx context.Context, tx *sql.Tx, scope [32]byte) error {
	const memberProviderSessionLockNamespace = 20261130
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1::integer, $2::integer)`,
		memberProviderSessionLockNamespace, int32(binary.BigEndian.Uint32(scope[:4])))
	return err
}

// RevokeMemberProviderSession records an already verified logout and revokes its matching local sessions.
func (s *Store) RevokeMemberProviderSession(ctx context.Context, issuer string, provider MemberSessionProvider, subject string) error {
	scope, ok := memberProviderSessionScope(issuer, provider)
	if !ok || subject != "" && validateMemberOIDCIdentity(issuer, subject) != nil {
		return invalid("invalid_member_provider_logout", "OIDC 提供方会话标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockMemberProviderSession(ctx, tx, scope); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO member_oidc_session_revocations (provider_session_scope, subject)
		VALUES ($1, $2) ON CONFLICT (provider_session_scope, subject) DO NOTHING`, scope[:], subject); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE member_sessions SET revoked_at = clock_timestamp()
		WHERE provider_session_scope = $1 AND issuer = $2 AND provider_client_id = $3
		AND ($4 = '' OR subject = $4) AND revoked_at IS NULL`, scope[:], issuer, provider.ClientID, subject); err != nil {
		return err
	}
	return tx.Commit()
}
