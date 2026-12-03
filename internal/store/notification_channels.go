package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/webhook"
)

const (
	notificationChannelWebhook                   = "webhook"
	notificationChannelFeishu                    = "feishu_bot"
	maxNotificationChannelEndpointBytes          = 2048
	maxNotificationChannelSecretBytes            = 512
	automationNotificationChannelUnavailableCode = "automation_notification_channel_unavailable"
)

type NotificationChannel struct {
	ID                string    `json:"id"`
	SpaceID           string    `json:"spaceId"`
	Name              string    `json:"name"`
	Kind              string    `json:"kind"`
	EndpointHost      string    `json:"endpointHost"`
	Enabled           bool      `json:"enabled"`
	SigningConfigured bool      `json:"signingConfigured"`
	Revision          int64     `json:"revision"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

type NotificationChannelChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type NotificationChannelResult struct {
	Channel       NotificationChannel `json:"channel"`
	WebhookSecret string              `json:"webhookSecret,omitempty"`
}

type CreateNotificationChannelInput struct {
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	EndpointURL   string `json:"endpointUrl"`
	SigningSecret string `json:"signingSecret,omitempty"`
	Enabled       *bool  `json:"enabled,omitempty"`
}

type UpdateNotificationChannelInput struct {
	ExpectedRevision    int64   `json:"expectedRevision"`
	Name                *string `json:"name,omitempty"`
	EndpointURL         *string `json:"endpointUrl,omitempty"`
	SigningSecret       *string `json:"signingSecret,omitempty"`
	Enabled             *bool   `json:"enabled,omitempty"`
	RotateWebhookSecret bool    `json:"rotateWebhookSecret,omitempty"`
}

type notificationChannelRow struct {
	NotificationChannel
	generation     int64
	endpointCipher []byte
	webhookSeed    []byte
	feishuCipher   []byte
}

const notificationChannelColumns = `id,space_id,name,kind,endpoint_host,enabled,
	(webhook_signing_seed IS NOT NULL OR feishu_secret_ciphertext IS NOT NULL),revision,created_at,updated_at`

func scanNotificationChannel(row scanner) (NotificationChannel, error) {
	var item NotificationChannel
	err := scanNotificationChannelFields(row, &item)
	return item, err
}

func scanNotificationChannelFields(row scanner, item *NotificationChannel, extra ...any) error {
	fields := []any{&item.ID, &item.SpaceID, &item.Name, &item.Kind, &item.EndpointHost, &item.Enabled,
		&item.SigningConfigured, &item.Revision, &item.CreatedAt, &item.UpdatedAt}
	err := row.Scan(append(fields, extra...)...)
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
	return err
}

func ValidNotificationChannelID(value string) bool {
	return validSystemID(value)
}

func notificationChannelMissing() error {
	return missing("notification_channel_not_found", "通知渠道不存在或无法访问")
}

func invalidNotificationChannel() error {
	return invalid("invalid_notification_channel", "请提供有效的通知渠道配置")
}

func notificationChannelSigningUnavailable() error {
	return &Error{Code: "notification_channel_signing_unavailable", Message: "通知渠道签名配置不可用", Status: 503}
}

func notificationChannelLinkUnavailable() error {
	return &Error{Code: "notification_channel_link_unavailable", Message: "飞书通知需要配置可访问的工作项链接", Status: 503}
}

func automationNotificationChannelUnavailable() error {
	return invalid(automationNotificationChannelUnavailableCode, "请选择项目所属空间内已启用的通知渠道")
}

func (config notificationChannelConfig) requireChannelSetup(kind string) error {
	if config.aead == nil {
		return notificationChannelSigningUnavailable()
	}
	if kind == notificationChannelFeishu && config.workItemURL == "" {
		return notificationChannelLinkUnavailable()
	}
	return nil
}

func (s *Store) readSpaceNotificationChannels(ctx context.Context, actor Principal, spaceID string, read func(authz.Context) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	authorization, err := authorizeSpaceNotificationChannels(ctx, tx, actor, spaceID, false)
	if err != nil {
		return err
	}
	if err := read(authorization); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) writeSpaceNotificationChannels(ctx context.Context, actor Principal, spaceID string, write func(authz.Context) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	authorization, err := authorizeSpaceNotificationChannels(ctx, tx, actor, spaceID, true)
	if err != nil {
		return err
	}
	if err := write(authorization); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListSpaceNotificationChannels(ctx context.Context, actor Principal, spaceID string) ([]NotificationChannel, error) {
	var items []NotificationChannel
	err := s.readSpaceNotificationChannels(ctx, actor, spaceID, func(authorization authz.Context) error {
		var err error
		items, err = queryRows(ctx, authorization.Transaction(), scanNotificationChannel, `SELECT `+notificationChannelColumns+`
			FROM notification_channels WHERE (tenant_id,space_id)=($1,$2) AND deleted_at IS NULL ORDER BY name,id`,
			authorization.TenantID(), authorization.SpaceID())
		return err
	})
	return sliceOrEmpty(items), err
}

func (s *Store) GetSpaceNotificationChannel(ctx context.Context, actor Principal, spaceID, channelID string) (NotificationChannel, error) {
	return s.readSpaceNotificationChannel(ctx, actor, spaceID, channelID, nil)
}

func (s *Store) readSpaceNotificationChannel(ctx context.Context, actor Principal, spaceID, channelID string,
	endpointCipher *[]byte,
) (NotificationChannel, error) {
	if !ValidNotificationChannelID(channelID) {
		return NotificationChannel{}, notificationChannelMissing()
	}
	var item NotificationChannel
	err := s.readSpaceNotificationChannels(ctx, actor, spaceID, func(authorization authz.Context) error {
		columns := notificationChannelColumns
		var extra []any
		if endpointCipher != nil {
			columns += ",endpoint_ciphertext"
			extra = append(extra, endpointCipher)
		}
		err := scanNotificationChannelFields(authorization.Transaction().QueryRowContext(ctx, `SELECT `+columns+`
			FROM notification_channels WHERE (tenant_id,space_id,id)=($1,$2,$3) AND deleted_at IS NULL`,
			authorization.TenantID(), authorization.SpaceID(), channelID), &item, extra...)
		if errors.Is(err, sql.ErrNoRows) {
			return notificationChannelMissing()
		}
		return err
	})
	return item, err
}

func (s *Store) ListProjectNotificationChannels(ctx context.Context, actor Principal, projectID string) ([]NotificationChannelChoice, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	subject, err := authorizeNotificationMember(ctx, tx, actor)
	if err != nil {
		return nil, err
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return nil, missing("project_not_found", "项目不存在或无法访问")
	}
	authorization, err := authz.NewProjectContext(tx, subject, actor.TenantID, projectID, projectNotificationChannelChoicesPermission)
	if err != nil {
		return nil, err
	}
	if _, err := requireConfigAdmin(ctx, authorization.Transaction(), actor, authorization.ProjectID(), false); err != nil {
		return nil, err
	}
	items, err := queryRows(ctx, authorization.Transaction(), func(row scanner) (NotificationChannelChoice, error) {
		var result NotificationChannelChoice
		err := row.Scan(&result.ID, &result.Name, &result.Kind)
		return result, err
	}, `SELECT c.id,c.name,c.kind FROM projects p JOIN notification_channels c ON (c.tenant_id,c.space_id)=(p.tenant_id,p.space_id)
		WHERE (p.tenant_id,p.id)=($1,$2) AND c.enabled AND c.deleted_at IS NULL ORDER BY c.name,c.id`, authorization.TenantID(), authorization.ProjectID())
	if err != nil {
		return nil, err
	}
	return sliceOrEmpty(items), tx.Commit()
}

func (config notificationChannelConfig) endpoint(ctx context.Context, value string) (string, string, error) {
	raw := strings.TrimSpace(value)
	endpoint, err := url.Parse(raw)
	if err != nil || len(raw) > maxNotificationChannelEndpointBytes || webhook.ValidateEndpoint(raw) != nil {
		return "", "", invalid("invalid_notification_channel_endpoint", "通知渠道地址必须使用可解析到公网的 HTTPS 地址")
	}
	validation, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := config.validatePublicEndpoint(validation, raw); err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return "", "", invalid("invalid_notification_channel_endpoint", "通知渠道地址必须使用可解析到公网的 HTTPS 地址")
	}
	return raw, strings.ToLower(endpoint.Hostname()), nil
}

func validFeishuChannelSecret(value string) bool {
	return len(value) <= maxNotificationChannelSecretBytes && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}

func newNotificationChannelSigningSeed() []byte {
	seed := make([]byte, 32)
	rand.Read(seed)
	return seed
}

func (s *Store) CreateSpaceNotificationChannel(ctx context.Context, actor Principal, spaceID string,
	input CreateNotificationChannelInput,
) (NotificationChannelResult, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !configText(input.Name, 120) || (input.Kind != notificationChannelWebhook && input.Kind != notificationChannelFeishu) ||
		(input.SigningSecret != "" && (input.Kind != notificationChannelFeishu || !validFeishuChannelSecret(input.SigningSecret))) {
		return NotificationChannelResult{}, invalidNotificationChannel()
	}
	if err := s.readSpaceNotificationChannels(ctx, actor, spaceID, func(authz.Context) error { return nil }); err != nil {
		return NotificationChannelResult{}, err
	}
	if err := s.channels.requireChannelSetup(input.Kind); err != nil {
		return NotificationChannelResult{}, err
	}
	endpoint, host, err := s.channels.endpoint(ctx, input.EndpointURL)
	if err != nil {
		return NotificationChannelResult{}, err
	}
	channelID, err := newSystemID()
	if err != nil {
		return NotificationChannelResult{}, err
	}
	scope := notificationChannelScope{tenantID: actor.TenantID, spaceID: spaceID, channelID: channelID}
	ciphertext, err := s.channels.seal(scope, "endpoint", endpoint)
	if err != nil {
		return NotificationChannelResult{}, err
	}
	var result NotificationChannelResult
	var seed, secret []byte
	if input.Kind == notificationChannelWebhook {
		seed = newNotificationChannelSigningSeed()
		result.WebhookSecret = webhook.FormatSecret(s.channels.deriveWebhookSecret(scope, seed))
	} else if input.SigningSecret != "" {
		secret, err = s.channels.seal(scope, "feishu-signing", input.SigningSecret)
		if err != nil {
			return NotificationChannelResult{}, err
		}
	}
	enabled := input.Enabled == nil || *input.Enabled
	err = s.writeSpaceNotificationChannels(ctx, actor, spaceID, func(authorization authz.Context) error {
		tx := authorization.Transaction()
		var err error
		result.Channel, err = scanNotificationChannel(tx.QueryRowContext(ctx, `INSERT INTO notification_channels
			(tenant_id,space_id,id,name,kind,endpoint_host,endpoint_ciphertext,webhook_signing_seed,feishu_secret_ciphertext,
			 enabled,created_by_member_id,updated_by_member_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11) RETURNING `+notificationChannelColumns,
			authorization.TenantID(), authorization.SpaceID(), channelID, input.Name, input.Kind, host, ciphertext, seed, secret, enabled,
			authorization.Subject().MemberID()))
		if err != nil {
			return err
		}
		return appendNotificationChannelAudit(ctx, tx, actor, result.Channel, "created", false)
	})
	if err != nil {
		return NotificationChannelResult{}, err
	}
	return result, nil
}

func lockNotificationChannel(ctx context.Context, tx *sql.Tx, scope notificationChannelScope, revision int64) (notificationChannelRow, error) {
	var item notificationChannelRow
	err := scanNotificationChannelFields(tx.QueryRowContext(ctx, `SELECT `+notificationChannelColumns+`,
		generation,endpoint_ciphertext,webhook_signing_seed,feishu_secret_ciphertext
		FROM notification_channels WHERE (tenant_id,space_id,id)=($1,$2,$3) AND deleted_at IS NULL FOR UPDATE`,
		scope.tenantID, scope.spaceID, scope.channelID), &item.NotificationChannel,
		&item.generation, &item.endpointCipher, &item.webhookSeed, &item.feishuCipher)
	if errors.Is(err, sql.ErrNoRows) {
		return item, notificationChannelMissing()
	}
	if err == nil && item.Revision != revision {
		return item, staleNotificationChannel()
	}
	return item, err
}

func staleNotificationChannel() error {
	return conflict("stale_revision", "通知渠道已更新，请刷新后重试")
}

func appendNotificationChannelAudit(ctx context.Context, tx *sql.Tx, actor Principal, item NotificationChannel, operation string, invalidated bool) error {
	data := map[string]any{"kind": item.Kind, "enabled": item.Enabled, "deliveryConfigurationChanged": invalidated}
	return appendSpaceEvent(ctx, tx, actor, item.SpaceID, "space.notification_channel_"+operation,
		eventResource{Type: "notification_channel", ID: item.ID, Revision: item.Revision}, item.UpdatedAt, data, data)
}

func cancelChannelDeliveries(ctx context.Context, tx *sql.Tx, scope notificationChannelScope) error {
	_, err := tx.ExecContext(ctx, `UPDATE notification_channel_deliveries
		SET status='canceled',failure_reason='channel_changed',finished_at=statement_timestamp(),
			next_attempt_at=NULL,lease_token=NULL,lease_expires_at=NULL
		WHERE (tenant_id,space_id,channel_id)=($1,$2,$3) AND status IN ('pending','retrying','leased')`,
		scope.tenantID, scope.spaceID, scope.channelID)
	return err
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
