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
)

func invalidNotificationPreferences(message string) error {
	return errs.Invalid("invalid_notification_preferences", message)
}

func staleNotificationPreferencesRevision() error {
	return errs.Conflict("stale_notification_preferences_revision", "通知偏好已更新，请刷新后重试")
}

// MemberNotificationPreferences returns the member's in-app notification
// settings without creating a row on first read.
func (s *Service) MemberNotificationPreferences(ctx context.Context, actor authz.Subject) (notificationbiz.MemberNotificationPreferences, error) {
	if actor.Kind() != authz.Member {
		return notificationbiz.MemberNotificationPreferences{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	result := notificationbiz.MemberNotificationPreferences{
		Categories:      notificationbiz.DefaultNotificationCategories(),
		MutedProjectIDs: []string{},
	}
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationReadPermission)
		if err != nil {
			return err
		}
		var rawMuted []byte
		err = authorization.Transaction().QueryRowContext(ctx, `SELECT revision,
			assigned_enabled, node_enabled, due_enabled, mention_enabled, followed_enabled,
			automation_enabled, review_issue_enabled, metric_digest_enabled,
			record_import_enabled, space_access_enabled, agent_enabled,
			to_jsonb(muted_project_ids)
			FROM member_notification_preferences
			WHERE (tenant_id, member_id) = ($1, $2)`,
			authorization.TenantID(), authorization.Subject().MemberID()).Scan(
			&result.Revision,
			&result.Categories.Assigned, &result.Categories.Node, &result.Categories.Due,
			&result.Categories.Mention, &result.Categories.Followed,
			&result.Categories.Automation, &result.Categories.ReviewIssue, &result.Categories.MetricDigest,
			&result.Categories.RecordImport, &result.Categories.SpaceAccess, &result.Categories.Agent,
			&rawMuted,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(rawMuted, &result.MutedProjectIDs); err != nil {
			return err
		}
		if result.MutedProjectIDs == nil {
			result.MutedProjectIDs = []string{}
		}
		return nil
	})
	return result, err
}

// UpdateMemberNotificationPreferences replaces the member's in-app preferences
// using optimistic concurrency on revision.
func (s *Service) UpdateMemberNotificationPreferences(ctx context.Context, actor authz.Subject,
	input notificationbiz.UpdateMemberNotificationPreferencesInput,
) (notificationbiz.MemberNotificationPreferences, error) {
	if actor.Kind() != authz.Member {
		return notificationbiz.MemberNotificationPreferences{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if input.ExpectedRevision < 0 {
		return notificationbiz.MemberNotificationPreferences{}, errs.Invalid("invalid_revision", "须提供有效的通知偏好修订号")
	}
	muted, err := normalizeMutedNotificationProjects(input.MutedProjectIDs)
	if err != nil {
		return notificationbiz.MemberNotificationPreferences{}, err
	}
	result := notificationbiz.MemberNotificationPreferences{
		Categories:      input.Categories,
		MutedProjectIDs: muted,
	}
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationAckPermission)
		if err != nil {
			return err
		}
		tenantID, memberID := authorization.TenantID(), authorization.Subject().MemberID()
		c := input.Categories
		var row *sql.Row
		if input.ExpectedRevision == 0 {
			row = authorization.Transaction().QueryRowContext(ctx, `INSERT INTO member_notification_preferences (
				tenant_id, member_id,
				assigned_enabled, node_enabled, due_enabled, mention_enabled, followed_enabled,
				automation_enabled, review_issue_enabled, metric_digest_enabled,
				record_import_enabled, space_access_enabled, agent_enabled,
				muted_project_ids, revision, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14::text[],1,clock_timestamp())
			ON CONFLICT (tenant_id, member_id) DO NOTHING
			RETURNING revision`,
				tenantID, memberID,
				c.Assigned, c.Node, c.Due, c.Mention, c.Followed,
				c.Automation, c.ReviewIssue, c.MetricDigest,
				c.RecordImport, c.SpaceAccess, c.Agent,
				muted)
		} else {
			row = authorization.Transaction().QueryRowContext(ctx, `UPDATE member_notification_preferences
			SET assigned_enabled=$3, node_enabled=$4, due_enabled=$5, mention_enabled=$6, followed_enabled=$7,
				automation_enabled=$8, review_issue_enabled=$9, metric_digest_enabled=$10,
				record_import_enabled=$11, space_access_enabled=$12, agent_enabled=$13,
				muted_project_ids=$14::text[], revision=revision+1, updated_at=clock_timestamp()
			WHERE (tenant_id, member_id)=($1,$2) AND revision=$15
			RETURNING revision`,
				tenantID, memberID,
				c.Assigned, c.Node, c.Due, c.Mention, c.Followed,
				c.Automation, c.ReviewIssue, c.MetricDigest,
				c.RecordImport, c.SpaceAccess, c.Agent,
				muted, input.ExpectedRevision)
		}
		if err := row.Scan(&result.Revision); errors.Is(err, sql.ErrNoRows) {
			return staleNotificationPreferencesRevision()
		} else if err != nil {
			return err
		}
		return nil
	})
	return result, err
}

func normalizeMutedNotificationProjects(ids []string) ([]string, error) {
	if len(ids) > notificationbiz.MaxMutedNotificationProjects {
		return nil, invalidNotificationPreferences("静音项目最多支持 200 个")
	}
	normalized := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validInboxIdentifier.MatchString(id) || seen[id] {
			return nil, invalidNotificationPreferences("静音项目须为不重复的有效项目标识")
		}
		seen[id] = true
		normalized = append(normalized, id)
	}
	slices.Sort(normalized)
	return normalized, nil
}
