package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/notificationkit"
)

// AuthorizeSpaceNotificationChannelsTx applies the legacy directory and space locks.
func AuthorizeSpaceNotificationChannelsTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, spaceID string, write bool) (authz.Context, error) {
	if subject.Kind() != authz.Member {
		return authz.Context{}, applicationOperationForbidden()
	}
	actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	return authorizeSpaceNotificationChannels(ctx, tx, actor, spaceID, write)
}

// AuthorizeProjectNotificationChannelsTx requires the direct project-admin grant.
func AuthorizeProjectNotificationChannelsTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) (authz.Context, error) {
	if subject.Kind() != authz.Member {
		return authz.Context{}, applicationOperationForbidden()
	}
	actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return authz.Context{}, err
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context{}, missing("project_not_found", "项目不存在或无法访问")
	}
	authorization, err := authz.NewProjectContext(tx, subject, actor.TenantID, projectID, projectNotificationChannelChoicesPermission)
	if err != nil {
		return authz.Context{}, err
	}
	_, err = requireConfigAdmin(ctx, authorization.Transaction(), actor, authorization.ProjectID(), false)
	return authorization, err
}

// AppendNotificationChannelAuditTx records the channel event in the owning space's outbox.
func AppendNotificationChannelAuditTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID string, item notificationkit.NotificationChannel, operation string, invalidated bool) error {
	actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID}
	data := map[string]any{"kind": item.Kind, "enabled": item.Enabled, "deliveryConfigurationChanged": invalidated}
	return appendSpaceEvent(ctx, tx, actor, item.SpaceID, "space.notification_channel_"+operation,
		eventResource{Type: "notification_channel", ID: item.ID, Revision: item.Revision}, item.UpdatedAt, data, data)
}

// CheckNotificationAutomationGrantTx rechecks the rule's saved authorization.
func CheckNotificationAutomationGrantTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64) error {
	_, err := readAutomationGrant(ctx, tx, tenantID, projectID, installationID, authorizationID, true)
	return err
}

// LoadNotificationMetricDigestTx locks the authority on the worker's snapshot
// and returns a renderer bound to that transaction.
func LoadNotificationMetricDigestTx(holidays RegionalHolidayReader) func(context.Context, *sql.Tx, notificationkit.MetricDigestRequest) (func(string) (notificationkit.Content, error), error) {
	return func(ctx context.Context, tx *sql.Tx, request notificationkit.MetricDigestRequest) (func(string) (notificationkit.Content, error), error) {
		var action AutomationAction
		if err := json.Unmarshal(request.Action, &action); err != nil {
			return nil, err
		}
		authority, err := loadMetricDigestChannelAuthority(ctx, tx, request.TenantID, request.ProjectID, request.SpaceID,
			request.InstallationID, request.PublisherID, request.AuthorizationID, action.Charts)
		if err != nil {
			return nil, err
		}
		return func(baseURL string) (notificationkit.Content, error) {
			if !authority.matches(tx, request.TenantID, request.ProjectID, request.SpaceID) {
				return notificationkit.Content{}, automationAuthorityUnavailable()
			}
			authority.holidays = holidays
			result, err := renderMetricDigest(request.Title, authority.charts, request.ScheduledFor.Time, baseURL,
				func(ref MetricChartRef) (savedMetricChartData, error) {
					return authority.readChart(ctx, tx, ref)
				})
			return notificationkit.Content{Title: result.Title, MetricDigest: result.MetricDigest}, err
		}, nil
	}
}

const automationNotificationChannelUnavailableCode = "automation_notification_channel_unavailable"

func ValidNotificationChannelID(value string) bool {
	return validSystemID(value)
}

func automationNotificationChannelUnavailable() error {
	return invalid(automationNotificationChannelUnavailableCode, "请选择项目所属空间内已启用的通知渠道")
}

type notificationChannelReference struct {
	spaceID    string
	kind       string
	generation int64
}

func requireProjectNotificationChannel(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string,
	lock bool,
) (notificationChannelReference, error) {
	var reference notificationChannelReference
	if !ValidNotificationChannelID(channelID) {
		return reference, automationNotificationChannelUnavailable()
	}
	query := `SELECT c.space_id,c.kind,c.generation FROM projects p
		JOIN notification_channels c ON (c.tenant_id,c.space_id)=(p.tenant_id,p.space_id)
		WHERE (p.tenant_id,p.id,c.id)=($1,$2,$3) AND project_scope_is_active(p.tenant_id,p.id)
			AND c.enabled AND c.deleted_at IS NULL`
	if lock {
		query += ` FOR SHARE OF c`
	}
	err := tx.QueryRowContext(ctx, query, tenantID, projectID, channelID).Scan(&reference.spaceID, &reference.kind, &reference.generation)
	if errors.Is(err, sql.ErrNoRows) {
		return reference, automationNotificationChannelUnavailable()
	}
	return reference, err
}
