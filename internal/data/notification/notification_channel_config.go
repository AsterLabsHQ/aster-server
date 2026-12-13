package notification

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/url"
	"strings"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
)

type ChannelConfig struct {
	aead                   cipher.AEAD
	signingKey             []byte
	workItemURL            string
	organizationOrigin     func(context.Context, *sql.Tx, string) (string, error)
	validatePublicEndpoint func(context.Context, string) error
}

// NewChannelConfig configures the channel vault and public work-item link template.
// The automation process can enqueue without either setting.
func NewChannelConfig(signingKey []byte, workItemURLTemplate string) (ChannelConfig, error) {
	config := ChannelConfig{validatePublicEndpoint: webhook.ValidatePublicEndpoint}
	if len(signingKey) != 0 {
		if len(signingKey) != 32 {
			return ChannelConfig{}, errors.New("notification channel signing key must contain 32 bytes")
		}
		block, err := aes.NewCipher(deriveNotificationChannelKey(signingKey, "encryption"))
		if err != nil {
			return ChannelConfig{}, err
		}
		config.aead, err = cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return ChannelConfig{}, err
		}
		config.signingKey = deriveNotificationChannelKey(signingKey, "webhook-signing")
	}
	config.workItemURL = strings.TrimSpace(workItemURLTemplate)
	if config.workItemURL != "" && !validNotificationWorkItemURL(config.workItemURL) {
		return ChannelConfig{}, errors.New("notification work item URL template must be HTTPS and include {projectId} and {workItemId}")
	}
	return config, nil
}

// WorkItemURL returns the validated link template.
func (config ChannelConfig) WorkItemURL() string { return config.workItemURL }

// WithOrganizationOrigin binds delivery links to their target organization.
func (config ChannelConfig) WithOrganizationOrigin(resolve func(context.Context, *sql.Tx, string) (string, error)) ChannelConfig {
	config.organizationOrigin = resolve
	return config
}

func (config ChannelConfig) workItemTemplate(ctx context.Context, tx *sql.Tx, tenantID string) (string, error) {
	if config.organizationOrigin == nil || config.workItemURL == "" {
		return config.workItemURL, nil
	}
	origin, err := config.organizationOrigin(ctx, tx, tenantID)
	if err != nil {
		return "", err
	}
	template := strings.TrimPrefix(config.workItemURL, "https://")
	pathStart := strings.IndexAny(template, "/?#")
	if pathStart < 0 {
		return origin, nil
	}
	return origin + template[pathStart:], nil
}

// WithEndpointValidator replaces the outbound endpoint resolver on this configuration.
func (config ChannelConfig) WithEndpointValidator(validate func(context.Context, string) error) ChannelConfig {
	if validate != nil {
		config.validatePublicEndpoint = validate
	}
	return config
}

func deriveNotificationChannelKey(master []byte, purpose string) []byte {
	mac := hmac.New(sha256.New, master)
	mac.Write([]byte("ones-notification-channel-v1\x00" + purpose))
	return mac.Sum(nil)
}

func validNotificationWorkItemURL(pattern string) bool {
	if strings.Count(pattern, "{projectId}") != 1 || strings.Count(pattern, "{workItemId}") != 1 ||
		len(pattern) > maxNotificationChannelEndpointBytes {
		return false
	}
	const project, record = "ones-project-placeholder", "ones-record-placeholder"
	rendered := notificationmodel.WorkItemURL(pattern, project, record)
	parsed, err := url.Parse(rendered)
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() != "" && parsed.Opaque == "" &&
		parsed.User == nil &&
		!strings.Contains(parsed.Host, project) && !strings.Contains(parsed.Host, record) &&
		!strings.ContainsAny(rendered, "{}")
}

func (config ChannelConfig) seal(scope notificationChannelScope, field, value string) ([]byte, error) {
	if config.aead == nil {
		return nil, notificationChannelSigningUnavailable()
	}
	return config.aead.Seal(nil, nil, []byte(value), scope.associatedData(field)), nil
}

func (config ChannelConfig) open(scope notificationChannelScope, field string, sealed []byte) ([]byte, error) {
	if config.aead == nil {
		return nil, notificationChannelSigningUnavailable()
	}
	value, err := config.aead.Open(nil, nil, sealed, scope.associatedData(field))
	if err != nil {
		return nil, notificationChannelSigningUnavailable()
	}
	return value, nil
}

func (config ChannelConfig) deriveWebhookSecret(scope notificationChannelScope, seed []byte) []byte {
	return webhookbiz.DeriveSecret(config.signingKey, scope.tenantID+"\x00"+scope.spaceID+"\x00"+scope.channelID, seed)
}

type notificationChannelScope struct {
	tenantID  string
	spaceID   string
	channelID string
}

func (scope notificationChannelScope) associatedData(field string) []byte {
	return []byte("ones-notification-channel-v1\x00" + scope.tenantID + "\x00" + scope.spaceID + "\x00" + scope.channelID + "\x00" + field)
}
