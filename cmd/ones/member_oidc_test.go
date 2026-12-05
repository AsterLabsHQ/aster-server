package main

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"ones.local/backend/internal/api"
	platformconfig "ones.local/backend/internal/platform/config"
)

func loadMemberOIDCFromEnv(plainHTTP bool) (api.MemberOIDC, error) {
	return loadMemberOIDC(platformconfig.OIDCConfig{
		Issuer:       os.Getenv("ONES_OIDC_ISSUER"),
		ClientID:     os.Getenv("ONES_OIDC_CLIENT_ID"),
		ClientSecret: platformconfig.NewSecretString(os.Getenv("ONES_OIDC_CLIENT_SECRET")),
		RedirectURL:  os.Getenv("ONES_OIDC_REDIRECT_URL"),
		CAFile:       os.Getenv("ONES_OIDC_CA_FILE"),
	}, plainHTTP)
}

func TestLoadMemberOIDCWithPrivateCA(t *testing.T) {
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		issuer := "https://" + r.Host
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
			"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks",
		})
	}))
	t.Cleanup(provider.Close)
	bundle := filepath.Join(t.TempDir(), "provider-ca.pem")
	if err := os.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: provider.Certificate().Raw,
	}), 0o600); err != nil {
		t.Fatal(err)
	}
	setMemberOIDCEnvironment(t, provider.URL)
	if _, err := loadMemberOIDCFromEnv(false); err == nil {
		t.Fatal("discovery accepted an untrusted certificate without the bundle")
	}
	t.Setenv("ONES_OIDC_CA_FILE", bundle)
	client, err := loadMemberOIDCFromEnv(false)
	if err != nil || client.Issuer() != provider.URL {
		t.Fatalf("discovery using the configured CA: %v", err)
	}

	// The httptest certificate has loopback IP SANs rather than a localhost SAN.
	wrongHost, err := url.Parse(provider.URL)
	if err != nil {
		t.Fatal(err)
	}
	wrongHost.Host = "localhost:" + wrongHost.Port()
	wrongHost.Path = "/.well-known/openid-configuration"
	httpClient, err := memberOIDCHTTPClientWithCA(bundle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(httpClient.CloseIdleConnections)
	response, err := httpClient.Get(wrongHost.String())
	if response != nil {
		response.Body.Close()
	}
	var hostnameErr x509.HostnameError
	if !errors.As(err, &hostnameErr) {
		t.Fatalf("hostname validation: want hostname error, got %v", err)
	}
}

func TestLoadMemberOIDCRejectsUnusableCABundle(t *testing.T) {
	setMemberOIDCEnvironment(t, "https://provider.invalid")
	bundle := filepath.Join(t.TempDir(), "ca.pem")
	t.Setenv("ONES_OIDC_CA_FILE", bundle)
	_, err := loadMemberOIDCFromEnv(false)
	if err != operatorInputError("could not read the PEM CA bundle configured by ONES_OIDC_CA_FILE") {
		t.Fatalf("missing CA bundle: %v", err)
	}
	if err := os.WriteFile(bundle, []byte("invalid certificate fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = loadMemberOIDCFromEnv(false)
	if err != operatorInputError("ONES_OIDC_CA_FILE must contain at least one PEM certificate") {
		t.Fatalf("invalid CA bundle: %v", err)
	}
	t.Setenv("ONES_OIDC_ISSUER", "")
	t.Setenv("ONES_OIDC_CLIENT_ID", "")
	t.Setenv("ONES_OIDC_CLIENT_SECRET", "")
	t.Setenv("ONES_OIDC_REDIRECT_URL", "")
	_, err = loadMemberOIDCFromEnv(false)
	if err != operatorInputError("ONES_OIDC_CA_FILE requires issuer, client ID, client secret and redirect URL") {
		t.Fatalf("only CA bundle configured: %v", err)
	}
}

func setMemberOIDCEnvironment(t *testing.T, issuer string) {
	t.Helper()
	t.Setenv("ONES_OIDC_ISSUER", issuer)
	t.Setenv("ONES_OIDC_CLIENT_ID", "ones-test")
	t.Setenv("ONES_OIDC_CLIENT_SECRET", "local-test-secret")
	t.Setenv("ONES_OIDC_REDIRECT_URL", "https://ones.invalid"+api.MemberOIDCCallbackPath)
	t.Setenv("ONES_OIDC_CA_FILE", "")
}
