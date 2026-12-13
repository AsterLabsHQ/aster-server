package server_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	providers "github.com/AsterLabsHQ/aster-server/internal/data"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
)

const testOrgPrimaryDomain = "app.integration.test"

var testOrgAddresses = func() conf.TenantAddresses {
	addresses, err := conf.NewTenantAddresses(conf.SubdomainAddressMode, testOrgPrimaryDomain, false)
	if err != nil {
		panic(err)
	}
	return addresses
}()

func tenantHTTPConfig(db *sql.DB, cfg api.Config, lookup api.TenantLookup) api.Config {
	cfg.TenantAddresses = testOrgAddresses
	cfg.TenantLookup = lookup
	if cfg.MemberTokenIsHuman == nil {
		cfg.MemberTokenIsHuman = providers.NewMemberTokenHumanCheck(db)
	}
	return cfg
}

func orgTestHost(slug string) string {
	return slug + "." + testOrgPrimaryDomain
}

func orgHostForFixture(ctx context.Context, lookup api.TenantLookup, tenantID string) (string, error) {
	slug, err := lookup.TenantSlug(ctx, tenantID)
	if err != nil {
		return "", err
	}
	return orgTestHost(slug), nil
}

// orgHTTPTestServer connects to the test listener while sending the selected
// organization's public Host. Explicit overrides can exercise cross-host rejection.
func orgHTTPTestServer(t *testing.T, handler http.Handler, lookup api.TenantLookup, tenantID string) *httptest.Server {
	t.Helper()
	host, err := orgHostForFixture(t.Context(), lookup, tenantID)
	must(t, err)
	server := httptest.NewServer(handler)
	client := server.Client()
	client.Transport = orgTestTransport{host: host, base: client.Transport}
	return server
}

type orgTestTransport struct {
	host string
	base http.RoundTripper
}

func (transport orgTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Host == "" || req.Host == req.URL.Host {
		req = req.Clone(req.Context())
		req.Host = transport.host
	}
	return transport.base.RoundTrip(req)
}

func (transport orgTestTransport) CloseIdleConnections() {
	if closer, ok := transport.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
