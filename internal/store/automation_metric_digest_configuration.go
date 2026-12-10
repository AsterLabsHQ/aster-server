package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/notificationkit"
)

func authorizeMetricDigestConfiguration(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, action AutomationAction) error {
	authorize := requireMetricDigestChartOwnerRead
	if action.ChannelID != "" {
		authorize = requireMetricDigestPublisherChart
	}
	for _, ref := range action.Charts {
		if err := authorize(ctx, tx, actor, ref); err != nil {
			return err
		}
	}
	if len(action.MemberIDs) == 0 {
		return nil
	}
	count, err := activeMetricDigestMemberCount(ctx, tx, actor.TenantID, projectID, action.MemberIDs)
	if err != nil {
		return err
	}
	if count != len(action.MemberIDs) {
		return invalid("metric_digest_recipient_unavailable", "度量摘要收件人须为当前项目的有效成员")
	}
	return nil
}

func activeMetricDigestMemberCount(ctx context.Context, tx *sql.Tx, tenantID, projectID string, members []string) (int, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members member
		JOIN tenant_members roster ON (roster.tenant_id,roster.id)=(member.tenant_id,member.member_id)
		LEFT JOIN users account ON account.id=roster.user_id
		WHERE (member.tenant_id,member.project_id)=($1,$2) AND member.member_id=ANY($3::text[])
		AND roster.disabled_at IS NULL AND (roster.user_id IS NULL OR account.status='active')`, tenantID, projectID, members).Scan(&count)
	return count, err
}

func metricDigestChannel(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) (notificationkit.ChannelDelivery, error) {
	reference, err := requireProjectNotificationChannel(ctx, tx, tenantID, projectID, channelID, true)
	if err != nil {
		return notificationkit.ChannelDelivery{}, err
	}
	return notificationkit.ChannelDelivery{
		SpaceID: reference.spaceID, ChannelID: channelID, ChannelKind: reference.kind, Generation: reference.generation,
	}, nil
}
