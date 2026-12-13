package identity

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

func invalidAccountContact() error {
	return invalid("invalid_account_contact", "请输入有效邮箱或 E.164 手机号")
}

// OperatorPersonalPasswordSetup rotates the outstanding setup link for a verified personal account.
func (s *Service) OperatorPersonalPasswordSetup(ctx context.Context, kind, contact string) (identitybiz.PasswordSetup, error) {
	contact, ok := identitybiz.NormalizeContact(kind, contact)
	if !ok {
		return identitybiz.PasswordSetup{}, invalidAccountContact()
	}
	var result identitybiz.PasswordSetup
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		userID, err := lockPersonalAccountByContact(ctx, tx, kind, contact)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("personal_account_not_found", "没有找到该联系方式对应的个人账号")
		}
		if err != nil {
			return err
		}
		result, err = issueOperatorPersonalSetup(ctx, tx, userID, contact)
		return err
	})
	if err != nil {
		return identitybiz.PasswordSetup{}, err
	}
	return result, nil
}

// SetAccountContact registers an operator-verified login contact for an active personal account.
func (s *Service) SetAccountContact(ctx context.Context, userID uuid.UUID, kind, contact string) error {
	contact, ok := identitybiz.NormalizeContact(kind, contact)
	if !ok {
		return invalidAccountContact()
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockOperatorContact(ctx, tx, kind, contact); err != nil {
			return err
		}
		var personal bool
		err := tx.QueryRowContext(ctx, `SELECT managed_by_tenant_id IS NULL
			FROM users WHERE id=$1 AND status='active' FOR NO KEY UPDATE`, userID).Scan(&personal)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !personal) {
			return missing("personal_account_not_found", "没有找到该个人账号")
		}
		if err != nil {
			return err
		}
		return insertVerifiedAccountContact(ctx, tx, userID, kind, contact)
	})
}

func lockOperatorContact(ctx context.Context, tx *sql.Tx, kind, contact string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(20261213,hashtext($1))`, kind+":"+contact)
	return err
}

func lockPersonalAccountByContact(ctx context.Context, tx *sql.Tx, kind, contact string) (uuid.UUID, error) {
	var userID uuid.UUID
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT u.id,u.status='active' FROM account_contacts c
		JOIN users u ON u.id=c.user_id
		WHERE (c.kind,c.normalized_value)=($1,$2) AND u.managed_by_tenant_id IS NULL
		FOR NO KEY UPDATE OF u`, kind, contact).Scan(&userID, &active)
	if err == nil && !active {
		return uuid.Nil, conflict("account_inactive", "该个人账号未启用")
	}
	return userID, err
}

func findOrCreateOperatorAccount(ctx context.Context, tx *sql.Tx, email, name string) (uuid.UUID, bool, error) {
	if err := lockOperatorContact(ctx, tx, "email", email); err != nil {
		return uuid.Nil, false, err
	}
	userID, err := lockPersonalAccountByContact(ctx, tx, "email", email)
	if !errors.Is(err, sql.ErrNoRows) {
		return userID, false, err
	}
	userID, err = platformid.NewUUIDv7()
	if err != nil {
		return uuid.Nil, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO users (id,name,creation_source) VALUES ($1,$2,'operator')`, userID, name); err != nil {
		return uuid.Nil, false, err
	}
	if err := insertVerifiedAccountContact(ctx, tx, userID, "email", email); err != nil {
		return uuid.Nil, false, err
	}
	return userID, true, nil
}

func insertVerifiedAccountContact(ctx context.Context, tx *sql.Tx, userID uuid.UUID, kind, contact string) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO account_contacts (user_id,kind,normalized_value,verified_at)
		VALUES ($1,$2,$3,statement_timestamp())
		ON CONFLICT (kind,normalized_value) DO UPDATE SET verified_at=account_contacts.verified_at
		WHERE account_contacts.user_id=excluded.user_id`, userID, kind, contact)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return conflict("account_contact_taken", "该联系方式已被使用")
	}
	return err
}

func issueOperatorPersonalSetup(ctx context.Context, tx *sql.Tx, userID uuid.UUID, login string) (identitybiz.PasswordSetup, error) {
	if _, err := tx.ExecContext(ctx, `INSERT INTO account_passwords (user_id) VALUES ($1) ON CONFLICT DO NOTHING`, userID); err != nil {
		return identitybiz.PasswordSetup{}, err
	}
	setup, err := issuePasswordSetup(ctx, tx, userID, "", "", "")
	if err != nil {
		return identitybiz.PasswordSetup{}, err
	}
	if err := appendAccountPasswordAudit(ctx, tx, userID, "password_setup_issued"); err != nil {
		return identitybiz.PasswordSetup{}, err
	}
	setup.Login = login
	return setup, nil
}
