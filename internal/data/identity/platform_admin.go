package identity

import (
	"context"
	"database/sql"
	"strings"

	"github.com/google/uuid"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

// CreatedPlatformAdmin carries an initial setup invitation only when the personal account is new.
type CreatedPlatformAdmin struct {
	UserID uuid.UUID
	Setup  identitybiz.PasswordSetup
}

// CreatePlatformAdmin assigns platform authority to a personal account identified by verified email.
func (s *Service) CreatePlatformAdmin(ctx context.Context, email, name string) (CreatedPlatformAdmin, error) {
	email, ok := identitybiz.NormalizeContact("email", email)
	if !ok {
		return CreatedPlatformAdmin{}, invalidAccountContact()
	}
	name = strings.TrimSpace(name)
	if !configText(name, 120) {
		return CreatedPlatformAdmin{}, invalid("invalid_account_name", "账号姓名不能为空，且不超过 120 个字符")
	}
	var result CreatedPlatformAdmin
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		userID, created, err := findOrCreateOperatorAccount(ctx, tx, email, name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO platform_admins (user_id) VALUES ($1) ON CONFLICT DO NOTHING`, userID); err != nil {
			return err
		}
		result.UserID = userID
		if created {
			result.Setup, err = issueOperatorPersonalSetup(ctx, tx, userID, email)
		}
		return err
	})
	if err != nil {
		return CreatedPlatformAdmin{}, err
	}
	return result, nil
}
