package api

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	identityapi "ones.local/backend/internal/api/identity"
	platformapi "ones.local/backend/internal/api/openplatform"
	domainidentity "ones.local/backend/internal/domain/identity"
	domainplatform "ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/kernel/authz"
	platformconfig "ones.local/backend/internal/platform/config"
)

type hostTestIdentity struct{ *memberSessionTestStore }

func (hostTestIdentity) ResolveMemberAccessToken(context.Context, string, string) (authz.Subject, error) {
	return authz.NewMemberSubject("org-a", "member")
}
func (hostTestIdentity) Me(_ context.Context, subject authz.Subject) (domainidentity.Member, error) {
	return domainidentity.Member{ID: subject.MemberID()}, nil
}

type hostTestPlatform struct{ platformapi.Service }

func (hostTestPlatform) ResolveApplicationToken(_ context.Context, raw string) (authz.InstallationBearer, error) {
	subject, err := authz.NewInstallationSubject("org-a", "application", "installation")
	if err != nil {
		return authz.InstallationBearer{}, err
	}
	return authz.NewInstallationBearer(subject, sha256.Sum256([]byte(raw)))
}
func (hostTestPlatform) ApplicationIdentity(context.Context, authz.InstallationBearer) (domainplatform.ApplicationIdentity, error) {
	return domainplatform.ApplicationIdentity{Kind: "application"}, nil
}

func TestTenantCredentialHostIsolation(t *testing.T) {
	addresses, err := platformconfig.NewTenantAddresses("subdomain", "ones.example.test", false)
	if err != nil {
		t.Fatal(err)
	}
	data := hostTestIdentity{&memberSessionTestStore{info: domainidentity.MemberSession{
		TenantID: "org-a", MemberID: "member", ExpiresAt: time.Now().Add(time.Hour),
	}}}
	server := kratoshttp.NewServer()
	if err = registerFixture(server, Config{
		TenantAddresses: addresses, TenantLookup: fixtureTenants{orgs: map[string]string{"alpha": "org-a", "beta": "org-b"}},
		Identity: data, OpenPlatform: hostTestPlatform{}, TrustedAuthProxyCIDRs: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
	}); err != nil {
		t.Fatal(err)
	}
	credentials := []struct{ name, token string }{
		{"session", ""}, {"member token", testToken}, {"installation", oauthTestAccessToken},
	}
	for _, credential := range credentials {
		for _, test := range []struct {
			host, forwarded, peer string
			want                  int
		}{
			{"alpha.ones.example.test", "", "192.0.2.2:9999", 200},
			{"beta.ones.example.test", "", "192.0.2.2:9999", 401},
			{"beta.ones.example.test", "alpha.ones.example.test", "192.0.2.2:9999", 401},
			{"beta.ones.example.test", "alpha.ones.example.test", "10.0.0.2:9999", 401},
			{"alpha.ones.example.test", "alpha.ones.example.test", "10.0.0.2:9999", 200},
			{"alpha.ones.example.test", "alpha.ones.example.test,beta.ones.example.test", "10.0.0.2:9999", 401},
		} {
			request := httptest.NewRequest(http.MethodGet, "https://"+test.host+"/open/v1/me", nil)
			request.RemoteAddr = test.peer
			if test.forwarded != "" {
				request.Header.Set("X-Forwarded-Host", test.forwarded)
			}
			if credential.token == "" {
				request.AddCookie(&http.Cookie{Name: identityapi.SessionCookieName(true), Value: testMemberToken})
			} else {
				request.Header.Set("Authorization", "Bearer "+credential.token)
			}
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != test.want {
				t.Errorf("%s on %s (forwarded %q): %d want %d: %s", credential.name, test.host, test.forwarded, response.Code, test.want, response.Body)
			}
		}
	}
	request := httptest.NewRequest(http.MethodDelete, "https://beta.ones.example.test/open/v1/auth/session", nil)
	request.AddCookie(&http.Cookie{Name: identityapi.SessionCookieName(true), Value: testMemberToken})
	request.Header.Set("X-CSRF-Token", identityapi.MemberSessionCSRF(testMemberToken))
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || data.revoked {
		t.Fatal("another organization could revoke the member session")
	}
}
