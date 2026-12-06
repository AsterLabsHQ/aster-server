package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	identityapi "ones.local/backend/internal/api/identity"
	"ones.local/backend/internal/authz"
	domainidentity "ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/store"
)

type tenantDirectoryResponseStore struct {
	Store
	identityapi.Service
	createdAt time.Time
	targetID  string
	principal authz.Subject
	input     domainidentity.CreateTenantMemberInput
	profile   domainidentity.UpdateTenantMemberProfileInput
}

func (s *tenantDirectoryResponseStore) TenantMembers(_ context.Context, actor authz.Subject) ([]domainidentity.TenantMember, error) {
	return []domainidentity.TenantMember{{ID: "old-member", TenantID: actor.TenantID(), Kind: domainidentity.MemberKindAgent, Name: "Legacy", Active: true, Status: "active", Revision: 1}}, nil
}

func (s *tenantDirectoryResponseStore) TenantMember(_ context.Context, actor authz.Subject, memberID string) (domainidentity.TenantMember, error) {
	s.targetID, s.principal = memberID, actor
	if memberID != "new-member" {
		return domainidentity.TenantMember{}, &store.Error{Code: "tenant_member_not_found", Status: http.StatusNotFound}
	}
	return domainidentity.TenantMember{
		ID: memberID, TenantID: actor.TenantID(), Kind: domainidentity.MemberKindHuman, Name: "New", Active: true, Status: "active", Revision: 1,
		CreatedAt: &s.createdAt, UpdatedAt: &s.createdAt, JoinedAt: &s.createdAt, Profile: &domainidentity.TenantMemberProfile{},
	}, nil
}

func (s *tenantDirectoryResponseStore) CreateTenantMember(ctx context.Context, actor authz.Subject, _ string, input domainidentity.CreateTenantMemberInput) (domainidentity.TenantMember, error) {
	s.input = input
	member, err := s.TenantMember(ctx, actor, "new-member")
	member.Profile = nil
	return member, err
}

func (s *tenantDirectoryResponseStore) SetTenantMemberActive(ctx context.Context, actor authz.Subject, _ string, memberID string, active bool) (domainidentity.TenantMember, error) {
	member, err := s.TenantMember(ctx, actor, memberID)
	if err == nil && !active {
		disabledAt := s.createdAt.Add(time.Hour)
		member.Active, member.UpdatedAt, member.DisabledAt = false, &disabledAt, &disabledAt
		member.Status, member.Revision = "suspended", 2
	}
	member.Profile = nil
	return member, err
}

func (s *tenantDirectoryResponseStore) UpdateTenantMemberProfile(ctx context.Context, actor authz.Subject, _ string, memberID string, input domainidentity.UpdateTenantMemberProfileInput) (domainidentity.TenantMember, error) {
	member, err := s.TenantMember(ctx, actor, memberID)
	s.profile = input
	if err == nil && input.Profile != nil {
		member.Profile = input.Profile
		if input.Profile.Name != nil {
			member.Name = *input.Profile.Name
		}
		member.Revision = input.Revision + 1
	}
	return member, err
}

func TestTenantMemberDirectoryResponse(t *testing.T) {
	data := &tenantDirectoryResponseStore{createdAt: time.Date(2026, time.November, 28, 1, 2, 3, 0, time.UTC)}
	server := kratoshttp.NewServer()
	if err := Register(server, data, Config{
		Identity:   testIdentity(data),
		MemberOIDC: &testMemberOIDC{},
	}); err != nil {
		t.Fatal(err)
	}
	send := func(method, path, body string, token bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Tenant-ID", "foreign-tenant")
		if token {
			request.Header.Set("Authorization", "Bearer "+testToken)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != want || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: %d, cache %q: %s", method, path, response.Code, response.Header().Get("Cache-Control"), response.Body)
		}
		return response
	}
	const directory = "/open/v1/tenant/members"
	var listed struct{ Items []map[string]any }
	if err := json.Unmarshal(send(http.MethodGet, directory, "", true, http.StatusOK).Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) != 1 || !reflect.DeepEqual(listed.Items[0], map[string]any{
		"id": "old-member", "tenantId": "tenant", "kind": "agent", "name": "Legacy", "active": true, "tenantAdmin": false,
		"status": "active", "revision": float64(1), "login": nil, "loginActivated": false,
		"createdAt": nil, "updatedAt": nil, "joinedAt": nil, "disabledAt": nil, "leftAt": nil, "lastLoginAt": nil,
	}) {
		t.Fatalf("unexpected legacy member JSON: %#v", listed.Items)
	}
	const detailPath = directory + "/new-member"
	created := send(http.MethodPost, directory, `{"kind":"human","name":"New","nickname":"N","subject":"private-subject"}`, true, http.StatusCreated)
	if created.Header().Get("Location") != detailPath || data.input.Subject != "private-subject" ||
		data.input.Issuer != "https://login.example.test" || data.input.Nickname != "N" {
		t.Fatal("member creation did not forward the nickname and configured provider identity or return its member location")
	}
	expected := map[string]any{
		"id": "new-member", "tenantId": "tenant", "kind": "human", "name": "New", "active": true, "tenantAdmin": false,
		"status": "active", "revision": float64(1), "login": nil, "loginActivated": false,
		"createdAt": "2026-11-28T01:02:03Z", "updatedAt": "2026-11-28T01:02:03Z", "joinedAt": "2026-11-28T01:02:03Z",
		"disabledAt": nil, "leftAt": nil, "lastLoginAt": nil,
	}
	checkMember := func(response *httptest.ResponseRecorder) {
		t.Helper()
		var member map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &member); err != nil || !reflect.DeepEqual(member, expected) {
			t.Fatalf("unexpected member JSON: %s (decode error %v)", response.Body, err)
		}
	}
	checkMember(created)
	checkMember(send(http.MethodPost, directory, `{"kind":"human","name":"New","nickname":null,"subject":"private-subject"}`, true, http.StatusCreated))
	if data.input.Nickname != "" {
		t.Fatal("a null nickname must be treated as omitted")
	}
	profile := map[string]any{"name": nil, "employeeNo": nil, "jobTitle": nil, "employmentType": nil, "workEmail": nil, "workPhone": nil}
	expected["profile"] = profile
	checkMember(send(http.MethodGet, detailPath, "", true, http.StatusOK))
	if data.targetID != "new-member" || data.principal.TenantID() != "tenant" || data.principal.MemberID() != "member" {
		t.Fatalf("unexpected tenant member authorization or lookup: %+v", data.principal)
	}
	profile["name"], profile["workEmail"] = "Tenant name", "private@example.test"
	expected["name"] = "Tenant name"
	expected["revision"] = float64(2)
	checkMember(send(http.MethodPut, detailPath+"/profile", `{"revision":1,"profile":{"name":"Tenant name","workEmail":"private@example.test"}}`, true, http.StatusOK))
	if data.profile.Revision != 1 || data.profile.Profile == nil || data.profile.Profile.Name == nil ||
		*data.profile.Profile.Name != "Tenant name" || data.profile.Profile.WorkEmail == nil || *data.profile.Profile.WorkEmail != "private@example.test" {
		t.Fatalf("member profile request was not forwarded: %+v", data.profile)
	}
	send(http.MethodPut, detailPath+"/profile", `{"revision":2,"profile":{"displayName":"Old field"}}`, true, http.StatusBadRequest)
	if data.profile.Revision != 1 {
		t.Fatal("request using the removed field reached storage")
	}
	profile["name"], profile["workEmail"] = nil, nil
	expected["name"], expected["revision"] = "New", float64(3)
	checkMember(send(http.MethodPut, detailPath+"/profile", `{"revision":2,"profile":{"name":null}}`, true, http.StatusOK))
	delete(expected, "profile")
	expected["revision"] = float64(2)
	expected["active"], expected["updatedAt"], expected["disabledAt"] = false, "2026-11-28T02:02:03Z", "2026-11-28T02:02:03Z"
	expected["status"] = "suspended"
	checkMember(send(http.MethodPut, detailPath+"/active", `{"active":false}`, true, http.StatusOK))
	send(http.MethodGet, directory+"/foreign-member", "", true, http.StatusNotFound)
	send(http.MethodGet, detailPath, "", false, http.StatusUnauthorized)
	if data.targetID != "foreign-member" {
		t.Fatal("unauthenticated member detail request reached storage")
	}
}
