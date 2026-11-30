package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"net/url"
	"strings"

	"ones.local/backend/internal/webhook"
)

type notificationChannelConfig struct {
	aead                   cipher.AEAD
	signingKey             []byte
	workItemURL            string
	validatePublicEndpoint func(context.Context, string) error
}

// WithNotificationChannels configures the channel vault and public work-item link template.
// The automation process can enqueue without either setting.
func WithNotificationChannels(signingKey []byte, workItemURLTemplate string) (StoreOption, error) {
	config := notificationChannelConfig{validatePublicEndpoint: webhook.ValidatePublicEndpoint}
	if len(signingKey) != 0 {
		if len(signingKey) != 32 {
			return nil, errors.New("notification channel signing key must contain 32 bytes")
		}
		block, err := aes.NewCipher(deriveNotificationChannelKey(signingKey, "encryption"))
		if err != nil {
			return nil, err
		}
		config.aead, err = cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return nil, err
		}
		config.signingKey = deriveNotificationChannelKey(signingKey, "webhook-signing")
	}
	config.workItemURL = strings.TrimSpace(workItemURLTemplate)
	if config.workItemURL != "" && !validNotificationWorkItemURL(config.workItemURL) {
		return nil, errors.New("notification work item URL template must be HTTPS and include {projectId} and {workItemId}")
	}
	return func(store *Store) { store.channels = config }, nil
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
	rendered := notificationWorkItemURL(pattern, project, record)
	parsed, err := url.Parse(rendered)
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() != "" && parsed.Opaque == "" &&
		parsed.User == nil &&
		!strings.Contains(parsed.Host, project) && !strings.Contains(parsed.Host, record) &&
		!strings.ContainsAny(rendered, "{}")
}

func notificationWorkItemURL(pattern, projectID, recordID string) string {
	return strings.NewReplacer("{projectId}", url.PathEscape(projectID), "{workItemId}", url.PathEscape(recordID)).Replace(pattern)
}

func (config notificationChannelConfig) seal(scope notificationChannelScope, field, value string) ([]byte, error) {
	if config.aead == nil {
		return nil, notificationChannelSigningUnavailable()
	}
	return config.aead.Seal(nil, nil, []byte(value), scope.associatedData(field)), nil
}

func (config notificationChannelConfig) open(scope notificationChannelScope, field string, sealed []byte) ([]byte, error) {
	if config.aead == nil {
		return nil, notificationChannelSigningUnavailable()
	}
	value, err := config.aead.Open(nil, nil, sealed, scope.associatedData(field))
	if err != nil {
		return nil, notificationChannelSigningUnavailable()
	}
	return value, nil
}

func (config notificationChannelConfig) deriveWebhookSecret(scope notificationChannelScope, seed []byte) []byte {
	return webhook.DeriveSecret(config.signingKey, scope.tenantID+"\x00"+scope.spaceID+"\x00"+scope.channelID, seed)
}

type notificationChannelScope struct {
	tenantID  string
	spaceID   string
	channelID string
}

func (scope notificationChannelScope) associatedData(field string) []byte {
	return []byte("ones-notification-channel-v1\x00" + scope.tenantID + "\x00" + scope.spaceID + "\x00" + scope.channelID + "\x00" + field)
}
