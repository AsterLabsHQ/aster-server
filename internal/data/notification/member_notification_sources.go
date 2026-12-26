package notification

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type memberNotificationSource struct {
	notificationID string
	actor          MemberNotificationActor
	rule           MemberNotificationRule
}

const memberNotificationSources = `SELECT notification.id,
	CASE WHEN origin_member.id IS NOT NULL THEN 'member'
		WHEN origin.actor_application_id IS NOT NULL THEN 'application' ELSE 'system' END,
	COALESCE(origin_member.id,origin.actor_application_id,''),
	COALESCE(origin_member.name, origin_user.nickname, origin_user.name, origin_app.name, ''),
	COALESCE(run.rule_id,''), COALESCE(rule_revision.name,''), COALESCE(run.rule_revision,0)
	` + memberNotificationFrom + `
	LEFT JOIN audit_events origin
		ON (origin.tenant_id,origin.project_id,origin.id)=(r.tenant_id,r.project_id,COALESCE(run.trigger_event_id,followed.event_id,mention.event_id,review_issue.event_id,personal.event_id))
	LEFT JOIN tenant_members origin_member ON (origin_member.tenant_id,origin_member.id)=(notification.tenant_id,
		COALESCE(origin.actor_member_id, CASE notification.kind
			WHEN 'space_access_review' THEN request.applicant_member_id
			WHEN 'project_access_review' THEN project_access.applicant_member_id
			WHEN 'space_access_result' THEN request.decided_by_member_id END))
	LEFT JOIN users origin_user ON origin_user.id=origin_member.user_id
	LEFT JOIN applications origin_app ON origin_app.id=origin.actor_application_id
	WHERE notification.id=ANY($3::text[]) AND agent.id IS NULL
		AND notification.kind<>'project_access_result'
		AND notification.kind NOT IN ('metric_digest','record_import_completed','` + notificationmodel.NodeConsentRevokedKind + `','` + notificationmodel.WorkItemDueKind + `') AND `

func (s *Service) renderMemberNotifications(ctx context.Context, tx *sql.Tx, actor authz.Subject, items []notificationbiz.MemberNotification) error {
	if err := s.renderMemberNotificationsWithoutActions(ctx, tx, actor, items); err != nil {
		return err
	}
	return s.attachMemberNotificationActions(ctx, tx, actor, items)
}

func (s *Service) renderMemberNotificationsWithoutActions(ctx context.Context, tx *sql.Tx, actor authz.Subject, items []notificationbiz.MemberNotification) error {
	if len(items) == 0 {
		return nil
	}
	if err := s.renderMemberNotificationContents(ctx, tx, actor, items); err != nil {
		return err
	}
	if err := s.renderFollowerNotifications(ctx, tx, actor, items); err != nil {
		return err
	}
	if err := s.renderPersonalNotifications(ctx, tx, actor, items); err != nil {
		return err
	}
	return attachMemberNotificationSources(ctx, tx, actor, items)
}

func attachMemberNotificationSources(ctx context.Context, tx *sql.Tx, actor authz.Subject, items []notificationbiz.MemberNotification) error {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	rows, err := tx.QueryContext(ctx, memberNotificationSources+visibility, actor.TenantID(), actor.MemberID(), ids)
	if err != nil {
		return err
	}
	sources, err := platformdb.ScanRows(rows, scanMemberNotificationSource)
	if err != nil {
		return err
	}
	byID := make(map[string]memberNotificationSource, len(sources))
	for _, source := range sources {
		byID[source.notificationID] = source
	}
	for i := range items {
		item := &items[i]
		source, ok := byID[item.ID]
		if !ok {
			continue
		}
		item.TriggerActor = &source.actor
		if source.rule.ID != "" {
			item.SourceRule = &source.rule
		}
	}
	return nil
}

func scanMemberNotificationSource(row platformdb.RowScanner) (memberNotificationSource, error) {
	var source memberNotificationSource
	err := row.Scan(&source.notificationID, &source.actor.Kind, &source.actor.ID, &source.actor.Name,
		&source.rule.ID, &source.rule.Name, &source.rule.Revision)
	return source, err
}
