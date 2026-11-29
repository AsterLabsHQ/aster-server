package store

import (
	"context"
	"database/sql"
	"errors"
	"net/mail"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"
)

// TenantMemberProfile contains tenant-managed directory details for one member.
type TenantMemberProfile struct {
	Name           *string `json:"name"`
	EmployeeNo     *string `json:"employeeNo"`
	JobTitle       *string `json:"jobTitle"`
	EmploymentType *string `json:"employmentType"`
	WorkEmail      *string `json:"workEmail"`
	WorkPhone      *string `json:"workPhone"`
}

type UpdateTenantMemberProfileInput struct {
	Revision int64                `json:"revision"`
	Profile  *TenantMemberProfile `json:"profile"`
}

func normalizeTenantMemberProfile(input *TenantMemberProfile) (TenantMemberProfile, error) {
	if input == nil {
		return TenantMemberProfile{}, invalid("invalid_tenant_member_profile", "请提供成员资料")
	}
	profile := *input
	for _, field := range []struct {
		value **string
		max   int
	}{
		{&profile.Name, 120}, {&profile.EmployeeNo, 80}, {&profile.JobTitle, 120},
		{&profile.EmploymentType, 80}, {&profile.WorkEmail, 254}, {&profile.WorkPhone, 40},
	} {
		if *field.value == nil {
			continue
		}
		value := strings.TrimSpace(**field.value)
		if !configText(value, field.max) || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return TenantMemberProfile{}, invalid("invalid_tenant_member_profile", "成员资料包含空值、过长文本或控制字符")
		}
		*field.value = &value
	}
	if profile.WorkEmail != nil {
		address, err := mail.ParseAddress(*profile.WorkEmail)
		if err != nil || address.Address != *profile.WorkEmail {
			return TenantMemberProfile{}, invalid("invalid_tenant_member_work_email", "工作邮箱格式不正确")
		}
	}
	return profile, nil
}

func loadTenantMemberProfile(ctx context.Context, db tenantMemberLookup, member *TenantMember) error {
	var profile TenantMemberProfile
	err := db.QueryRowContext(ctx, `SELECT name, employee_no, job_title, employment_type, work_email, work_phone
		FROM tenant_members WHERE (tenant_id, id) = ($1, $2)`, member.TenantID, member.ID).
		Scan(&profile.Name, &profile.EmployeeNo, &profile.JobTitle, &profile.EmploymentType, &profile.WorkEmail, &profile.WorkPhone)
	if err != nil {
		return err
	}
	member.Profile = &profile
	return nil
}

func (s *Store) UpdateTenantMemberProfile(ctx context.Context, actor Principal, memberID string, input UpdateTenantMemberProfileInput) (TenantMember, error) {
	if input.Revision < 1 {
		return TenantMember{}, invalid("invalid_tenant_member_revision", "请提供有效的成员修订号")
	}
	profile, err := normalizeTenantMemberProfile(input.Profile)
	if err != nil {
		return TenantMember{}, err
	}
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
	if member.Revision != input.Revision {
		return TenantMember{}, conflict("tenant_member_revision_conflict", "成员资料已变更，请刷新后重试")
	}
	if member.Kind == MemberKindAgent && profile.Name == nil {
		return TenantMember{}, invalid("invalid_tenant_member_profile", "智能体成员名称不能为空")
	}
	if err := loadTenantMemberProfile(ctx, tx, &member); err != nil {
		return TenantMember{}, err
	}
	changed := member.Profile.changedFields(profile)
	if len(changed) == 0 {
		return member, tx.Commit()
	}
	_, err = tx.ExecContext(ctx, `UPDATE tenant_members
		SET name = $3, employee_no = $4, job_title = $5, employment_type = $6, work_email = $7, work_phone = $8
		WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID, member.ID,
		profile.Name, profile.EmployeeNo, profile.JobTitle, profile.EmploymentType, profile.WorkEmail, profile.WorkPhone)
	if err != nil {
		var duplicate *pgconn.PgError
		if errors.As(err, &duplicate) && duplicate.Code == "23505" && duplicate.ConstraintName == "tenant_members_employee_no_unique" {
			return TenantMember{}, conflict("tenant_member_employee_no_conflict", "此租户中已存在相同工号")
		}
		return TenantMember{}, err
	}
	member, err = loadTenantDirectoryMember(ctx, tx, actor.TenantID, member.ID)
	if err != nil {
		return TenantMember{}, err
	}
	member.Profile = &profile
	if err := appendTenantMemberAudit(ctx, tx, actor, member, "profile_updated", changed); err != nil {
		return TenantMember{}, err
	}
	return member, tx.Commit()
}

func (before TenantMemberProfile) changedFields(after TenantMemberProfile) []string {
	var changed []string
	for _, field := range []struct {
		name          string
		before, after *string
	}{
		{"name", before.Name, after.Name},
		{"employeeNo", before.EmployeeNo, after.EmployeeNo},
		{"jobTitle", before.JobTitle, after.JobTitle},
		{"employmentType", before.EmploymentType, after.EmploymentType},
		{"workEmail", before.WorkEmail, after.WorkEmail},
		{"workPhone", before.WorkPhone, after.WorkPhone},
	} {
		if (field.before == nil) != (field.after == nil) || field.before != nil && *field.before != *field.after {
			changed = append(changed, field.name)
		}
	}
	return changed
}

func appendTenantMemberAudit(ctx context.Context, tx *sql.Tx, actor Principal, member TenantMember, action string, changed []string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO tenant_member_audit_events
		(tenant_id, member_id, revision, actor_member_id, request_id, action, changed_fields)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, member.TenantID, member.ID, member.Revision,
		actor.MemberID, actor.RequestID, action, changed)
	return err
}
