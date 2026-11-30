package store

import (
	"context"
	"database/sql"
)

type MemberNotificationActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

type MemberNotificationRule struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
}

type memberNotificationSource struct {
	notificationID string
	actor          MemberNotificationActor
	rule           MemberNotificationRule
}

var memberNotificationSources = `SELECT notification.id,
	CASE WHEN origin_member.id IS NOT NULL THEN 'member'
		WHEN origin.actor_application_id IS NOT NULL THEN 'application' ELSE 'system' END,
	COALESCE(origin_member.id,origin.actor_application_id,''),
	COALESCE(origin_member.name, origin_user.nickname, origin_user.name, origin_app.name, ''),
	COALESCE(run.rule_id,''), COALESCE(rule_revision.name,''), COALESCE(run.rule_revision,0)
	` + memberNotificationFrom + `
	LEFT JOIN audit_events origin
		ON (origin.tenant_id,origin.project_id,origin.id)=(r.tenant_id,r.project_id,COALESCE(run.trigger_event_id,followed.event_id,mention.event_id))
	LEFT JOIN tenant_members origin_member ON (origin_member.tenant_id,origin_member.id)=(notification.tenant_id,
		COALESCE(origin.actor_member_id, CASE notification.kind
			WHEN 'space_access_review' THEN request.applicant_member_id
			WHEN 'space_access_result' THEN request.decided_by_member_id END))
	LEFT JOIN users origin_user ON origin_user.id=origin_member.user_id
	LEFT JOIN applications origin_app ON origin_app.id=origin.actor_application_id
	LEFT JOIN automation_rule_revisions rule_revision
		ON (rule_revision.tenant_id,rule_revision.project_id,rule_revision.rule_id,rule_revision.revision)=
			(run.tenant_id,run.project_id,run.rule_id,run.rule_revision)
	WHERE notification.id=ANY($3::text[]) AND ` + memberNotificationVisibility

func renderMemberNotifications(ctx context.Context, tx *sql.Tx, actor Principal, items []MemberNotification) error {
	if len(items) == 0 {
		return nil
	}
	if err := renderMemberNotificationContents(ctx, tx, actor, items); err != nil {
		return err
	}
	if err := renderFollowerNotifications(ctx, tx, actor, items); err != nil {
		return err
	}
	if err := attachMemberNotificationSources(ctx, tx, actor, items); err != nil {
		return err
	}
	return attachMemberNotificationActions(ctx, tx, actor, items)
}

func attachMemberNotificationSources(ctx context.Context, tx *sql.Tx, actor Principal, items []MemberNotification) error {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	sources, err := queryRows(ctx, tx, scanMemberNotificationSource, memberNotificationSources, actor.TenantID, actor.MemberID, ids)
	if err != nil {
		return err
	}
	byID := indexBy(sources, func(source memberNotificationSource) string { return source.notificationID })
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

func scanMemberNotificationSource(row scanner) (memberNotificationSource, error) {
	var source memberNotificationSource
	err := row.Scan(&source.notificationID, &source.actor.Kind, &source.actor.ID, &source.actor.Name,
		&source.rule.ID, &source.rule.Name, &source.rule.Revision)
	return source, err
}
