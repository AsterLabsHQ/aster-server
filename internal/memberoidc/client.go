package memberoidc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	providerTimeout          = 10 * time.Second
	providerResponseMaxBytes = 1 << 20
	providerClockSkew        = 5 * time.Minute
)

type Config struct {
	Issuer            string
	ClientID          string
	ClientSecret      string
	RedirectURL       string
	AllowLoopbackHTTP bool
	HTTPClient        *http.Client
}

type Client struct {
	issuer   string
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	http     *http.Client
}

// Identity is the identity and optional session ID from a verified ID token.
type Identity struct {
	Subject   string
	ClientID  string
	SessionID string
}

func New(ctx context.Context, cfg Config) (*Client, error) {
	issuer, err := endpointURL(cfg.Issuer, cfg.AllowLoopbackHTTP)
	if err != nil || issuer.RawQuery != "" || issuer.ForceQuery {
		return nil, errors.New("OIDC issuer must be an HTTPS URL without credentials, query or fragment")
	}
	redirect, err := endpointURL(cfg.RedirectURL, cfg.AllowLoopbackHTTP)
	if err != nil || redirect.RawQuery != "" || redirect.ForceQuery {
		return nil, errors.New("OIDC callback must be an HTTPS URL without credentials, query or fragment")
	}
	if strings.TrimSpace(cfg.ClientID) == "" || strings.TrimSpace(cfg.ClientSecret) == "" {
		return nil, errors.New("OIDC client ID and secret are required")
	}
	if len(cfg.ClientID) > 512 || !utf8.ValidString(cfg.ClientID) || strings.IndexFunc(cfg.ClientID, unicode.IsControl) >= 0 {
		return nil, errors.New("OIDC client ID must be at most 512 UTF-8 bytes without control characters")
	}

	client := providerHTTPClient(cfg.HTTPClient)
	// The issuer is operator configured. Browser inputs never choose a discovery endpoint.
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), cfg.Issuer)
	if err != nil {
		return nil, errors.New("OIDC provider discovery failed")
	}
	var discovered struct {
		Issuer        string   `json:"issuer"`
		JWKSURL       string   `json:"jwks_uri"`
		AuthMethods   []string `json:"token_endpoint_auth_methods_supported"`
		PKCEMethods   []string `json:"code_challenge_methods_supported"`
		ResponseTypes []string `json:"response_types_supported"`
	}
	if err := provider.Claims(&discovered); err != nil || discovered.Issuer != cfg.Issuer {
		return nil, errors.New("OIDC discovery issuer does not match configuration")
	}
	if discovered.PKCEMethods != nil && !slices.Contains(discovered.PKCEMethods, "S256") {
		return nil, errors.New("OIDC provider must support PKCE S256")
	}
	if discovered.ResponseTypes != nil && !slices.Contains(discovered.ResponseTypes, "code") {
		return nil, errors.New("OIDC provider must support the authorization code flow")
	}
	endpoints := provider.Endpoint()
	// A TLS issuer may use a local HTTP callback in demo mode. Its provider endpoints still require TLS.
	providerAllowsHTTP := cfg.AllowLoopbackHTTP && issuer.Scheme == "http"
	authorization, err := endpointURL(endpoints.AuthURL, providerAllowsHTTP)
	if err != nil || reservedAuthorizationQuery(authorization) {
		return nil, errors.New("OIDC authorization endpoint is invalid")
	}
	if _, err := endpointURL(endpoints.TokenURL, providerAllowsHTTP); err != nil {
		return nil, errors.New("OIDC token endpoint is invalid")
	}
	if _, err := endpointURL(discovered.JWKSURL, providerAllowsHTTP); err != nil {
		return nil, errors.New("OIDC JWKS endpoint is invalid")
	}
	endpoints.AuthStyle, err = tokenEndpointAuthStyle(discovered.AuthMethods)
	if err != nil {
		return nil, err
	}

	oauth := oauth2.Config{
		ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: cfg.RedirectURL,
		Endpoint: endpoints, Scopes: []string{oidc.ScopeOpenID},
	}
	verifyContext := oidc.ClientContext(context.Background(), client)
	return &Client{issuer: cfg.Issuer, oauth: oauth, http: client,
		verifier: provider.VerifierContext(verifyContext, &oidc.Config{ClientID: cfg.ClientID})}, nil
}

func tokenEndpointAuthStyle(methods []string) (oauth2.AuthStyle, error) {
	if methods == nil || slices.Contains(methods, "client_secret_basic") {
		return oauth2.AuthStyleInHeader, nil
	}
	if slices.Contains(methods, "client_secret_post") {
		return oauth2.AuthStyleInParams, nil
	}
	return 0, errors.New("OIDC provider must support client secret authentication")
}

func (c *Client) Issuer() string { return c.issuer }

func (c *Client) AuthorizationURL(state, nonce, pkceVerifier string) string {
	if state == "" || nonce == "" || !validPKCEVerifier(pkceVerifier) {
		return ""
	}
	return c.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(pkceVerifier))
}

func (c *Client) Exchange(ctx context.Context, code, nonce, pkceVerifier string) (Identity, error) {
	if code == "" || nonce == "" || !validPKCEVerifier(pkceVerifier) {
		return Identity{}, errors.New("OIDC authorization attempt is incomplete")
	}
	token, err := c.oauth.Exchange(oidc.ClientContext(ctx, c.http), code, oauth2.VerifierOption(pkceVerifier))
	if err != nil {
		return Identity{}, errors.New("OIDC authorization code exchange failed")
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return Identity{}, errors.New("OIDC provider did not return an ID token")
	}
	idToken, err := c.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return Identity{}, errors.New("OIDC ID token verification failed")
	}
	return c.readIdentity(idToken, nonce, token.AccessToken)
}

func (c *Client) readIdentity(token *oidc.IDToken, nonce, accessToken string) (Identity, error) {
	invalid := errors.New("OIDC ID token verification failed")
	if token.Issuer != c.issuer || len(token.Audience) != 1 || token.Audience[0] != c.oauth.ClientID ||
		subtle.ConstantTimeCompare([]byte(token.Nonce), []byte(nonce)) != 1 || !validOpaqueID(token.Subject) ||
		token.IssuedAt.IsZero() || token.IssuedAt.After(time.Now().Add(providerClockSkew)) || token.IssuedAt.After(token.Expiry) {
		return Identity{}, invalid
	}
	var claims struct {
		AuthorizedParty json.RawMessage `json:"azp"`
		SessionID       json.RawMessage `json:"sid"`
	}
	if err := token.Claims(&claims); err != nil {
		return Identity{}, invalid
	}
	if len(claims.AuthorizedParty) > 0 {
		var party string
		if err := json.Unmarshal(claims.AuthorizedParty, &party); err != nil || party != c.oauth.ClientID {
			return Identity{}, invalid
		}
	}
	var sessionID string
	if len(claims.SessionID) > 0 {
		if err := json.Unmarshal(claims.SessionID, &sessionID); err != nil || !validOpaqueID(sessionID) {
			return Identity{}, invalid
		}
	}
	if token.AccessTokenHash != "" && token.VerifyAccessToken(accessToken) != nil {
		return Identity{}, invalid
	}
	return Identity{Subject: token.Subject, ClientID: c.oauth.ClientID, SessionID: sessionID}, nil
}

func validOpaqueID(value string) bool {
	if len(value) == 0 || len(value) > 255 {
		return false
	}
	for i := range len(value) {
		if value[i] < ' ' || value[i] > '~' {
			return false
		}
	}
	return true
}

func validPKCEVerifier(verifier string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	for i := range len(verifier) {
		value := verifier[i]
		if !(value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= '0' && value <= '9' ||
			strings.ContainsRune("-._~", rune(value))) {
			return false
		}
	}
	return true
}

func endpointURL(raw string, allowLoopbackHTTP bool) (*url.URL, error) {
	if len(raw) > 2048 || strings.ContainsAny(raw, "\\#") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return nil, errors.New("invalid OIDC endpoint")
	}
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Opaque != "" {
		return nil, errors.New("invalid OIDC endpoint")
	}
	if endpoint.Scheme == "https" || (endpoint.Scheme == "http" && allowLoopbackHTTP && loopbackHost(endpoint.Hostname())) {
		return endpoint, nil
	}
	return nil, errors.New("OIDC endpoints require HTTPS outside explicit loopback development")
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	address, err := netip.ParseAddr(host)
	return err == nil && address.Zone() == "" && address.Unmap().IsLoopback()
}

func reservedAuthorizationQuery(endpoint *url.URL) bool {
	query, err := url.ParseQuery(endpoint.RawQuery)
	if err != nil {
		return true
	}
	for _, name := range []string{"client_id", "redirect_uri", "response_type", "response_mode", "scope", "state", "nonce", "request", "request_uri",
		"code_challenge", "code_challenge_method", "code_verifier"} {
		if query.Has(name) {
			return true
		}
	}
	return false
}

func providerHTTPClient(configured *http.Client) *http.Client {
	client := &http.Client{}
	if configured != nil {
		*client = *configured
	}
	if client.Timeout <= 0 || client.Timeout > providerTimeout {
		client.Timeout = providerTimeout
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.Transport = providerTransport{base: base}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
}

type providerTransport struct{ base http.RoundTripper }

func (transport providerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := transport.base.RoundTrip(request)
	if err != nil || response == nil {
		return response, err
	}
	if response.ContentLength > providerResponseMaxBytes {
		if response.Body != nil {
			response.Body.Close()
		}
		return nil, errors.New("OIDC provider response too large")
	}
	if response.Body != nil {
		response.Body = &boundedProviderBody{ReadCloser: response.Body, remaining: providerResponseMaxBytes}
	}
	return response, nil
}

type boundedProviderBody struct {
	io.ReadCloser
	remaining int
}

func (body *boundedProviderBody) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	if body.remaining == 0 {
		var extra [1]byte
		if count, err := body.ReadCloser.Read(extra[:]); count == 0 {
			return 0, err
		}
		return 0, errors.New("OIDC provider response too large")
	}
	count, err := body.ReadCloser.Read(buffer[:min(len(buffer), body.remaining)])
	body.remaining -= count
	return count, err
}
