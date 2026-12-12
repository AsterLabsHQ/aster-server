package notificationcontract

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/platform/errs"
)

const (
	ActionPurpose      = "ones.notification.node-intent"
	ActionTokenVersion = 3
	ActionTokenPrefix  = "v3."
)

// ActionClaims are the signed claims embedded in a member notification action token.
type ActionClaims struct {
	Version        int                `json:"version"`
	Purpose        string             `json:"purpose"`
	TenantID       string             `json:"tenantId"`
	MemberID       string             `json:"memberId"`
	NotificationID string             `json:"notificationId"`
	ProjectID      string             `json:"projectId"`
	WorkItemID     string             `json:"workItemId"`
	NodeID         string             `json:"nodeId"`
	Attempt        int                `json:"attempt"`
	Revision       RecordNodeRevision `json:"revision"`
	Action         string             `json:"action"`
	TargetNodeID   string             `json:"targetNodeId,omitempty"`
	ExpiresAt      int64              `json:"exp"`
}

// NodeActionMAC computes the HMAC-SHA256 digest binding a notification action payload to its seed.
func NodeActionMAC(seed []byte, payload string) []byte {
	mac := hmac.New(sha256.New, seed)
	mac.Write([]byte(ActionPurpose + "\x00" + payload))
	return mac.Sum(nil)
}

// SignAction serializes and signs claims with seed into a v3 notification action token.
func SignAction(claims ActionClaims, seed []byte) (string, error) {
	if len(seed) != sha256.Size {
		return "", errors.New("invalid notification action signing seed")
	}
	if claims.Version != ActionTokenVersion || !claims.Revision.Valid() {
		return "", errors.New("invalid notification node action claims")
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	encoded := ActionTokenPrefix + base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + base64.RawURLEncoding.EncodeToString(NodeActionMAC(seed, encoded)), nil
}

// MemberNotificationMissing returns the standard 404 domain error for unknown or inaccessible notifications.
func MemberNotificationMissing() error {
	return errs.NotFound("member_notification_not_found", "通知不存在或无法访问")
}
