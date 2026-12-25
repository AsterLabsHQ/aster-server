package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

const (
	codeSignInMethodDisabled = "sign_in_method_disabled"

	platformSettingsSQL = `SELECT registration_open, organization_creation, array_to_json(allowed_methods), revision
		FROM platform_settings WHERE singleton`
)

func signInMethodDisabled() error {
	return errs.Forbidden(codeSignInMethodDisabled, "当前登录方式已停用")
}

func stalePlatformSettings() error {
	return conflict("stale_platform_settings", "平台设置已更新，请刷新后重试")
}

func invalidPlatformSettings(message string) error {
	return invalid("invalid_platform_settings", message)
}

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

func defaultPlatformSettings(singleAddress bool) identitybiz.PlatformSettings {
	settings := identitybiz.PlatformSettings{
		RegistrationOpen:     !singleAddress,
		OrganizationCreation: identitybiz.OrganizationCreationAnyAccount,
		AllowedMethods: []string{
			identitybiz.SignInMethodPassword,
			identitybiz.SignInMethodCode,
			identitybiz.SignInMethodSSO,
		},
		Revision: 0,
	}
	if singleAddress {
		settings.OrganizationCreation = identitybiz.OrganizationCreationPlatformAdmin
	}
	return settings
}

func scanPlatformSettings(row *sql.Row, singleAddress bool) (identitybiz.PlatformSettings, error) {
	var settings identitybiz.PlatformSettings
	var rawMethods []byte
	err := row.Scan(&settings.RegistrationOpen, &settings.OrganizationCreation, &rawMethods, &settings.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultPlatformSettings(singleAddress), nil
	}
	if err != nil {
		return identitybiz.PlatformSettings{}, err
	}
	if err := json.Unmarshal(rawMethods, &settings.AllowedMethods); err != nil {
		return identitybiz.PlatformSettings{}, err
	}
	settings.AllowedMethods = sliceOrEmpty(settings.AllowedMethods)
	return settings, nil
}

func loadPlatformSettingsTx(ctx context.Context, tx *sql.Tx, singleAddress bool) (identitybiz.PlatformSettings, error) {
	return scanPlatformSettings(tx.QueryRowContext(ctx, platformSettingsSQL), singleAddress)
}

func loadPlatformSettingsForShareTx(ctx context.Context, tx *sql.Tx, singleAddress bool) (identitybiz.PlatformSettings, error) {
	return scanPlatformSettings(tx.QueryRowContext(ctx, platformSettingsSQL+` FOR SHARE`), singleAddress)
}

func requirePlatformMethodAllowedTx(ctx context.Context, tx *sql.Tx, method string) error {
	settings, err := loadPlatformSettingsForShareTx(ctx, tx, false)
	if err != nil {
		return err
	}
	if !slices.Contains(settings.AllowedMethods, method) {
		return signInMethodDisabled()
	}
	return nil
}

func (s *Service) requirePlatformMethodAllowed(ctx context.Context, method string) error {
	settings, err := scanPlatformSettings(s.tx.DB().QueryRowContext(ctx, platformSettingsSQL), false)
	if err != nil {
		return err
	}
	if !slices.Contains(settings.AllowedMethods, method) {
		return signInMethodDisabled()
	}
	return nil
}

func normalizePlatformSettingsInput(input identitybiz.PlatformSettings) (identitybiz.PlatformSettings, error) {
	if input.Revision < 0 {
		return identitybiz.PlatformSettings{}, invalidPlatformSettings("平台设置版本号无效")
	}
	if input.OrganizationCreation != identitybiz.OrganizationCreationAnyAccount &&
		input.OrganizationCreation != identitybiz.OrganizationCreationPlatformAdmin {
		return identitybiz.PlatformSettings{}, invalidPlatformSettings("组织创建策略须为 any_account 或 platform_admin")
	}
	var hasPassword, hasCode, hasSSO bool
	for _, method := range input.AllowedMethods {
		switch method {
		case identitybiz.SignInMethodPassword:
			if hasPassword {
				return identitybiz.PlatformSettings{}, invalidPlatformSettings("允许的登录方式不能重复")
			}
			hasPassword = true
		case identitybiz.SignInMethodCode:
			if hasCode {
				return identitybiz.PlatformSettings{}, invalidPlatformSettings("允许的登录方式不能重复")
			}
			hasCode = true
		case identitybiz.SignInMethodSSO:
			if hasSSO {
				return identitybiz.PlatformSettings{}, invalidPlatformSettings("允许的登录方式不能重复")
			}
			hasSSO = true
		default:
			return identitybiz.PlatformSettings{}, invalidPlatformSettings("允许的登录方式只能包含 password、code 或 sso")
		}
	}
	// Keep at least one account-center method enabled so platform administrators cannot lock themselves out.
	if !hasPassword && !hasCode {
		return identitybiz.PlatformSettings{}, invalidPlatformSettings("至少须保留 password 或 code 中的一种登录方式")
	}
	methods := make([]string, 0, 3)
	if hasPassword {
		methods = append(methods, identitybiz.SignInMethodPassword)
	}
	if hasCode {
		methods = append(methods, identitybiz.SignInMethodCode)
	}
	if hasSSO {
		methods = append(methods, identitybiz.SignInMethodSSO)
	}
	return identitybiz.PlatformSettings{
		RegistrationOpen:     input.RegistrationOpen,
		OrganizationCreation: input.OrganizationCreation,
		AllowedMethods:       methods,
		Revision:             input.Revision,
	}, nil
}

// PlatformSettings returns the stored platform settings or the address-mode defaults.
func (s *Service) PlatformSettings(ctx context.Context, accountToken string, singleAddress bool) (identitybiz.PlatformSettings, error) {
	var result identitybiz.PlatformSettings
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if _, err := requirePlatformAdminReadOnlyTx(ctx, tx, accountToken); err != nil {
			return err
		}
		var err error
		result, err = loadPlatformSettingsTx(ctx, tx, singleAddress)
		return err
	})
	return result, err
}

// UpdatePlatformSettings replaces platform settings under optimistic concurrency
// and records an empty-tenant identity audit event.
func (s *Service) UpdatePlatformSettings(ctx context.Context, accountToken, requestID string, input identitybiz.PlatformSettings) (identitybiz.PlatformSettings, error) {
	normalized, err := normalizePlatformSettingsInput(input)
	if err != nil {
		return identitybiz.PlatformSettings{}, err
	}
	// Without the key no code can be sent, so nobody could sign in at the account center.
	if s.secrets == nil && !slices.Contains(normalized.AllowedMethods, identitybiz.SignInMethodPassword) {
		return identitybiz.PlatformSettings{}, identityKeyRequired()
	}
	var result identitybiz.PlatformSettings
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		userID, err := requirePlatformAdminSessionTx(ctx, tx, accountToken, true)
		if err != nil {
			return err
		}
		var nextRevision int64
		if normalized.Revision == 0 {
			err = tx.QueryRowContext(ctx, `INSERT INTO platform_settings
				(singleton,registration_open,organization_creation,allowed_methods,revision,updated_at,updated_by_user_id)
				VALUES (true,$1,$2,$3::text[],1,statement_timestamp(),$4)
				ON CONFLICT (singleton) DO NOTHING
				RETURNING revision`,
				normalized.RegistrationOpen, normalized.OrganizationCreation, normalized.AllowedMethods, userID).Scan(&nextRevision)
		} else {
			err = tx.QueryRowContext(ctx, `UPDATE platform_settings
				SET registration_open=$1,organization_creation=$2,allowed_methods=$3::text[],
					revision=revision+1,updated_at=statement_timestamp(),updated_by_user_id=$4
				WHERE singleton AND revision=$5
				RETURNING revision`,
				normalized.RegistrationOpen, normalized.OrganizationCreation, normalized.AllowedMethods, userID, normalized.Revision).Scan(&nextRevision)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return stalePlatformSettings()
		}
		if err != nil {
			return err
		}
		result = identitybiz.PlatformSettings{
			RegistrationOpen:     normalized.RegistrationOpen,
			OrganizationCreation: normalized.OrganizationCreation,
			AllowedMethods:       normalized.AllowedMethods,
			Revision:             nextRevision,
		}
		return appendIdentityAudit(ctx, tx, "", "", requestID, "platform_settings_updated", nil, map[string]any{
			"actorUserId":          userID.String(),
			"registrationOpen":     result.RegistrationOpen,
			"organizationCreation": result.OrganizationCreation,
			"allowedMethods":       result.AllowedMethods,
			"revision":             result.Revision,
		})
	})
	return result, err
}

// AccountSignInOptions reports which account-center entry paths are currently usable.
func (s *Service) AccountSignInOptions(ctx context.Context, singleAddress bool) (identitybiz.AccountSignInOptions, error) {
	var result identitybiz.AccountSignInOptions
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		settings, err := loadPlatformSettingsTx(ctx, tx, singleAddress)
		if err != nil {
			return err
		}
		hasMail := s.secrets != nil
		result = identitybiz.AccountSignInOptions{
			Password:     slices.Contains(settings.AllowedMethods, identitybiz.SignInMethodPassword),
			Code:         hasMail && slices.Contains(settings.AllowedMethods, identitybiz.SignInMethodCode),
			Registration: hasMail && settings.RegistrationOpen,
		}
		return nil
	})
	return result, err
}
