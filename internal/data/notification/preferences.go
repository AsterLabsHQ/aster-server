package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

// MemberNotificationPreferences returns revision 0 until the member saves a choice.
func (s *Service) MemberNotificationPreferences(ctx context.Context, actor authz.Subject) (notificationbiz.MemberNotificationPreferences, error) {
	result := notificationbiz.MemberNotificationPreferences{MutedKinds: []string{}, MutedProjectIDs: []string{}}
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationReadPermission)
		if err != nil {
			return err
		}
		var kinds, projects []byte
		err = authorization.Transaction().QueryRowContext(ctx, `SELECT revision, to_jsonb(muted_kinds), to_jsonb(muted_project_ids)
			FROM member_notification_preferences WHERE (tenant_id, member_id) = ($1, $2)`,
			authorization.TenantID(), authorization.Subject().MemberID()).Scan(&result.Revision, &kinds, &projects)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return errors.Join(json.Unmarshal(kinds, &result.MutedKinds), json.Unmarshal(projects, &result.MutedProjectIDs))
	})
	return result, err
}

// UpdateMemberNotificationPreferences replaces both lists. It affects later notifications only.
func (s *Service) UpdateMemberNotificationPreferences(ctx context.Context, actor authz.Subject,
	input notificationbiz.UpdateMemberNotificationPreferencesInput,
) (notificationbiz.MemberNotificationPreferences, error) {
	result, err := mutedNotifications(input)
	if err != nil {
		return result, err
	}
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationAckPermission)
		if err != nil {
			return err
		}
		var row *sql.Row
		if input.ExpectedRevision == 0 {
			row = authorization.Transaction().QueryRowContext(ctx, `INSERT INTO member_notification_preferences
				(tenant_id, member_id, muted_kinds, muted_project_ids) VALUES ($1, $2, $3::text[], $4::text[])
				ON CONFLICT (tenant_id, member_id) DO NOTHING RETURNING revision`,
				authorization.TenantID(), authorization.Subject().MemberID(), result.MutedKinds, result.MutedProjectIDs)
		} else {
			row = authorization.Transaction().QueryRowContext(ctx, `UPDATE member_notification_preferences
				SET muted_kinds=$3::text[], muted_project_ids=$4::text[], revision=revision+1, updated_at=clock_timestamp()
				WHERE (tenant_id, member_id, revision) = ($1, $2, $5) RETURNING revision`,
				authorization.TenantID(), authorization.Subject().MemberID(), result.MutedKinds, result.MutedProjectIDs, input.ExpectedRevision)
		}
		err = row.Scan(&result.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return errs.Conflict("stale_notification_preferences", "通知偏好已更新，请刷新后重试")
		}
		return err
	})
	return result, err
}

func mutedNotifications(input notificationbiz.UpdateMemberNotificationPreferencesInput) (notificationbiz.MemberNotificationPreferences, error) {
	invalid := func(message string) (notificationbiz.MemberNotificationPreferences, error) {
		return notificationbiz.MemberNotificationPreferences{}, errs.Invalid("invalid_notification_preferences", message)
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
	return notificationbiz.MemberNotificationPreferences{MutedKinds: kinds, MutedProjectIDs: projects}, nil
}
