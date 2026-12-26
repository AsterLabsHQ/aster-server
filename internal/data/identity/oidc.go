package identity

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/AsterLabsHQ/aster-server/pkg/netguard"
)

const (
	oidcTimeout       = 10 * time.Second
	oidcProviderTTL   = time.Hour
	maxOIDCProviders  = 256
	maxOIDCAnswerSize = 1 << 20
)

// OIDCClient talks to the sign-in services of organizations. Every request has
// its own limits, so one slow service does not hold up another organization.
type OIDCClient struct {
	http      *http.Client
	mu        sync.Mutex
	providers map[string]cachedProvider
}

type cachedProvider struct {
	provider *oidc.Provider
	expires  time.Time
}

// NewOIDCClient reaches public addresses and the listed private networks.
func NewOIDCClient(private []netip.Prefix) *OIDCClient {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	guard := netguard.Dialer{Resolver: net.DefaultResolver, Dial: dialer.DialContext, Private: private}
	return newOIDCClient(&http.Transport{
		DialContext:            guard.DialContext,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  5 * time.Second,
		MaxIdleConnsPerHost:    2,
		IdleConnTimeout:        30 * time.Second,
		MaxResponseHeaderBytes: 16 << 10,
	})
}

func newOIDCClient(transport http.RoundTripper) *OIDCClient {
	return &OIDCClient{providers: map[string]cachedProvider{}, http: &http.Client{
		Transport: limitedTransport{transport}, Timeout: oidcTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// WithOIDCClient enables sign-in with the services of organizations.
func WithOIDCClient(client *OIDCClient) Option {
	return func(service *Service) { service.oidc = client }
}

type limitedTransport struct{ next http.RoundTripper }

func (t limitedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme != "https" {
		return nil, errors.New("a sign-in service must use https")
	}
	response, err := t.next.RoundTrip(request)
	if err == nil {
		response.Body = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(response.Body, maxOIDCAnswerSize), response.Body}
	}
	return response, err
}

func (c *OIDCClient) provider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	c.mu.Lock()
	cached, found := c.providers[issuer]
	c.mu.Unlock()
	if found && time.Now().Before(cached.expires) {
		return cached.provider, nil
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, c.http), issuer)
	if err != nil {
		return nil, err
	}
	if endpoint, err := url.Parse(provider.Endpoint().AuthURL); err != nil || endpoint.Scheme != "https" || endpoint.Host == "" {
		return nil, errors.New("the sign-in service has no https authorization address")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.providers) >= maxOIDCProviders {
		clear(c.providers)
	}
	c.providers[issuer] = cachedProvider{provider, time.Now().Add(oidcProviderTTL)}
	return provider, nil
}

type oidcApplication struct {
	issuer, clientID, secret, redirectURL string
}

func (a oidcApplication) config(provider *oidc.Provider) *oauth2.Config {
	return &oauth2.Config{ClientID: a.clientID, ClientSecret: a.secret, Endpoint: provider.Endpoint(),
		RedirectURL: a.redirectURL, Scopes: []string{oidc.ScopeOpenID, "profile", "email"}}
}

func (c *OIDCClient) authorizationURL(ctx context.Context, app oidcApplication, state, nonce, verifier string) (string, error) {
	provider, err := c.provider(ctx, app.issuer)
	if err != nil {
		return "", err
	}
	return app.config(provider).AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), nil
}

type externalIdentity struct {
	subject, name, email string
	emailVerified        bool
}

// exchange redeems the code and verifies the signature, issuer, audience,
// expiry and nonce of the identity token.
func (c *OIDCClient) exchange(ctx context.Context, app oidcApplication, code, nonce, verifier string) (externalIdentity, error) {
	provider, err := c.provider(ctx, app.issuer)
	if err != nil {
		return externalIdentity{}, err
	}
	ctx = oidc.ClientContext(ctx, c.http)
	token, err := app.config(provider).Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		// The error of the library can repeat the answer of the service.
		var refused *oauth2.RetrieveError
		if errors.As(err, &refused) {
			return externalIdentity{}, fmt.Errorf("the token endpoint refused the code: %q", refused.ErrorCode)
		}
		return externalIdentity{}, err
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return externalIdentity{}, errors.New("the token endpoint returned no id_token")
	}
	verified, err := provider.Verifier(&oidc.Config{ClientID: app.clientID}).Verify(ctx, raw)
	if err != nil {
		return externalIdentity{}, err
	}
	if verified.Nonce != nonce {
		return externalIdentity{}, errors.New("the identity token has another nonce")
	}
	var claims struct {
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
		Email             string `json:"email"`
		EmailVerified     any    `json:"email_verified"`
	}
	if err := verified.Claims(&claims); err != nil {
		return externalIdentity{}, err
	}
	if verified.Subject == "" || len(verified.Subject) > 255 {
		return externalIdentity{}, errors.New("the identity token has no usable subject")
	}
	identity := externalIdentity{subject: verified.Subject, email: strings.ToLower(strings.TrimSpace(claims.Email)),
		emailVerified: claims.EmailVerified == true || claims.EmailVerified == "true"}
	for _, name := range []string{claims.Name, claims.PreferredUsername, claims.Email, "成员"} {
		if name = strings.TrimSpace(name); configText(name, 120) {
			identity.name = name
			break
		}
	}
	return identity, nil
}
