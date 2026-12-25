package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/pkg/smtpmail"
)

// MemberNotificationPreferences returns revision 0 until the member saves a choice.
func (s *Service) MemberNotificationPreferences(ctx context.Context, actor authz.Subject) (notificationbiz.MemberNotificationPreferences, error) {
	result := notificationbiz.MemberNotificationPreferences{
		MutedKinds:      []string{},
		MutedProjectIDs: []string{},
		Email:           notificationmodel.DefaultEmailNotificationPreferences(),
	}
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationReadPermission)
		if err != nil {
			return err
		}
		address, err := loadMemberVerifiedEmailTx(ctx, authorization.Transaction(), authorization.TenantID(), authorization.Subject().MemberID())
		if err != nil {
			return err
		}
		if address != "" {
			result.Email.Address = smtpmail.MaskAddress(address)
		}
		var kinds, projects, emailKinds []byte
		err = authorization.Transaction().QueryRowContext(ctx, `SELECT revision, to_jsonb(muted_kinds), to_jsonb(muted_project_ids),
				email_mode, to_jsonb(email_kinds), email_time_zone, email_daily_hour
			FROM member_notification_preferences WHERE (tenant_id, member_id) = ($1, $2)`,
			authorization.TenantID(), authorization.Subject().MemberID()).
			Scan(&result.Revision, &kinds, &projects, &result.Email.Mode, &emailKinds, &result.Email.TimeZone, &result.Email.DailyHour)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return errors.Join(
			json.Unmarshal(kinds, &result.MutedKinds),
			json.Unmarshal(projects, &result.MutedProjectIDs),
			json.Unmarshal(emailKinds, &result.Email.Kinds),
		)
	})
	return result, err
}

// UpdateMemberNotificationPreferences replaces the muted lists and optionally
// updates e-mail delivery settings. Omitting email preserves the stored values.
func (s *Service) UpdateMemberNotificationPreferences(ctx context.Context, actor authz.Subject,
	input notificationbiz.UpdateMemberNotificationPreferencesInput,
) (notificationbiz.MemberNotificationPreferences, error) {
	result, emailUpdate, err := validateNotificationPreferences(input)
	if err != nil {
		return notificationbiz.MemberNotificationPreferences{}, err
	}
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationAckPermission)
		if err != nil {
			return err
		}
		authTx := authorization.Transaction()
		tenantID, memberID := authorization.TenantID(), authorization.Subject().MemberID()
		address, err := loadMemberVerifiedEmailTx(ctx, authTx, tenantID, memberID)
		if err != nil {
			return err
		}
		if address != "" {
			result.Email.Address = smtpmail.MaskAddress(address)
		}
		if emailUpdate == nil {
			var emailKinds []byte
			var row *sql.Row
			if input.ExpectedRevision == 0 {
				row = authTx.QueryRowContext(ctx, `INSERT INTO member_notification_preferences
					(tenant_id, member_id, muted_kinds, muted_project_ids) VALUES ($1, $2, $3::text[], $4::text[])
					ON CONFLICT (tenant_id, member_id) DO NOTHING
					RETURNING revision, email_mode, to_jsonb(email_kinds), email_time_zone, email_daily_hour`,
					tenantID, memberID, result.MutedKinds, result.MutedProjectIDs)
			} else {
				row = authTx.QueryRowContext(ctx, `UPDATE member_notification_preferences
					SET muted_kinds=$3::text[], muted_project_ids=$4::text[], revision=revision+1, updated_at=clock_timestamp()
					WHERE (tenant_id, member_id, revision) = ($1, $2, $5)
					RETURNING revision, email_mode, to_jsonb(email_kinds), email_time_zone, email_daily_hour`,
					tenantID, memberID, result.MutedKinds, result.MutedProjectIDs, input.ExpectedRevision)
			}
			err = row.Scan(&result.Revision, &result.Email.Mode, &emailKinds, &result.Email.TimeZone, &result.Email.DailyHour)
			if errors.Is(err, sql.ErrNoRows) {
				return errs.Conflict("stale_notification_preferences", "通知偏好已更新，请刷新后重试")
			}
			if err != nil {
				return err
			}
			return json.Unmarshal(emailKinds, &result.Email.Kinds)
		}

		var now time.Time
		if err := authTx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		if input.ExpectedRevision == 0 {
			timeZone := notificationmodel.DefaultEmailTimeZone
			if emailUpdate.timeZone != nil {
				timeZone = *emailUpdate.timeZone
			}
			dailyHour := notificationmodel.DefaultEmailDailyHour
			if emailUpdate.dailyHour != nil {
				dailyHour = *emailUpdate.dailyHour
			}
			var nextDaily *time.Time
			if emailUpdate.mode == notificationmodel.EmailModeDaily {
				next, err := nextDailyRunAt(now, timeZone, dailyHour)
				if err != nil {
					return err
				}
				nextDaily = &next
			}
			err = authTx.QueryRowContext(ctx, `INSERT INTO member_notification_preferences (
					tenant_id, member_id, muted_kinds, muted_project_ids,
					email_mode, email_kinds, email_time_zone, email_daily_hour, email_daily_next_at
				) VALUES ($1, $2, $3::text[], $4::text[], $5, $6::text[], $7, $8, $9)
				ON CONFLICT (tenant_id, member_id) DO NOTHING
				RETURNING revision`,
				tenantID, memberID, result.MutedKinds, result.MutedProjectIDs,
				emailUpdate.mode, emailUpdate.kinds, timeZone, dailyHour, nextDaily).Scan(&result.Revision)
			if errors.Is(err, sql.ErrNoRows) {
				return errs.Conflict("stale_notification_preferences", "通知偏好已更新，请刷新后重试")
			}
			if err != nil {
				return err
			}
			result.Email.Mode = emailUpdate.mode
			result.Email.Kinds = emailUpdate.kinds
			result.Email.TimeZone = timeZone
			result.Email.DailyHour = dailyHour
			return nil
		}

		var currentRev int64
		var currentMode, currentTimeZone string
		var currentDailyHour int
		var currentDailyNext sql.NullTime
		err = authTx.QueryRowContext(ctx, `SELECT revision, email_mode, email_time_zone, email_daily_hour, email_daily_next_at
			FROM member_notification_preferences
			WHERE (tenant_id, member_id) = ($1, $2) FOR UPDATE`, tenantID, memberID).
			Scan(&currentRev, &currentMode, &currentTimeZone, &currentDailyHour, &currentDailyNext)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && currentRev != input.ExpectedRevision) {
			return errs.Conflict("stale_notification_preferences", "通知偏好已更新，请刷新后重试")
		}
		if err != nil {
			return err
		}
		timeZone := currentTimeZone
		if emailUpdate.timeZone != nil {
			timeZone = *emailUpdate.timeZone
		}
		dailyHour := currentDailyHour
		if emailUpdate.dailyHour != nil {
			dailyHour = *emailUpdate.dailyHour
		}
		var nextDaily *time.Time
		resetDailyLease := true
		if emailUpdate.mode == notificationmodel.EmailModeDaily {
			if currentMode == notificationmodel.EmailModeDaily && currentTimeZone == timeZone &&
				currentDailyHour == dailyHour && currentDailyNext.Valid {
				next := currentDailyNext.Time.UTC()
				nextDaily = &next
				resetDailyLease = false
			} else {
				next, err := nextDailyRunAt(now, timeZone, dailyHour)
				if err != nil {
					return err
				}
				nextDaily = &next
			}
		}
		err = authTx.QueryRowContext(ctx, `UPDATE member_notification_preferences
			SET muted_kinds=$3::text[], muted_project_ids=$4::text[],
				email_mode=$5, email_kinds=$6::text[], email_time_zone=$7, email_daily_hour=$8,
				email_daily_next_at=$9,
				email_daily_attempts=CASE WHEN $10 THEN 0 ELSE email_daily_attempts END,
				email_daily_lease_token=CASE WHEN $10 THEN NULL ELSE email_daily_lease_token END,
				email_daily_lease_expires_at=CASE WHEN $10 THEN NULL ELSE email_daily_lease_expires_at END,
				revision=revision+1, updated_at=clock_timestamp()
			WHERE (tenant_id, member_id, revision) = ($1, $2, $11)
			RETURNING revision`,
			tenantID, memberID, result.MutedKinds, result.MutedProjectIDs,
			emailUpdate.mode, emailUpdate.kinds, timeZone, dailyHour, nextDaily, resetDailyLease, input.ExpectedRevision).
			Scan(&result.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return errs.Conflict("stale_notification_preferences", "通知偏好已更新，请刷新后重试")
		}
		if err != nil {
			return err
		}
		result.Email.Mode = emailUpdate.mode
		result.Email.Kinds = emailUpdate.kinds
		result.Email.TimeZone = timeZone
		result.Email.DailyHour = dailyHour
		return nil
	})
	return result, err
}

type validatedEmailPreferences struct {
	mode      string
	kinds     []string
	timeZone  *string
	dailyHour *int
}

func mutedNotifications(input notificationbiz.UpdateMemberNotificationPreferencesInput) (notificationbiz.MemberNotificationPreferences, error) {
	result, _, err := validateNotificationPreferences(input)
	return result, err
}

func validateNotificationPreferences(input notificationbiz.UpdateMemberNotificationPreferencesInput) (notificationbiz.MemberNotificationPreferences, *validatedEmailPreferences, error) {
	invalid := func(message string) (notificationbiz.MemberNotificationPreferences, *validatedEmailPreferences, error) {
		return notificationbiz.MemberNotificationPreferences{}, nil, errs.Invalid("invalid_notification_preferences", message)
	}
	if input.ExpectedRevision < 0 || input.MutedKinds == nil || input.MutedProjectIDs == nil {
		return invalid("须提供当前修订号和两份完整的静音清单")
	}
	// Two sorted sets, so that equal choices are stored in the same way.
	kinds, projects := slices.Clone(input.MutedKinds), slices.Clone(input.MutedProjectIDs)
	slices.Sort(kinds)
	slices.Sort(projects)
	kinds, projects = slices.Compact(kinds), slices.Compact(projects)
	for _, kind := range kinds {
		if !notificationmodel.MutableNotificationKind(kind) {
			return invalid("只能静音可关闭的通知类型")
		}
	}
	if len(projects) > notificationmodel.MaxMutedNotificationProjects {
		return invalid("静音项目最多支持 200 个")
	}
	for _, id := range projects {
		if !validInboxIdentifier.MatchString(id) {
			return invalid("静音项目须为有效的项目标识")
		}
	}
	var emailUpdate *validatedEmailPreferences
	if input.Email != nil {
		switch input.Email.Mode {
		case notificationmodel.EmailModeOff, notificationmodel.EmailModeInstant, notificationmodel.EmailModeDaily:
		default:
			return invalid("邮件通知模式须为 off、instant 或 daily")
		}
		if len(input.Email.Kinds) > notificationmodel.MaxEmailNotificationKinds {
			return invalid("邮件通知类型数量超出限制")
		}
		emailKinds := []string{}
		if len(input.Email.Kinds) > 0 {
			emailKinds = slices.Clone(input.Email.Kinds)
			slices.Sort(emailKinds)
			emailKinds = slices.Compact(emailKinds)
			for _, kind := range emailKinds {
				if !notificationmodel.ValidMemberNotificationKind(kind) {
					return invalid("邮件通知只能选择有效的通知类型")
				}
			}
		}
		var timeZone *string
		if input.Email.TimeZone != nil {
			trimmed := strings.TrimSpace(*input.Email.TimeZone)
			if !validEmailTimeZone(trimmed) {
				return invalid("邮件通知时区须为有效的 IANA 时区")
			}
			timeZone = &trimmed
		}
		var dailyHour *int
		if input.Email.DailyHour != nil {
			hour := *input.Email.DailyHour
			if hour < 0 || hour > 23 {
				return invalid("每日邮件汇总小时须为 0 至 23")
			}
			dailyHour = &hour
		}
		emailUpdate = &validatedEmailPreferences{
			mode:      input.Email.Mode,
			kinds:     emailKinds,
			timeZone:  timeZone,
			dailyHour: dailyHour,
		}
	}
	return notificationbiz.MemberNotificationPreferences{
		MutedKinds:      kinds,
		MutedProjectIDs: projects,
		Email:           notificationmodel.DefaultEmailNotificationPreferences(),
	}, emailUpdate, nil
}

func validEmailTimeZone(name string) bool {
	if name == "" || name == "Local" || name == "posixrules" || len(name) > 128 ||
		strings.HasPrefix(name, "posix/") || strings.HasPrefix(name, "right/") {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

func nextDailyRunAt(now time.Time, timeZone string, dailyHour int) (time.Time, error) {
	loc, err := time.LoadLocation(timeZone)
	if err != nil {
		return time.Time{}, err
	}
	local := now.In(loc)
	y, m, d := local.Date()
	candidate := time.Date(y, m, d, dailyHour, 0, 0, 0, loc)
	if !candidate.After(now) {
		candidate = time.Date(y, m, d+1, dailyHour, 0, 0, 0, loc)
	}
	return candidate.UTC(), nil
}

// loadMemberVerifiedEmailTx resolves the member's own verified e-mail contact,
// including managed accounts with a verified e-mail contact.
func loadMemberVerifiedEmailTx(ctx context.Context, tx *sql.Tx, tenantID, memberID string) (string, error) {
	var email string
	err := tx.QueryRowContext(ctx, `SELECT c.normalized_value
		FROM tenant_members m
		JOIN users u ON u.id = m.user_id
		JOIN account_contacts c ON c.user_id = u.id
		WHERE (m.tenant_id, m.id) = ($1, $2)
			AND m.kind = 'human' AND m.disabled_at IS NULL AND m.left_at IS NULL
			AND u.status = 'active'
			AND c.kind = 'email' AND c.verified_at IS NOT NULL
		ORDER BY c.verified_at ASC, c.normalized_value COLLATE "C" ASC
		LIMIT 1`, tenantID, memberID).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return email, err
}
