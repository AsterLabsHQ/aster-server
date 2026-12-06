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

type (
	NotificationChannel            = notificationkit.NotificationChannel
	NotificationChannelChoice      = notificationkit.NotificationChannelChoice
	NotificationChannelResult      = notificationkit.NotificationChannelResult
	CreateNotificationChannelInput = notificationkit.CreateNotificationChannelInput
	UpdateNotificationChannelInput = notificationkit.UpdateNotificationChannelInput
)

// notificationChannels bridges the existing Store API until the HTTP adapter mounts the domain.
type notificationChannels interface {
	ListSpaceNotificationChannels(context.Context, authz.Subject, string) ([]NotificationChannel, error)
	GetSpaceNotificationChannel(context.Context, authz.Subject, string, string) (NotificationChannel, error)
	CreateSpaceNotificationChannel(context.Context, authz.Subject, string, string, CreateNotificationChannelInput) (NotificationChannelResult, error)
	UpdateSpaceNotificationChannel(context.Context, authz.Subject, string, string, string, UpdateNotificationChannelInput) (NotificationChannelResult, error)
	DeleteSpaceNotificationChannel(context.Context, authz.Subject, string, string, string, int64) error
	ListProjectNotificationChannels(context.Context, authz.Subject, string) ([]NotificationChannelChoice, error)
}

// WithNotificationChannelsService connects the transitional Store API to channel commands.
func WithNotificationChannelsService(channels notificationChannels, workItemURL string) StoreOption {
	return func(s *Store) {
		s.channels = channels
		s.notificationWorkItemURL = workItemURL
	}
}

func (s *Store) channelSubject(actor Principal) (authz.Subject, error) {
	if actor.IsApplication() {
		return authz.Subject{}, applicationOperationForbidden()
	}
	if s.channels == nil {
		return authz.Subject{}, errors.New("notification channel service is required")
	}
	return actor.AuthorizationSubject()
}

func (s *Store) ListSpaceNotificationChannels(ctx context.Context, actor Principal, spaceID string) ([]NotificationChannel, error) {
	subject, err := s.channelSubject(actor)
	if err != nil {
		return nil, err
	}
	return s.channels.ListSpaceNotificationChannels(ctx, subject, spaceID)
}

func (s *Store) GetSpaceNotificationChannel(ctx context.Context, actor Principal, spaceID, channelID string) (NotificationChannel, error) {
	subject, err := s.channelSubject(actor)
	if err != nil {
		return NotificationChannel{}, err
	}
	return s.channels.GetSpaceNotificationChannel(ctx, subject, spaceID, channelID)
}

func (s *Store) CreateSpaceNotificationChannel(ctx context.Context, actor Principal, spaceID string, input CreateNotificationChannelInput) (NotificationChannelResult, error) {
	subject, err := s.channelSubject(actor)
	if err != nil {
		return NotificationChannelResult{}, err
	}
	return s.channels.CreateSpaceNotificationChannel(ctx, subject, actor.RequestID, spaceID, input)
}

func (s *Store) UpdateSpaceNotificationChannel(ctx context.Context, actor Principal, spaceID, channelID string, input UpdateNotificationChannelInput) (NotificationChannelResult, error) {
	subject, err := s.channelSubject(actor)
	if err != nil {
		return NotificationChannelResult{}, err
	}
	return s.channels.UpdateSpaceNotificationChannel(ctx, subject, actor.RequestID, spaceID, channelID, input)
}

func (s *Store) DeleteSpaceNotificationChannel(ctx context.Context, actor Principal, spaceID, channelID string, revision int64) error {
	subject, err := s.channelSubject(actor)
	if err != nil {
		return err
	}
	return s.channels.DeleteSpaceNotificationChannel(ctx, subject, actor.RequestID, spaceID, channelID, revision)
}

func (s *Store) ListProjectNotificationChannels(ctx context.Context, actor Principal, projectID string) ([]NotificationChannelChoice, error) {
	subject, err := s.channelSubject(actor)
	if err != nil {
		return nil, err
	}
	return s.channels.ListProjectNotificationChannels(ctx, subject, projectID)
}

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
func AppendNotificationChannelAuditTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID string, item NotificationChannel, operation string, invalidated bool) error {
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
func LoadNotificationMetricDigestTx(holidays RegionalHolidayReader) func(context.Context, *sql.Tx, notificationkit.MetricDigestRequest) (func(string) (notificationkit.ChannelContent, error), error) {
	return func(ctx context.Context, tx *sql.Tx, request notificationkit.MetricDigestRequest) (func(string) (notificationkit.ChannelContent, error), error) {
		var action AutomationAction
		if err := json.Unmarshal(request.Action, &action); err != nil {
			return nil, err
		}
		authority, err := loadMetricDigestChannelAuthority(ctx, tx, request.TenantID, request.ProjectID, request.SpaceID,
			request.InstallationID, request.PublisherID, request.AuthorizationID, action.Charts)
		if err != nil {
			return nil, err
		}
		return func(baseURL string) (notificationkit.ChannelContent, error) {
			if !authority.matches(tx, request.TenantID, request.ProjectID, request.SpaceID) {
				return notificationkit.ChannelContent{}, automationAuthorityUnavailable()
			}
			authority.holidays = holidays
			result, err := renderMetricDigest(request.Title, authority.charts, request.ScheduledFor.Time, baseURL,
				func(ref MetricChartRef) (savedMetricChartData, error) {
					return authority.readChart(ctx, tx, ref)
				})
			return notificationkit.ChannelContent{Title: result.Title, MetricDigest: result.MetricDigest}, err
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
