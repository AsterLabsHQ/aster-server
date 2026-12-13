package agent

import (
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

// Command carries server-resolved coordinates. HTTP management commands require
// a browser session and CSRF proof before they enter the domain.
type Command struct {
	Subject        authz.Subject
	RequestID      string
	IdempotencyKey string
}

// Result is the complete set of fields safe to keep in a receipt or audit.
// Never persist the HTTP response, credentials or configuration body here.
type Result struct {
	ID        string     `json:"id"`
	Revision  int64      `json:"revision"`
	KeyEpoch  int64      `json:"keyEpoch,omitempty"`
	Version   int64      `json:"version,omitempty"`
	Digest    string     `json:"digest,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
}

// ValidateAdminRequest checks the two identifiers used in receipts and audits.
func (c Command) ValidateAdminRequest() error {
	if !validate.ConfigIdentifier(c.IdempotencyKey) {
		return errs.Invalid("invalid_idempotency_key", "请提供有效的幂等键")
	}
	if !validate.ConfigIdentifier(c.RequestID) || configCredential.MatchString(c.RequestID) {
		return errs.Invalid("invalid_request_id", "请求标识无效")
	}
	return nil
}
