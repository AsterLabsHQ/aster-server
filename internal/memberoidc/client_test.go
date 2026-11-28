package memberoidc

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
)

const (
	testClientID     = "ones-test-client"
	testClientSecret = "private-provider-secret-not-for-responses"
	testNonce        = "login-nonce"
	testVerifier     = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	testAccessToken  = "private-provider-access-token"
	testCallbackPath = "/open/v1/auth/oidc/callback"
	testSigningKeyID = "test-key"
)

type providerOptions struct {
	plainHTTP         bool
	discoveryRedirect bool
	jwksRedirect      bool
	authMethod        string
	editMetadata      func(map[string]any)
}

type testProvider struct {
	server       *httptest.Server
	signingKey   *ecdsa.PrivateKey
	tokenCalls   atomic.Int32
	redirectHits atomic.Int32
}

func newTestProvider(t *testing.T, options providerOptions) *testProvider {
	t.Helper()
	signingKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrongKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyServer := &oidctest.Server{
		PublicKeys: []oidctest.PublicKey{{PublicKey: signingKey.Public(), KeyID: testSigningKeyID, Algorithm: oidc.ES256}},
	}
	provider := &testProvider{signingKey: signingKey}
	provider.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := provider.server.URL
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			if options.discoveryRedirect {
				http.Redirect(w, r, "/redirect-target", http.StatusTemporaryRedirect)
				return
			}
			metadata := map[string]any{
				"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token",
				"jwks_uri": issuer + "/keys", "response_types_supported": []string{"code"},
				"id_token_signing_alg_values_supported": []string{oidc.ES256}, "code_challenge_methods_supported": []string{"S256"},
			}
			if options.authMethod != "" {
				metadata["token_endpoint_auth_methods_supported"] = []string{options.authMethod}
			}
			if options.editMetadata != nil {
				options.editMetadata(metadata)
			}
			writeProviderJSON(w, metadata)
		case "/keys":
			if options.jwksRedirect {
				http.Redirect(w, r, "/redirect-target", http.StatusTemporaryRedirect)
				return
			}
			keyServer.ServeHTTP(w, r)
		case "/redirect-target":
			provider.redirectHits.Add(1)
			http.Error(w, "redirects should not be followed", http.StatusUnauthorized)
		case "/token":
			provider.tokenCalls.Add(1)
			if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("grant_type") != "authorization_code" ||
				r.PostForm.Get("redirect_uri") != issuer+testCallbackPath || r.PostForm.Get("code_verifier") != testVerifier ||
				!validTestClientAuth(r, options.authMethod) {
				http.Error(w, "invalid request", http.StatusBadRequest)
				return
			}
			code := r.PostForm.Get("code")
			if code == "redirect" {
				http.Redirect(w, r, "/redirect-target", http.StatusTemporaryRedirect)
				return
			}
			if code == "provider-error-with-secrets" {
				http.Error(w, testClientSecret+" "+testAccessToken, http.StatusUnauthorized)
				return
			}
			now := time.Now()
			claims := map[string]any{"iss": issuer, "sub": "subject-123", "aud": testClientID,
				"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "nonce": testNonce, "email": "ignored@example.test"}
			key := signingKey
			switch code {
			case "wrong-nonce":
				claims["nonce"] = "different-nonce"
			case "missing-nonce":
				delete(claims, "nonce")
			case "wrong-audience":
				claims["aud"] = "other-client"
			case "extra-audience":
				claims["aud"] = []string{testClientID, "untrusted-audience"}
				claims["azp"] = testClientID
			case "wrong-authorized-party":
				claims["azp"] = "other-client"
			case "wrong-issuer":
				claims["iss"] = issuer + "/different"
			case "wrong-signature":
				key = wrongKey
			case "expired-token":
				claims["exp"] = now.Add(-time.Minute).Unix()
			case "missing-subject":
				delete(claims, "sub")
			case "wrong-access-token-hash":
				claims["at_hash"] = "incorrect"
			case "signed-token-with-session":
				claims["sid"] = "provider-session"
			case "malformed-session":
				claims["sid"] = []string{"provider-session"}
			case "null-session":
				claims["sid"] = nil
			}
			response := map[string]any{"access_token": testAccessToken, "token_type": "Bearer", "refresh_token": "private-provider-refresh-token"}
			if code != "missing-id-token" {
				payload, _ := json.Marshal(claims)
				response["id_token"] = oidctest.SignIDToken(key, testSigningKeyID, oidc.ES256, string(payload))
			}
			writeProviderJSON(w, response)
		default:
			http.NotFound(w, r)
		}
	}))
	if options.plainHTTP {
		provider.server.Start()
	} else {
		provider.server.StartTLS()
	}
	t.Cleanup(provider.server.Close)
	return provider
}

func validTestClientAuth(r *http.Request, method string) bool {
	if method == "client_secret_post" {
		return r.Header.Get("Authorization") == "" && r.PostForm.Get("client_id") == testClientID && r.PostForm.Get("client_secret") == testClientSecret
	}
	clientID, clientSecret, ok := r.BasicAuth()
	return ok && clientID == testClientID && clientSecret == testClientSecret && r.PostForm.Get("client_secret") == ""
}

func writeProviderJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(value)
}

func (p *testProvider) config() Config {
	return Config{Issuer: p.server.URL, ClientID: testClientID, ClientSecret: testClientSecret,
		RedirectURL: p.server.URL + testCallbackPath, HTTPClient: p.server.Client()}
}

func TestAuthorizationAndVerifiedSubject(t *testing.T) {
	provider := newTestProvider(t, providerOptions{})
	startup, cancel := context.WithCancel(t.Context())
	client, err := New(startup, provider.config())
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	registered := provider.config()
	if client.Issuer() != registered.Issuer {
		t.Fatal("issuer changed during discovery")
	}
	authorize, err := url.Parse(client.AuthorizationURL("state-value", testNonce, testVerifier))
	if err != nil || authorize.Path != "/authorize" {
		t.Fatalf("invalid authorization endpoint %v", authorize)
	}
	hash := sha256.Sum256([]byte(testVerifier))
	params := authorize.Query()
	for name, expected := range map[string]string{
		"client_id": testClientID, "redirect_uri": registered.RedirectURL, "response_type": "code", "scope": "openid",
		"state": "state-value", "nonce": testNonce, "code_challenge_method": "S256",
		"code_challenge": base64.RawURLEncoding.EncodeToString(hash[:]),
	} {
		if params.Get(name) != expected || len(params[name]) != 1 {
			t.Fatalf("unexpected authorization parameter %s", name)
		}
	}
	if params.Has("code_verifier") || params.Has("client_secret") || strings.Contains(authorize.String(), testClientSecret) {
		t.Fatal("browser URL exposed confidential OAuth inputs")
	}
	identity, err := client.Exchange(t.Context(), "signed-token", testNonce, testVerifier)
	if err != nil || identity != (Identity{Subject: "subject-123", ClientID: testClientID}) {
		t.Fatalf("signed token rejected after canceling the startup context: %v", err)
	}
	identity, err = client.Exchange(t.Context(), "signed-token-with-session", testNonce, testVerifier)
	if err != nil || identity != (Identity{Subject: "subject-123", ClientID: testClientID, SessionID: "provider-session"}) {
		t.Fatalf("verified token did not supply the session identity: %v", err)
	}
}

func TestExchangeRejectsInvalidClaimsAndProviderErrors(t *testing.T) {
	provider := newTestProvider(t, providerOptions{authMethod: "client_secret_post"})
	client, err := New(t.Context(), provider.config())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := client.Exchange(t.Context(), "signed-token", testNonce, testVerifier)
	if err != nil || identity.Subject != "subject-123" {
		t.Fatalf("advertised client_secret_post rejected: %v", err)
	}
	for _, code := range []string{"wrong-nonce", "missing-nonce", "wrong-audience", "extra-audience", "wrong-authorized-party",
		"wrong-issuer", "wrong-signature", "expired-token", "missing-subject", "missing-id-token", "wrong-access-token-hash", "provider-error-with-secrets",
		"malformed-session", "null-session"} {
		t.Run(code, func(t *testing.T) {
			identity, err := client.Exchange(t.Context(), code, testNonce, testVerifier)
			if err == nil || identity != (Identity{}) {
				t.Fatal("unsafe token response was accepted")
			}
			if strings.Contains(err.Error(), testClientSecret) || strings.Contains(err.Error(), testAccessToken) {
				t.Fatal("error returned private provider data")
			}
		})
	}
	calls := provider.tokenCalls.Load()
	for _, verifier := range []string{"", "too-short", strings.Repeat("?", 43)} {
		if client.AuthorizationURL("state-value", testNonce, verifier) != "" {
			t.Fatal("login URL was built without a valid PKCE verifier")
		}
		if identity, err := client.Exchange(t.Context(), "signed-token", testNonce, verifier); err == nil || identity != (Identity{}) {
			t.Fatal("exchange accepted a missing or malformed PKCE verifier")
		}
	}
	if provider.tokenCalls.Load() != calls {
		t.Fatal("invalid PKCE attempt contacted the provider")
	}
	if _, err := client.Exchange(t.Context(), "signed-token", testNonce, strings.Repeat("v", 43)); err == nil {
		t.Fatal("provider accepted an incorrect, well-formed PKCE verifier")
	}
}

func TestRejectsInvalidClientIDBeforeDiscovery(t *testing.T) {
	for _, id := range []string{strings.Repeat("界", 171), "client\nname", string([]byte{0xff})} {
		_, err := New(t.Context(), Config{
			Issuer: "https://provider.example.test", RedirectURL: "https://client.example.test/callback",
			ClientID: id, ClientSecret: "test-client-secret",
		})
		if err == nil || !strings.HasPrefix(err.Error(), "OIDC client ID must") {
			t.Fatalf("invalid client ID did not fail validation before discovery: %v", err)
		}
	}
}

func TestProviderEndpointsAndRedirects(t *testing.T) {
	t.Run("only explicit loopback HTTP", func(t *testing.T) {
		provider := newTestProvider(t, providerOptions{plainHTTP: true})
		cfg := provider.config()
		if _, err := New(t.Context(), cfg); err == nil {
			t.Fatal("unencrypted provider was accepted without loopback mode")
		}
		cfg.AllowLoopbackHTTP = true
		if _, err := New(t.Context(), cfg); err != nil {
			t.Fatalf("explicit loopback provider rejected: %v", err)
		}
		cfg.Issuer = "http://identity.example.test"
		if _, err := New(t.Context(), cfg); err == nil {
			t.Fatal("non-loopback HTTP issuer was accepted")
		}
	})
	for _, entry := range []struct {
		name  string
		field string
		value any
	}{
		{"discovery issuer mismatch", "issuer", "https://different.example.test"},
		{"HTTPS issuer cannot downgrade authorization", "authorization_endpoint", "http://127.0.0.1:9999/authorize"},
		{"HTTPS issuer cannot downgrade token", "token_endpoint", "http://127.0.0.1:9999/token"},
		{"HTTPS issuer cannot downgrade JWKS", "jwks_uri", "http://127.0.0.1:9999/keys"},
		{"authorization must not preset state", "authorization_endpoint", "https://example.test/auth?state=forged"},
		{"credentials in endpoint rejected", "token_endpoint", "https://userinfo@example.test/token"},
		{"plain PKCE rejected", "code_challenge_methods_supported", []string{"plain"}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			provider := newTestProvider(t, providerOptions{editMetadata: func(metadata map[string]any) {
				metadata[entry.field] = entry.value
			}})
			cfg := provider.config()
			cfg.AllowLoopbackHTTP = true
			if _, err := New(t.Context(), cfg); err == nil {
				t.Fatal("unsafe provider discovery metadata was accepted")
			}
		})
	}
	t.Run("discovery does not follow redirects", func(t *testing.T) {
		provider := newTestProvider(t, providerOptions{discoveryRedirect: true})
		if _, err := New(t.Context(), provider.config()); err == nil || provider.redirectHits.Load() != 0 {
			t.Fatal("discovery followed a redirect")
		}
	})
	for _, destination := range []string{"token", "jwks"} {
		t.Run(destination+" does not follow redirects", func(t *testing.T) {
			provider := newTestProvider(t, providerOptions{jwksRedirect: destination == "jwks"})
			client, err := New(t.Context(), provider.config())
			if err != nil {
				t.Fatal(err)
			}
			code := "signed-token"
			if destination == "token" {
				code = "redirect"
			}
			if _, err := client.Exchange(t.Context(), code, testNonce, testVerifier); err == nil || provider.redirectHits.Load() != 0 {
				t.Fatal("provider redirect was followed")
			}
		})
	}
}

func TestProviderResponseLimit(t *testing.T) {
	for _, size := range []int{providerResponseMaxBytes, providerResponseMaxBytes + 1} {
		body := &boundedProviderBody{ReadCloser: io.NopCloser(strings.NewReader(strings.Repeat(" ", size))), remaining: providerResponseMaxBytes}
		read, err := io.Copy(io.Discard, body)
		if read != providerResponseMaxBytes || (err != nil) != (size > providerResponseMaxBytes) {
			t.Fatalf("incorrect response cap for %d: copied=%d error=%v", size, read, err)
		}
	}
}
