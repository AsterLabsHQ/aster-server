package identity

import (
	"context"
	"database/sql"
	"errors"
	"time"

	platformdb "ones.local/backend/internal/platform/db"
)

type tenantMemberLookup interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// TenantMemberProfile contains tenant-managed directory details for one member.
type TenantMemberProfile struct {
	Name           *string `json:"name"`
	EmployeeNo     *string `json:"employeeNo"`
	JobTitle       *string `json:"jobTitle"`
	EmploymentType *string `json:"employmentType"`
	WorkEmail      *string `json:"workEmail"`
	WorkPhone      *string `json:"workPhone"`
}

type TenantMember struct {
	ID          string     `json:"id"`
	TenantID    string     `json:"tenantId"`
	Kind        string     `json:"kind"`
	Name        string     `json:"name"`
	Active      bool       `json:"active"`
	Status      string     `json:"status"`
	Revision    int64      `json:"revision"`
	TenantAdmin bool       `json:"tenantAdmin"`
	TenantRole  string     `json:"tenantRole"`
	CreatedAt   *time.Time `json:"createdAt"`
	UpdatedAt   *time.Time `json:"updatedAt"`
	JoinedAt    *time.Time `json:"joinedAt"`
	DisabledAt  *time.Time `json:"disabledAt"`
	LeftAt      *time.Time `json:"leftAt"`
	LastLoginAt *time.Time `json:"lastLoginAt"`
	// Login is the local sign-in name; LoginActivated reports whether its password has been set.
	Login          *string              `json:"login"`
	LoginActivated bool                 `json:"loginActivated"`
	Profile        *TenantMemberProfile `json:"profile,omitempty"`
}

const (
	MemberKindHuman = "human"
	MemberKindAgent = "agent"
)

const tenantDirectoryQuery = `SELECT m.id, m.tenant_id, m.kind, COALESCE(m.name, u.nickname, u.name), m.disabled_at IS NULL, a.member_id IS NOT NULL, COALESCE(a.role,'member'),
	m.status, m.revision, m.created_at, m.updated_at, m.joined_at, m.disabled_at, m.left_at, m.last_login_at,
	login.login, login.user_id IS NOT NULL AND password.password_hash IS NOT NULL
	FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
	LEFT JOIN managed_logins login ON (login.tenant_id,login.user_id)=(m.tenant_id,m.user_id)
	LEFT JOIN account_passwords password ON password.user_id=m.user_id
	LEFT JOIN tenant_admins a ON (a.tenant_id, a.member_id) = (m.tenant_id, m.id)
	WHERE m.tenant_id = $1`

func scanTenantDirectoryMember(row platformdb.RowScanner) (TenantMember, error) {
	var member TenantMember
	if err := row.Scan(&member.ID, &member.TenantID, &member.Kind, &member.Name, &member.Active, &member.TenantAdmin, &member.TenantRole,
		&member.Status, &member.Revision, &member.CreatedAt, &member.UpdatedAt, &member.JoinedAt,
		&member.DisabledAt, &member.LeftAt, &member.LastLoginAt, &member.Login, &member.LoginActivated); err != nil {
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
