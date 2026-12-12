package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	identityapi "ones.local/backend/internal/api/identity"
	domainidentity "ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/tools/testworld"
)

type tenantProfileTestStore struct {
	applicationHTTPTestStore
	identityapi.Service
	profile domainidentity.TenantProfile
	calls   int
}

func (s *tenantProfileTestStore) TenantProfile(_ context.Context, actor authz.Subject) (domainidentity.TenantProfile, error) {
	s.actor = testworld.Actor{TenantID: actor.TenantID(), MemberID: actor.MemberID()}
	s.calls++
	return s.profile, nil
}

func TestCurrentTenantProfileTransport(t *testing.T) {
	data := &tenantProfileTestStore{profile: domainidentity.TenantProfile{ID: "tenant", Name: "工作区"}}
	server := testServer(t, data)
	const path = "/open/v1/tenant"
	for _, denied := range []struct {
		token string
		code  int
	}{{"", http.StatusUnauthorized}, {oauthTestAccessToken, http.StatusForbidden}} {
		result := doOrganizationDirectoryRequest(server, http.MethodGet, path, denied.token, "")
		if result.Code != denied.code || data.calls != 0 {
			t.Fatalf("unexpected authorization result: HTTP %d %s, %d Store calls", result.Code, result.Body, data.calls)
		}
	}
	assertProfile := func(expected map[string]string) {
		t.Helper()
		result := doOrganizationDirectoryRequest(server, http.MethodGet, path+"?tenantId=another-tenant", testToken, "")
		if result.Code != http.StatusOK || result.Header().Get("Cache-Control") != "no-store" || data.actor.TenantID != "tenant" || data.actor.MemberID != "member" {
			t.Fatalf("current tenant identity projection: HTTP %d %s, %v", result.Code, result.Body, data.actor)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(result.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		if len(fields) != len(expected) {
			t.Fatalf("unexpected response fields: %s", result.Body)
		}
		for key, want := range expected {
			if string(fields[key]) != want {
				t.Fatalf("response %q = %s, want %s", key, fields[key], want)
			}
		}
	}
	assertProfile(map[string]string{"id": `"tenant"`, "name": `"工作区"`, "createdAt": "null", "updatedAt": "null"})
	created := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	updated := created.Add(time.Hour)
	data.profile.Slug, data.profile.CreatedAt, data.profile.UpdatedAt = "workspace", &created, &updated
	assertProfile(map[string]string{"id": `"tenant"`, "name": `"工作区"`, "slug": `"workspace"`,
		"createdAt": `"2026-11-28T00:00:00Z"`, "updatedAt": `"2026-11-28T01:00:00Z"`})
}
