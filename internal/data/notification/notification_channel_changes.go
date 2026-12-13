package notification

import (
	"context"
	"database/sql"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
)

func (s *Service) UpdateSpaceNotificationChannel(ctx context.Context, actor authz.Subject, requestID, spaceID, channelID string,
	input notificationbiz.UpdateNotificationChannelInput,
) (notificationbiz.NotificationChannelResult, error) {
	if input.ExpectedRevision < 1 {
		return notificationbiz.NotificationChannelResult{}, errs.Invalid("invalid_revision", "请提供当前通知渠道修订号")
	}
	enabling := input.Enabled != nil && *input.Enabled
	var storedEndpoint []byte
	var readEndpoint *[]byte
	if enabling && input.EndpointURL == nil {
		readEndpoint = &storedEndpoint
	}
	current, err := s.readSpaceNotificationChannel(ctx, actor, spaceID, channelID, readEndpoint)
	if err != nil {
		return notificationbiz.NotificationChannelResult{}, err
	}
	if current.Revision != input.ExpectedRevision {
		return notificationbiz.NotificationChannelResult{}, staleNotificationChannel()
	}
	if (input.SigningSecret != nil && (current.Kind != notificationChannelFeishu || !validFeishuChannelSecret(*input.SigningSecret))) ||
		(input.RotateWebhookSecret && current.Kind != notificationChannelWebhook) {
		return notificationbiz.NotificationChannelResult{}, invalidNotificationChannel()
	}
	name := current.Name
	if input.Name != nil {
		name = strings.TrimSpace(*input.Name)
		if !validChannelName(name, 120) {
			return notificationbiz.NotificationChannelResult{}, invalidNotificationChannel()
		}
	}
	if input.EndpointURL != nil || input.SigningSecret != nil || input.RotateWebhookSecret || enabling {
		if err := s.channels.requireChannelSetup(current.Kind); err != nil {
			return notificationbiz.NotificationChannelResult{}, err
		}
	}
	scope := notificationChannelScope{tenantID: actor.TenantID(), spaceID: spaceID, channelID: channelID}
	var endpoint, host string
	if input.EndpointURL != nil {
		endpoint, host, err = s.channels.endpoint(ctx, *input.EndpointURL)
		if err != nil {
			return notificationbiz.NotificationChannelResult{}, err
		}
	} else if enabling && !current.Enabled {
		plaintext, err := s.channels.open(scope, "endpoint", storedEndpoint)
		if err != nil {
			return notificationbiz.NotificationChannelResult{}, err
		}
		if _, _, err := s.channels.endpoint(ctx, string(plaintext)); err != nil {
			return notificationbiz.NotificationChannelResult{}, err
		}
	}
	var result notificationbiz.NotificationChannelResult
	err = s.writeSpaceNotificationChannels(ctx, actor, spaceID, func(authorization authz.Context[sql.Tx]) error {
		tx := authorization.Transaction()
		scope := notificationChannelScope{tenantID: authorization.TenantID(), spaceID: authorization.SpaceID(), channelID: channelID}
		item, err := lockNotificationChannel(ctx, tx, scope, input.ExpectedRevision)
		if err != nil {
			return err
		}
		result.Channel = item.NotificationChannel
		endpointChanged := false
		if endpoint != "" {
			endpointChanged, err = s.updateChannelEndpoint(scope, &item, endpoint, host)
			if err != nil {
				return err
			}
		}
		signingChanged := input.RotateWebhookSecret
		if input.SigningSecret != nil {
			signingChanged, err = s.updateFeishuChannelSecret(scope, &item, *input.SigningSecret)
			if err != nil {
				return err
			}
		}
		if input.RotateWebhookSecret {
			item.webhookSeed = newNotificationChannelSigningSeed()
			result.WebhookSecret = webhookbiz.FormatSecret(s.channels.deriveWebhookSecret(scope, item.webhookSeed))
		}
		enabled := item.Enabled
		if input.Enabled != nil {
			enabled = *input.Enabled
		}
		invalidated := endpointChanged || signingChanged || enabled != item.Enabled
		if name == item.Name && !invalidated {
			return nil
		}
		if invalidated {
			item.generation++
		}
		result.Channel, err = scanNotificationChannel(tx.QueryRowContext(ctx, `UPDATE notification_channels
			SET name=$4,endpoint_host=$5,endpoint_ciphertext=$6,webhook_signing_seed=$7,feishu_secret_ciphertext=$8,
				enabled=$9,generation=$10,revision=revision+1,updated_by_member_id=$11,
				updated_at=GREATEST(updated_at,statement_timestamp())
			WHERE (tenant_id,space_id,id)=($1,$2,$3) RETURNING `+notificationChannelColumns,
			scope.tenantID, scope.spaceID, scope.channelID, name, item.EndpointHost, item.endpointCipher,
			item.webhookSeed, item.feishuCipher, enabled, item.generation, authorization.Subject().MemberID()))
		if err != nil {
			return err
		}
		if invalidated {
			if err := cancelChannelDeliveries(ctx, tx, scope); err != nil {
				return err
			}
		}
		return s.collaborators.AppendAudit(ctx, tx, actor, requestID, result.Channel, "updated", invalidated)
	})
	if err != nil {
		return notificationbiz.NotificationChannelResult{}, err
	}
	return result, nil
}

func (s *Service) updateChannelEndpoint(scope notificationChannelScope, item *notificationChannelRow, endpoint, host string) (bool, error) {
	previous, err := s.channels.open(scope, "endpoint", item.endpointCipher)
	if err != nil || string(previous) == endpoint {
		return false, err
	}
	item.EndpointHost = host
	item.endpointCipher, err = s.channels.seal(scope, "endpoint", endpoint)
	return err == nil, err
}

func (s *Service) updateFeishuChannelSecret(scope notificationChannelScope, item *notificationChannelRow, secret string) (bool, error) {
	var previous []byte
	var err error
	if len(item.feishuCipher) != 0 {
		previous, err = s.channels.open(scope, "feishu-signing", item.feishuCipher)
	}
	if err != nil || string(previous) == secret {
		return false, err
	}
	item.feishuCipher = nil
	if secret != "" {
		item.feishuCipher, err = s.channels.seal(scope, "feishu-signing", secret)
	}
	return err == nil, err
}

func (s *Service) DeleteSpaceNotificationChannel(ctx context.Context, actor authz.Subject, requestID, spaceID, channelID string, revision int64) error {
	if !notificationbiz.ValidNotificationChannelID(channelID) {
		return notificationChannelMissing()
	}
	if revision < 1 {
		return errs.Invalid("invalid_revision", "请提供当前通知渠道修订号")
	}
	return s.writeSpaceNotificationChannels(ctx, actor, spaceID, func(authorization authz.Context[sql.Tx]) error {
		tx := authorization.Transaction()
		scope := notificationChannelScope{tenantID: authorization.TenantID(), spaceID: authorization.SpaceID(), channelID: channelID}
		if _, err := lockNotificationChannel(ctx, tx, scope, revision); err != nil {
			return err
		}
		item, err := scanNotificationChannel(tx.QueryRowContext(ctx, `UPDATE notification_channels
			SET enabled=false,revision=revision+1,generation=generation+1,updated_by_member_id=$4,deleted_by_member_id=$4,
				updated_at=GREATEST(updated_at,statement_timestamp()),deleted_at=GREATEST(updated_at,statement_timestamp())
			WHERE (tenant_id,space_id,id)=($1,$2,$3) RETURNING `+notificationChannelColumns,
			scope.tenantID, scope.spaceID, scope.channelID, authorization.Subject().MemberID()))
		if err != nil {
			return err
		}
		if err := cancelChannelDeliveries(ctx, tx, scope); err != nil {
			return err
		}
		return s.collaborators.AppendAudit(ctx, tx, actor, requestID, item, "deleted", true)
	})
}
