package memberoidc

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const backchannelLogoutEvent = "http://schemas.openid.net/event/backchannel-logout"

// Logout identifies the provider session referred to by a verified logout token.
type Logout struct {
	ClientID  string
	SessionID string
	Subject   string
}

// VerifyLogout accepts a signed, session-scoped OIDC back-channel logout token.
func (c *Client) VerifyLogout(ctx context.Context, raw string) (Logout, error) {
	invalid := errors.New("OIDC logout token verification failed")
	token, err := c.verifier.VerifyLogout(ctx, raw)
	if err != nil {
		return Logout{}, invalid
	}
	now := time.Now()
	if token.Issuer != c.issuer || len(token.Audience) != 1 || token.Audience[0] != c.oauth.ClientID ||
		!validOpaqueID(token.SessionID) || !validOpaqueID(token.TokenID) || token.IssuedAt.IsZero() ||
		token.IssuedAt.After(now.Add(providerClockSkew)) || token.IssuedAt.Before(now.Add(-providerClockSkew)) ||
		!token.Expiry.After(token.IssuedAt) {
		return Logout{}, invalid
	}
	var claims struct {
		Subject   json.RawMessage            `json:"sub"`
		NotBefore *json.Number               `json:"nbf"`
		Events    map[string]json.RawMessage `json:"events"`
	}
	if err := token.Claims(&claims); err != nil || (len(claims.Subject) != 0 && !validOpaqueID(token.Subject)) {
		return Logout{}, invalid
	}
	if claims.NotBefore != nil {
		seconds, err := claims.NotBefore.Int64()
		if err != nil || time.Unix(seconds, 0).After(now.Add(providerClockSkew)) {
			return Logout{}, invalid
		}
	}
	// go-oidc verifies that the event member is present. The protocol also requires its value to be an object.
	var event map[string]json.RawMessage
	if err := json.Unmarshal(claims.Events[backchannelLogoutEvent], &event); err != nil || event == nil {
		return Logout{}, invalid
	}
	return Logout{ClientID: c.oauth.ClientID, SessionID: token.SessionID, Subject: token.Subject}, nil
}
