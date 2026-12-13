package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
)

func TestIdentityClientCredentialBoundary(t *testing.T) {
	const (
		host   = "studio.example.test"
		app    = "ones_app_fixture"
		pat    = "ones_pat_fixture"
		cookie = "__Host-ones_session=ones_member_fixture"
	)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" || req.RequestURI != "/open/v1/me" || req.Host != host ||
			req.Header.Get("X-Actor-ID") != "" || req.Header.Get("X-CSRF-Token") != "" {
			t.Error("identity request leaked operation context or lost tenant Host")
		}
		if bearer := req.Header.Get("Authorization"); bearer != "" && req.Header.Get("Cookie") != "" {
			t.Error("unrelated cookies crossed the identity boundary")
		}
		switch req.Header.Get("Authorization") {
		case "Bearer " + app:
			_, _ = io.WriteString(w, `{"kind":"application","tenantId":"tenant","applicationId":"app","installationId":"installation"}`)
		case "Bearer " + pat:
			_, _ = io.WriteString(w, `{"id":"member"}`)
		case "":
			if req.Header.Get("Cookie") != cookie {
				t.Error("unexpected cookie selection")
			}
			_, _ = io.WriteString(w, `{"id":"member"}`)
		case "Bearer ones_pat_redirect":
			http.Redirect(w, req, "/other", http.StatusTemporaryRedirect)
		case "Bearer ones_pat_timeout":
			w.WriteHeader(http.StatusGatewayTimeout)
		case "Bearer ones_app_wrong":
			_, _ = io.WriteString(w, `{"id":"member"}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer service.Close()
	origin, _ := url.Parse(service.URL)
	client := identityClient{origin: origin, transport: service.Client().Transport}
	auth := func(token, tenant string) (authenticatedHTTPRequest, error) {
		req := httptest.NewRequest("PATCH", "https://"+host+"/open/v1/projects/id?private=value", nil)
		req.Header.Set("Cookie", cookie+"; __Host-ones_account_session=other")
		req.Header.Set("X-Actor-ID", "spoofed")
		req.Header.Set("X-CSRF-Token", "csrf")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return client.authenticate(t.Context(), req, tenant, true)
	}
	session, err := auth("", "tenant")
	if err != nil || session.credential != authz.CredentialMemberSession || session.sessionToken != "ones_member_fixture" || session.subject.MemberID() != "member" {
		t.Fatalf("session not preserved: %v", err)
	}
	member, err := auth(pat, "tenant")
	if err != nil || member.credential != authz.CredentialMemberToken || member.sessionToken != "" || member.subject.MemberID() != "member" {
		t.Fatalf("member not preserved: %v", err)
	}
	install, err := auth(app, "tenant")
	if err != nil || install.credential != authz.CredentialInstallationToken || install.subject.InstallationID() != "installation" ||
		install.bearer.Subject() != install.subject || install.bearer.TokenDigest() != sha256.Sum256([]byte(app)) {
		t.Fatalf("installation proof not preserved: %v", err)
	}
	for _, tc := range []struct {
		token, tenant string
		want          error
	}{
		{app, "other", identityapi.ErrUnauthenticated},
		{"ones_pat_revoked", "tenant", identityapi.ErrUnauthenticated},
		{"ones_pat_redirect", "tenant", errIdentityUnavailable},
		{"ones_pat_timeout", "tenant", context.DeadlineExceeded},
		{"ones_app_wrong", "tenant", errIdentityUnavailable},
	} {
		if _, err := auth(tc.token, tc.tenant); !errors.Is(err, tc.want) {
			t.Errorf("credential error %v, want %v", err, tc.want)
		}
	}
}
