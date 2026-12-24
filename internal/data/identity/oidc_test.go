package identity

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/pkg/netguard"
)

// ProviderFixture is a sign-in service on this machine. The integration tests
// of the package use it as well.
type ProviderFixture struct {
	*httptest.Server
	key    *rsa.PrivateKey
	mu     sync.Mutex
	codes  map[string]fixtureCode
	Secret string
	// Change alters the claims of the next tokens.
	Change func(map[string]any)
}

type fixtureCode struct {
	challenge, redirect string
	claims              map[string]any
}

func NewProviderFixture(t *testing.T) *ProviderFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &ProviderFixture{key: key, codes: map[string]fixtureCode{}, Secret: "client secret"}
	mux := http.NewServeMux()
	p.Server = httptest.NewTLSServer(mux)
	t.Cleanup(p.Close)
	answer := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(value)
	}
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"keys": []any{map[string]any{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "one",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		client, secret, basic := r.BasicAuth()
		if !basic {
			client, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
		}
		p.mu.Lock()
		code, found := p.codes[r.PostFormValue("code")]
		delete(p.codes, r.PostFormValue("code"))
		change := p.Change
		p.mu.Unlock()
		challenge := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if unescaped, err := url.QueryUnescape(secret); err == nil && basic {
			secret = unescaped
		}
		if !found || client != "aster" || secret != p.Secret || r.PostFormValue("redirect_uri") != code.redirect ||
			base64.RawURLEncoding.EncodeToString(challenge[:]) != code.challenge {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"private detail"}`))
			return
		}
		claims := maps.Clone(code.claims)
		if change != nil {
			change(claims)
		}
		answer(w, map[string]any{"access_token": "unused", "token_type": "Bearer", "id_token": p.sign(t, claims)})
	})
	return p
}

func (p *ProviderFixture) sign(t *testing.T, claims map[string]any) string {
	encode := func(value any) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Error(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	signed := encode(map[string]any{"alg": "RS256", "kid": "one", "typ": "JWT"}) + "." + encode(claims)
	digest := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Error(err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// Client trusts the certificate of the fixture.
func (p *ProviderFixture) Client() *OIDCClient { return newOIDCClient(p.Server.Client().Transport) }

// Authorize is the person who signs in at the service. It returns the state
// and the code that the browser brings back.
func (p *ProviderFixture) Authorize(t *testing.T, authorization, subject string, more map[string]any) (state, code string) {
	t.Helper()
	target, err := url.Parse(authorization)
	if err != nil || !strings.HasPrefix(authorization, p.URL+"/authorize?") {
		t.Fatalf("authorization address %q: %v", authorization, err)
	}
	query := target.Query()
	if query.Get("code_challenge_method") != "S256" || query.Get("response_type") != "code" || query.Get("nonce") == "" {
		t.Fatalf("authorization request %v", query)
	}
	claims := map[string]any{"iss": p.URL, "aud": query.Get("client_id"), "sub": subject, "nonce": query.Get("nonce"),
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix()}
	maps.Copy(claims, more)
	code = newOpaqueCredential("code_")
	p.mu.Lock()
	p.codes[code] = fixtureCode{query.Get("code_challenge"), query.Get("redirect_uri"), claims}
	p.mu.Unlock()
	return query.Get("state"), code
}

func TestOIDCClientVerifiesTheIdentityToken(t *testing.T) {
	provider := NewProviderFixture(t)
	client := provider.Client()
	app := oidcApplication{provider.URL, "aster", provider.Secret, "https://acme.example/callback"}
	redeem := func(change func(map[string]any), app oidcApplication, nonce, verifier string) (externalIdentity, error) {
		t.Helper()
		provider.Change = change
		address, err := client.authorizationURL(t.Context(), app, "state", "nonce", "verifier")
		if err != nil {
			t.Fatal(err)
		}
		_, code := provider.Authorize(t, address, "person", map[string]any{"name": " Ada ", "email": "Ada@Example.test", "email_verified": "true"})
		return client.exchange(t.Context(), app, code, nonce, verifier)
	}
	person, err := redeem(nil, app, "nonce", "verifier")
	if err != nil || person != (externalIdentity{"person", "Ada", "ada@example.test", true}) {
		t.Fatalf("identity %+v, %v", person, err)
	}
	set := func(key string, value any) func(map[string]any) {
		return func(claims map[string]any) { claims[key] = value }
	}
	otherSecret := app
	otherSecret.secret = "wrong"
	for name, test := range map[string]struct {
		change          func(map[string]any)
		app             oidcApplication
		nonce, verifier string
	}{
		"issuer":   {set("iss", "https://other.example"), app, "nonce", "verifier"},
		"audience": {set("aud", "another application"), app, "nonce", "verifier"},
		"expired":  {set("exp", time.Now().Add(-time.Hour).Unix()), app, "nonce", "verifier"},
		"subject":  {set("sub", ""), app, "nonce", "verifier"},
		"nonce":    {nil, app, "another nonce", "verifier"},
		"verifier": {nil, app, "nonce", "another verifier"},
		"secret":   {nil, otherSecret, "nonce", "verifier"},
	} {
		person, err := redeem(test.change, test.app, test.nonce, test.verifier)
		if err == nil {
			t.Errorf("%s: accepted %+v", name, person)
		} else if strings.Contains(err.Error(), "private detail") {
			t.Errorf("%s: the error repeats the answer of the service: %v", name, err)
		}
	}
}

func TestOIDCClientStaysOutOfPrivateNetworks(t *testing.T) {
	provider := NewProviderFixture(t)
	if _, err := NewOIDCClient(nil).provider(t.Context(), provider.URL); err == nil || !errors.Is(err, netguard.ErrBlocked) {
		t.Fatalf("loopback address: %v", err)
	}
	// A listed network gets past the guard and fails at the unknown certificate.
	_, err := NewOIDCClient([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}).provider(t.Context(), provider.URL)
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("listed network: %v", err)
	}
	if _, err := provider.Client().provider(t.Context(), "http"+strings.TrimPrefix(provider.URL, "https")); err == nil {
		t.Fatal("a service without https was accepted")
	}
}
