package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/notificationkit"
)

const (
	MaxMetricDigestCharts  = automationkit.MaxMetricDigestCharts
	MaxMetricDigestMembers = automationkit.MaxMetricDigestMembers
)

func validateMetricDigestAutomation(trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction) error {
	if trigger.EventType != automationRecurringScheduledEvent || action.Kind != automationSendMetricDigest || trigger.Schedule == nil ||
		trigger.TypeID != "" || trigger.FieldID != "" || trigger.StatusID != "" || trigger.WorkflowID != "" ||
		trigger.NodeID != "" || trigger.NodeIDs != nil || trigger.IncludeImported || trigger.Deadline != nil || trigger.Dwell != nil || trigger.Collection != nil || len(conditions) != 0 {
		return invalidAutomationDefinition("度量摘要仅支持定时循环，不能选择工作项或设置触发筛选")
	}
	if err := validateAutomationSchedule(*trigger.Schedule); err != nil {
		return err
	}
	if len(action.Charts) == 0 || len(action.Charts) > MaxMetricDigestCharts || action.TypeID != "" || action.Title != "" ||
		action.Values != nil || action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" ||
		action.Recipients != nil || action.NotificationTemplate != nil {
		return invalidAutomationDefinition("度量摘要须选择 1 至 10 张已保存图表和一个发送目标")
	}
	charts := make(map[string]bool, len(action.Charts))
	for _, ref := range action.Charts {
		if ref.Kind == metricChartDetailOwner || charts[ref.ChartID] || validateMetricChartRef(ref) != nil {
			return invalidAutomationDefinition("度量摘要须引用不同的项目视图、全景视图或看板图表")
		}
		charts[ref.ChartID] = true
	}
	if action.ChannelID != "" {
		if action.MemberIDs != nil || !ValidNotificationChannelID(action.ChannelID) {
			return invalidAutomationDefinition("度量摘要须选择一个有效的渠道，或者选择成员收件人")
		}
	} else if len(action.MemberIDs) == 0 || !validDefinitionIDs(action.MemberIDs, MaxMetricDigestMembers) {
		return invalidAutomationDefinition("度量摘要须选择 1 至 50 位不同的成员收件人，或者选择一个渠道")
	}
	return nil
}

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
