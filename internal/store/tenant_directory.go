package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	storeent "ones.local/backend/internal/store/ent"
	"ones.local/backend/internal/store/ent/user"
)

type TenantMember struct {
	ID          string               `json:"id"`
	TenantID    string               `json:"tenantId"`
	Name        string               `json:"name"`
	Active      bool                 `json:"active"`
	Status      string               `json:"status"`
	Revision    int64                `json:"revision"`
	TenantAdmin bool                 `json:"tenantAdmin"`
	CreatedAt   *time.Time           `json:"createdAt"`
	UpdatedAt   *time.Time           `json:"updatedAt"`
	JoinedAt    *time.Time           `json:"joinedAt"`
	DisabledAt  *time.Time           `json:"disabledAt"`
	LeftAt      *time.Time           `json:"leftAt"`
	LastLoginAt *time.Time           `json:"lastLoginAt"`
	Profile     *TenantMemberProfile `json:"profile,omitempty"`
}

type CreateTenantMemberInput struct {
	Name    string `json:"name"`
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

const tenantDirectoryQuery = `SELECT m.id, m.tenant_id, COALESCE(m.display_name, u.display_name), m.disabled_at IS NULL, a.member_id IS NOT NULL,
	m.status, m.revision, m.created_at, m.updated_at, m.joined_at, m.disabled_at, m.left_at, m.last_login_at
	FROM tenant_members m JOIN users u ON u.id = m.user_id
	LEFT JOIN tenant_admins a ON (a.tenant_id, a.member_id) = (m.tenant_id, m.id)
	WHERE m.tenant_id = $1`

func scanTenantDirectoryMember(row scanner) (TenantMember, error) {
	var member TenantMember
	if err := row.Scan(&member.ID, &member.TenantID, &member.Name, &member.Active, &member.TenantAdmin,
		&member.Status, &member.Revision, &member.CreatedAt, &member.UpdatedAt, &member.JoinedAt,
		&member.DisabledAt, &member.LeftAt, &member.LastLoginAt); err != nil {
		return TenantMember{}, err
	}
	for _, value := range []**time.Time{&member.CreatedAt, &member.UpdatedAt, &member.JoinedAt,
		&member.DisabledAt, &member.LeftAt, &member.LastLoginAt} {
		if *value != nil {
			utc := (*value).UTC()
			*value = &utc
		}
	}
	return member, nil
}

func loadTenantDirectoryMember(ctx context.Context, db tenantMemberLookup, tenantID, memberID string) (TenantMember, error) {
	member, err := scanTenantDirectoryMember(db.QueryRowContext(ctx, tenantDirectoryQuery+` AND m.id = $2`, tenantID, memberID))
	if errors.Is(err, sql.ErrNoRows) {
		return TenantMember{}, missing("tenant_member_not_found", "组织成员不存在或无法访问")
	}
	return member, err
}

func (s *Store) TenantMembers(ctx context.Context, actor Principal) ([]TenantMember, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return nil, err
	}
	members, err := queryRows(ctx, tx, scanTenantDirectoryMember, tenantDirectoryQuery+` ORDER BY COALESCE(m.display_name, u.display_name), m.id`, actor.TenantID)
	if err != nil {
		return nil, err
	}
	return members, tx.Commit()
}

func (s *Store) TenantMember(ctx context.Context, actor Principal, memberID string) (TenantMember, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return TenantMember{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return TenantMember{}, err
	}
	member, err := loadTenantDirectoryMember(ctx, tx, actor.TenantID, memberID)
	if err != nil {
		return TenantMember{}, err
	}
	if err := loadTenantMemberProfile(ctx, tx, &member); err != nil {
		return TenantMember{}, err
	}
	return member, tx.Commit()
}

func (s *Store) CreateTenantMember(ctx context.Context, actor Principal, input CreateTenantMemberInput) (TenantMember, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !configText(input.Name, 120) {
		return TenantMember{}, invalid("invalid_tenant_member_name", "成员名称须为 1 至 120 字")
	}
	if err := validateMemberOIDCIdentity(input.Issuer, input.Subject); err != nil {
		return TenantMember{}, err
	}
	// The account lookup needs a fresh snapshot after waiting for the identity lock.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return TenantMember{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, true); err != nil {
		return TenantMember{}, err
	}
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return TenantMember{}, err
	}
	if err := lockMemberOIDCIdentity(ctx, tx, input.Issuer, input.Subject); err != nil {
		return TenantMember{}, err
	}
	client := entInTransaction(tx)
	identityUser, err := client.User.Query().Where(func(selector *entsql.Selector) {
		identities := entsql.Table("member_oidc_identities")
		selector.Join(identities).On(selector.C(user.FieldID), identities.C("user_id"))
		selector.Where(entsql.And(entsql.EQ(identities.C("issuer"), input.Issuer), entsql.EQ(identities.C("subject"), input.Subject)))
	}).Only(ctx)
	if storeent.IsNotFound(err) {
		userID, idErr := newSystemUUID()
		if idErr != nil {
			return TenantMember{}, idErr
		}
		identityUser, err = client.User.Create().SetID(userID).SetDisplayName(input.Name).Save(ctx)
	}
	if err != nil {
		return TenantMember{}, err
	}
	memberID, err := newSystemID()
	if err != nil {
		return TenantMember{}, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id) VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id, user_id) DO NOTHING RETURNING id`, actor.TenantID, memberID, identityUser.ID).Scan(&memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantMember{}, conflict("tenant_member_already_exists", "此身份已有租户成员记录")
	}
	if err != nil {
		return TenantMember{}, err
	}
	if err := bindMemberOIDC(ctx, tx, actor.TenantID, memberID, input.Issuer, input.Subject); err != nil {
		return TenantMember{}, err
	}
	member, err := loadTenantDirectoryMember(ctx, tx, actor.TenantID, memberID)
	if err != nil {
		return TenantMember{}, err
	}
	if err := appendTenantMemberAudit(ctx, tx, actor, member, "provisioned", []string{"status"}); err != nil {
		return TenantMember{}, err
	}
	return member, tx.Commit()
}

func (s *Store) SetTenantMemberActive(ctx context.Context, actor Principal, memberID string, active bool) (TenantMember, error) {
	for {
		member, err := s.setTenantMemberActive(ctx, actor, memberID, active)
		if !errors.Is(err, errOrganizationDirectoryLocksBusy) {
			return member, err
		}
		select {
		case <-ctx.Done():
			return TenantMember{}, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func (s *Store) setTenantMemberActive(ctx context.Context, actor Principal, memberID string, active bool) (TenantMember, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TenantMember{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, true); err != nil {
		return TenantMember{}, err
	}
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return TenantMember{}, err
	}
	member, err := loadTenantDirectoryMember(ctx, tx, actor.TenantID, memberID)
	if err != nil {
		return TenantMember{}, err
	}
	if member.Active == active {
		return member, tx.Commit()
	}
	if member.LeftAt != nil {
		return TenantMember{}, conflict("tenant_member_rejoin_required", "已离职成员需要重新办理加入")
	}
	// A reporting intermediary can affect projects it does not belong to.
	var participatesInReporting bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_member_reporting_lines
		WHERE tenant_id = $1 AND (member_id = $2 OR manager_id = $2))`, actor.TenantID, member.ID).
		Scan(&participatesInReporting); err != nil {
		return TenantMember{}, err
	}
	if participatesInReporting {
		if err := lockOrganizationReportingProjects(ctx, tx, actor.TenantID); err != nil {
			return TenantMember{}, err
		}
	}
	if active {
		_, err := tx.ExecContext(ctx, `UPDATE tenant_members SET disabled_at = NULL WHERE tenant_id = $1 AND id = $2`, actor.TenantID, memberID)
		if err != nil {
			return TenantMember{}, err
		}
	} else if err := deactivateTenantMember(ctx, tx, actor, member); err != nil {
		return TenantMember{}, err
	}
	member, err = loadTenantDirectoryMember(ctx, tx, actor.TenantID, memberID)
	if err != nil {
		return TenantMember{}, err
	}
	action := "suspended"
	if active {
		action = "resumed"
	}
	if err := appendTenantMemberAudit(ctx, tx, actor, member, action, []string{"status"}); err != nil {
		return TenantMember{}, err
	}
	return member, tx.Commit()
}

// Creation and ACL membership edits take the shared lock before locking a project or space.
func lockTenantDirectory(ctx context.Context, tx *sql.Tx, tenantID string, exclusive bool) error {
	query := `SELECT id FROM tenants WHERE id = $1 FOR SHARE`
	if exclusive {
		query = `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`
	}
	var id string
	err := tx.QueryRowContext(ctx, query, tenantID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return missing("tenant_not_found", "组织不存在或无法访问")
	}
	return err
}

func (s *Store) ActiveTenantMember(ctx context.Context, actor Principal) (bool, error) {
	if actor.IsApplication() {
		return false, nil
	}
	return tenantMemberActive(ctx, s.db, actor.TenantID, actor.MemberID)
}

type tenantMemberLookup interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const tenantMemberActiveSQL = `EXISTS (SELECT 1 FROM tenant_members m JOIN users u ON u.id = m.user_id
	WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND u.status = 'active')`

func tenantMemberActive(ctx context.Context, db tenantMemberLookup, tenantID, memberID string) (bool, error) {
	var active bool
	err := db.QueryRowContext(ctx, `SELECT `+tenantMemberActiveSQL, tenantID, memberID).Scan(&active)
	return active, err
}

type tenantMemberRole struct {
	id   string
	role string
}

func scanTenantMemberRole(row scanner) (tenantMemberRole, error) {
	var item tenantMemberRole
	err := row.Scan(&item.id, &item.role)
	return item, err
}

func deactivateTenantMember(ctx context.Context, tx *sql.Tx, actor Principal, member TenantMember) error {
	if member.TenantAdmin {
		var anotherAdmin bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
			JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
			WHERE a.tenant_id = $1 AND a.member_id <> $2 AND m.disabled_at IS NULL)`, actor.TenantID, member.ID).Scan(&anotherAdmin); err != nil {
			return err
		}
		if !anotherAdmin {
			return conflict("last_tenant_admin", "组织至少需要保留一位启用的管理员")
		}
	}
	// Keep the existing project-to-space order used by commands that lock both.
	projects, err := queryRows(ctx, tx, scanTenantMemberRole, `SELECT p.id, m.role FROM projects p
		JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND m.member_id = $2 ORDER BY p.id FOR UPDATE OF p`, actor.TenantID, member.ID)
	if err != nil {
		return err
	}
	for _, project := range projects {
		if project.role == "admin" {
			if err := requireAnotherAdmin(ctx, tx, actor.TenantID, project.id, member.ID); err != nil {
				return err
			}
		}
	}
	spaces, err := queryRows(ctx, tx, scanTenantMemberRole, `SELECT s.id, m.role FROM spaces s
		JOIN space_effective_members m ON (m.tenant_id, m.space_id) = (s.tenant_id, s.id)
		WHERE s.tenant_id = $1 AND m.member_id = $2 AND m.role = 'admin' ORDER BY s.id FOR UPDATE OF s`, actor.TenantID, member.ID)
	if err != nil {
		return err
	}
	for _, space := range spaces {
		if err := requireAnotherSpaceAdmin(ctx, tx, actor.TenantID, space.id, member.ID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tenant_members SET disabled_at = clock_timestamp()
		WHERE tenant_id = $1 AND id = $2`, actor.TenantID, member.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE member_sessions SET revoked_at = clock_timestamp()
		WHERE tenant_id = $1 AND member_id = $2 AND revoked_at IS NULL`, actor.TenantID, member.ID); err != nil {
		return err
	}
	for _, project := range projects {
		if err := invalidateMemberNodeVotes(ctx, tx, actor, project.id, member.ID); err != nil {
			return err
		}
		if err := clearProjectRoleDefaultMember(ctx, tx, actor.TenantID, project.id, member.ID); err != nil {
			return err
		}
	}
	return nil
}
