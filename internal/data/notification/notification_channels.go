package notification

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	notificationChannelWebhook          = "webhook"
	notificationChannelFeishu           = "feishu_bot"
	maxNotificationChannelEndpointBytes = 2048
	maxNotificationChannelSecretBytes   = 512
)

type notificationChannelRow struct {
	notificationbiz.NotificationChannel
	generation     int64
	endpointCipher []byte
	webhookSeed    []byte
	feishuCipher   []byte
}

const notificationChannelColumns = `id,space_id,name,kind,endpoint_host,enabled,
	(webhook_signing_seed IS NOT NULL OR feishu_secret_ciphertext IS NOT NULL),revision,created_at,updated_at`

func scanNotificationChannel(row platformdb.RowScanner) (notificationbiz.NotificationChannel, error) {
	var item notificationbiz.NotificationChannel
	err := scanNotificationChannelFields(row, &item)
	return item, err
}

func scanNotificationChannelFields(row platformdb.RowScanner, item *notificationbiz.NotificationChannel, extra ...any) error {
	fields := []any{&item.ID, &item.SpaceID, &item.Name, &item.Kind, &item.EndpointHost, &item.Enabled,
		&item.SigningConfigured, &item.Revision, &item.CreatedAt, &item.UpdatedAt}
	err := row.Scan(append(fields, extra...)...)
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
	return err
}

func notificationChannelMissing() error {
	return errs.NotFound("notification_channel_not_found", "通知渠道不存在或无法访问")
}

func invalidNotificationChannel() error {
	return errs.Invalid("invalid_notification_channel", "请提供有效的通知渠道配置")
}

func notificationChannelSigningUnavailable() error {
	return &errs.Error{Code: "notification_channel_signing_unavailable", Message: "通知渠道签名配置不可用", Status: 503}
}

func notificationChannelLinkUnavailable() error {
	return &errs.Error{Code: "notification_channel_link_unavailable", Message: "飞书通知需要配置可访问的工作项链接", Status: 503}
}

func (config ChannelConfig) requireChannelSetup(kind string) error {
	if config.aead == nil {
		return notificationChannelSigningUnavailable()
	}
	if kind == notificationChannelFeishu && config.workItemURL == "" {
		return notificationChannelLinkUnavailable()
	}
	return nil
}

func (s *Service) readSpaceNotificationChannels(ctx context.Context, actor authz.Subject, spaceID string, read func(authz.Context[sql.Tx]) error) error {
	return s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		authorization, err := s.collaborators.AuthorizeSpace(ctx, tx, actor, spaceID, false)
		if err != nil {
			return err
		}
		return read(authorization)
	})
}

func (s *Service) writeSpaceNotificationChannels(ctx context.Context, actor authz.Subject, spaceID string, write func(authz.Context[sql.Tx]) error) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		authorization, err := s.collaborators.AuthorizeSpace(ctx, tx, actor, spaceID, true)
		if err != nil {
			return err
		}
		return write(authorization)
	})
}

func (s *Service) ListSpaceNotificationChannels(ctx context.Context, actor authz.Subject, spaceID string) ([]notificationbiz.NotificationChannel, error) {
	var items []notificationbiz.NotificationChannel
	err := s.readSpaceNotificationChannels(ctx, actor, spaceID, func(authorization authz.Context[sql.Tx]) error {
		rows, err := authorization.Transaction().QueryContext(ctx, `SELECT `+notificationChannelColumns+`
			FROM notification_channels WHERE (tenant_id,space_id)=($1,$2) AND deleted_at IS NULL ORDER BY name,id`,
			authorization.TenantID(), authorization.SpaceID())
		if err != nil {
			return err
		}
		items, err = platformdb.ScanRows(rows, scanNotificationChannel)
		return err
	})
	return items, err
}

func (s *Service) GetSpaceNotificationChannel(ctx context.Context, actor authz.Subject, spaceID, channelID string) (notificationbiz.NotificationChannel, error) {
	return s.readSpaceNotificationChannel(ctx, actor, spaceID, channelID, nil)
}

func (s *Service) readSpaceNotificationChannel(ctx context.Context, actor authz.Subject, spaceID, channelID string,
	endpointCipher *[]byte,
) (notificationbiz.NotificationChannel, error) {
	if !notificationbiz.ValidNotificationChannelID(channelID) {
		return notificationbiz.NotificationChannel{}, notificationChannelMissing()
	}
	var item notificationbiz.NotificationChannel
	err := s.readSpaceNotificationChannels(ctx, actor, spaceID, func(authorization authz.Context[sql.Tx]) error {
		tx := authorization.Transaction()
		const where = " FROM notification_channels WHERE (tenant_id,space_id,id)=($1,$2,$3) AND deleted_at IS NULL"
		tenantID, scopedSpace := authorization.TenantID(), authorization.SpaceID()
		var err error
		if endpointCipher == nil {
			err = scanNotificationChannelFields(tx.QueryRowContext(ctx, "SELECT "+notificationChannelColumns+where, tenantID, scopedSpace, channelID), &item)
		} else {
			err = scanNotificationChannelFields(tx.QueryRowContext(ctx, "SELECT "+notificationChannelColumns+",endpoint_ciphertext"+where, tenantID, scopedSpace, channelID), &item, endpointCipher)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return notificationChannelMissing()
		}
		return err
	})
	return item, err
}

func (s *Service) ListProjectNotificationChannels(ctx context.Context, actor authz.Subject, projectID string) ([]notificationbiz.NotificationChannelChoice, error) {
	var items []notificationbiz.NotificationChannelChoice
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		authorization, err := s.collaborators.AuthorizeProject(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT c.id,c.name,c.kind FROM projects p
			JOIN notification_channels c ON (c.tenant_id,c.space_id)=(p.tenant_id,p.space_id)
			WHERE (p.tenant_id,p.id)=($1,$2) AND c.enabled AND c.deleted_at IS NULL ORDER BY c.name,c.id`,
			authorization.TenantID(), authorization.ProjectID())
		if err != nil {
			return err
		}
		items, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (notificationbiz.NotificationChannelChoice, error) {
			var item notificationbiz.NotificationChannelChoice
			err := row.Scan(&item.ID, &item.Name, &item.Kind)
			return item, err
		})
		return err
	})
	return items, err
}

func (config ChannelConfig) endpoint(ctx context.Context, value string) (string, string, error) {
	raw := strings.TrimSpace(value)
	endpoint, err := url.Parse(raw)
	if err != nil || len(raw) > maxNotificationChannelEndpointBytes || webhookbiz.ValidateEndpoint(raw) != nil {
		return "", "", errs.Invalid("invalid_notification_channel_endpoint", "通知渠道地址必须使用可解析到公网的 HTTPS 地址")
	}
	validation, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := config.validatePublicEndpoint(validation, raw); err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return "", "", errs.Invalid("invalid_notification_channel_endpoint", "通知渠道地址必须使用可解析到公网的 HTTPS 地址")
	}
	return raw, strings.ToLower(endpoint.Hostname()), nil
}

func validChannelName(value string, max int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= max
}

func validFeishuChannelSecret(value string) bool {
	return len(value) <= maxNotificationChannelSecretBytes && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}

func newNotificationChannelSigningSeed() []byte {
	seed := make([]byte, 32)
	rand.Read(seed)
	return seed
}

func (s *Service) CreateSpaceNotificationChannel(ctx context.Context, actor authz.Subject, requestID, spaceID string,
	input notificationbiz.CreateNotificationChannelInput,
) (notificationbiz.NotificationChannelResult, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !validChannelName(input.Name, 120) || (input.Kind != notificationChannelWebhook && input.Kind != notificationChannelFeishu) ||
		(input.SigningSecret != "" && (input.Kind != notificationChannelFeishu || !validFeishuChannelSecret(input.SigningSecret))) {
		return notificationbiz.NotificationChannelResult{}, invalidNotificationChannel()
	}
	if err := s.readSpaceNotificationChannels(ctx, actor, spaceID, func(authz.Context[sql.Tx]) error { return nil }); err != nil {
		return notificationbiz.NotificationChannelResult{}, err
	}
	if err := s.channels.requireChannelSetup(input.Kind); err != nil {
		return notificationbiz.NotificationChannelResult{}, err
	}
	endpoint, host, err := s.channels.endpoint(ctx, input.EndpointURL)
	if err != nil {
		return notificationbiz.NotificationChannelResult{}, err
	}
	channelID, err := platformid.NewString()
	if err != nil {
		return notificationbiz.NotificationChannelResult{}, err
	}
	scope := notificationChannelScope{tenantID: actor.TenantID(), spaceID: spaceID, channelID: channelID}
	ciphertext, err := s.channels.seal(scope, "endpoint", endpoint)
	if err != nil {
		return notificationbiz.NotificationChannelResult{}, err
	}
	var result notificationbiz.NotificationChannelResult
	var seed, secret []byte
	if input.Kind == notificationChannelWebhook {
		seed = newNotificationChannelSigningSeed()
		result.WebhookSecret = webhookbiz.FormatSecret(s.channels.deriveWebhookSecret(scope, seed))
	} else if input.SigningSecret != "" {
		secret, err = s.channels.seal(scope, "feishu-signing", input.SigningSecret)
		if err != nil {
			return notificationbiz.NotificationChannelResult{}, err
		}
	}
	enabled := input.Enabled == nil || *input.Enabled
	err = s.writeSpaceNotificationChannels(ctx, actor, spaceID, func(authorization authz.Context[sql.Tx]) error {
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
		return s.collaborators.AppendAudit(ctx, tx, actor, requestID, result.Channel, "created", false)
	})
	if err != nil {
		return notificationbiz.NotificationChannelResult{}, err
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
	return errs.Conflict("stale_revision", "通知渠道已更新，请刷新后重试")
}

func cancelChannelDeliveries(ctx context.Context, tx *sql.Tx, scope notificationChannelScope) error {
	_, err := tx.ExecContext(ctx, `UPDATE notification_channel_deliveries
		SET status='canceled',failure_reason='channel_changed',finished_at=statement_timestamp(),
			next_attempt_at=NULL,lease_token=NULL,lease_expires_at=NULL
		WHERE (tenant_id,space_id,channel_id)=($1,$2,$3) AND status IN ('pending','retrying','leased')`,
		scope.tenantID, scope.spaceID, scope.channelID)
	return err
}
