package memberoidc

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
)

func TestVerifyLogout(t *testing.T) {
	provider := newTestProvider(t, providerOptions{})
	client, err := New(t.Context(), provider.config())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	claims := func() map[string]any {
		return map[string]any{
			"iss": provider.server.URL, "aud": testClientID, "sub": "subject-123", "sid": "provider-session", "jti": "logout-request",
			"iat": now.Unix(), "exp": now.Add(2 * time.Minute).Unix(),
			"events": map[string]any{backchannelLogoutEvent: map[string]any{}},
		}
	}
	sign := func(key *ecdsa.PrivateKey, payload map[string]any) string {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return oidctest.SignIDToken(key, testSigningKeyID, oidc.ES256, string(raw))
	}
	t.Run("verified provider session", func(t *testing.T) {
		logout, err := client.VerifyLogout(t.Context(), sign(provider.signingKey, claims()))
		if err != nil || logout != (Logout{ClientID: testClientID, SessionID: "provider-session", Subject: "subject-123"}) {
			t.Fatalf("unexpected verified logout: %+v, %v", logout, err)
		}
	})
	t.Run("session only", func(t *testing.T) {
		payload := claims()
		delete(payload, "sub")
		logout, err := client.VerifyLogout(t.Context(), sign(provider.signingKey, payload))
		if err != nil || logout != (Logout{ClientID: testClientID, SessionID: "provider-session"}) {
			t.Fatalf("session-scoped token without optional subject rejected: %+v, %v", logout, err)
		}
	})
	for _, test := range []struct {
		name  string
		field string
		value any
		omit  bool
	}{
		{name: "other issuer", field: "iss", value: "https://other.example.test"},
		{name: "other audience", field: "aud", value: "other-client"},
		{name: "extra audience", field: "aud", value: []string{testClientID, "other-client"}},
		{name: "missing session", field: "sid", omit: true},
		{name: "oversized session", field: "sid", value: strings.Repeat("s", 256)},
		{name: "invalid subject", field: "sub", value: "subject\x00"},
		{name: "null subject", field: "sub"},
		{name: "missing token ID", field: "jti", omit: true},
		{name: "nonce even if null", field: "nonce"},
		{name: "missing event", field: "events", omit: true},
		{name: "event must be object", field: "events", value: map[string]any{backchannelLogoutEvent: []string{}}},
		{name: "null logout event", field: "events", value: map[string]any{backchannelLogoutEvent: nil}},
		{name: "missing issued at", field: "iat", omit: true},
		{name: "stale issued at", field: "iat", value: now.Add(-time.Hour).Unix()},
		{name: "future issued at", field: "iat", value: now.Add(time.Hour).Unix()},
		{name: "before issued at", field: "iat", value: now.Add(3 * time.Minute).Unix()},
		{name: "missing expiry", field: "exp", omit: true},
		{name: "expired", field: "exp", value: now.Add(-time.Second).Unix()},
		{name: "not yet valid", field: "nbf", value: now.Add(time.Hour).Unix()},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload := claims()
			if test.omit {
				delete(payload, test.field)
			} else {
				payload[test.field] = test.value
			}
			logout, err := client.VerifyLogout(t.Context(), sign(provider.signingKey, payload))
			if err == nil || logout != (Logout{}) {
				t.Fatal("logout token with invalid claims was accepted")
			}
		})
	}
	t.Run("untrusted signature", func(t *testing.T) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if logout, err := client.VerifyLogout(t.Context(), sign(key, claims())); err == nil || logout != (Logout{}) {
			t.Fatal("logout token with untrusted signature was accepted")
		}
	})
}
