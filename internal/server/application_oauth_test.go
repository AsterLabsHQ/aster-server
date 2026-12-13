package server

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const oauthTestAccessToken = "ones_app_fake_for_http_tests"

type applicationHTTPTestStore struct {
	openplatformbiz.Repo
	workItemTestService
	actor   testworld.Actor
	project string
	record  string
	client  string
	scopes  []string
}

func (s *applicationHTTPTestStore) IssueApplicationToken(_ context.Context, _, clientID, secret string, scopes []string) (openplatformbiz.ApplicationAccessToken, error) {
	s.client, s.scopes = clientID, scopes
	if secret != "fixture-only-secret" {
		return openplatformbiz.ApplicationAccessToken{}, &errs.Error{Status: 401, Code: "invalid_client"}
	}
	return openplatformbiz.ApplicationAccessToken{AccessToken: oauthTestAccessToken, TokenType: "Bearer", ExpiresIn: 900, Scope: strings.Join(scopes, " ")}, nil
}

func (s *applicationHTTPTestStore) ResolveApplicationToken(_ context.Context, token string) (authz.InstallationBearer, error) {
	if token != oauthTestAccessToken {
		return authz.InstallationBearer{}, &errs.Error{Status: http.StatusUnauthorized, Code: "invalid_token"}
	}
	return fixtureInstallationBearer("tenant", "integration", "installation", token)
}

func fixtureInstallationBearer(tenantID, appID, installationID, token string) (authz.InstallationBearer, error) {
	subject, err := authz.NewInstallationSubject(tenantID, appID, installationID)
	if err != nil {
		return authz.InstallationBearer{}, err
	}
	return authz.NewInstallationBearer(subject, sha256.Sum256([]byte(token)))
}

func (s *applicationHTTPTestStore) ApplicationIdentity(_ context.Context, bearer authz.InstallationBearer) (openplatformbiz.ApplicationIdentity, error) {
	subject := bearer.Subject()
	return openplatformbiz.ApplicationIdentity{
		Kind: "application", ApplicationID: subject.ApplicationID(), InstallationID: subject.InstallationID(), TenantID: subject.TenantID(),
	}, nil
}

func workItemTestPrincipal(actor workitembiz.Actor) testworld.Actor {
	return testworld.Actor{
		TenantID:       actor.TenantID(),
		MemberID:       actor.MemberID(),
		AppID:          actor.ApplicationID(),
		InstallationID: actor.InstallationID(),
		RequestID:      actor.RequestID,
	}
}

func (s *applicationHTTPTestStore) Record(_ context.Context, actor workitembiz.Actor, projectID, recordID string) (workitembiz.Record, error) {
	s.actor, s.project, s.record = workItemTestPrincipal(actor), projectID, recordID
	return workitembiz.Record{ID: recordID}, nil
}

func (s *applicationHTTPTestStore) ProjectRecordSchema(_ context.Context, actor workitembiz.Actor, projectID string) (workitembiz.ProjectRecordSchema, error) {
	s.actor, s.project = workItemTestPrincipal(actor), projectID
	return workitembiz.ProjectRecordSchema{ConfigRevision: 7, Types: []workitemdata.RecordSchemaType{}, Relations: []configmodel.Relation{}}, nil
}

func TestApplicationTokenExchange(t *testing.T) {
	data := &applicationHTTPTestStore{}
	server := testServer(t, data)
	for _, tc := range []struct {
		form, secret string
		status       int
		contains     string
	}{
		{"grant_type=client_credentials&grant_type=client_credentials", "fixture-only-secret", 400, `"error":"invalid_request"`},
		{"grant_type=refresh_token", "fixture-only-secret", 400, `"error":"unsupported_grant_type"`},
		{"grant_type=client_credentials", "rejected-fixture", 401, `"error":"invalid_client"`},
		{"grant_type=client_credentials&scope=projects%3Aread+work_items%3Aread", "fixture-only-secret", 200, `"expires_in":900`},
	} {
		request := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(tc.form))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.SetBasicAuth("installation", tc.secret)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) ||
			response.Header().Get("Cache-Control") != "no-store" || strings.Contains(response.Body.String(), tc.secret) {
			t.Fatalf("token exchange returned %d: %s", response.Code, response.Body)
		}
	}
	if data.client != "installation" || !slices.Equal(data.scopes, []string{"projects:read", "work_items:read"}) {
		t.Fatalf("token request dropped installation scopes: %q %v", data.client, data.scopes)
	}
}

func TestApplicationBearerOnlyReachesAllowedRoutes(t *testing.T) {
	data := &applicationHTTPTestStore{}
	server := testServer(t, data)
	for _, tc := range []struct {
		path, token string
		status      int
		contains    string
	}{
		{"/open/v1/me", oauthTestAccessToken, 200, `"kind":"application"`},
		{"/open/v1/projects/allowed/record-schema", oauthTestAccessToken, 200, `"configRevision":7`},
		{"/open/v1/projects/allowed/records/" + httpTestRecordID, oauthTestAccessToken, 200, `"id":"` + httpTestRecordID + `"`},
		{"/open/v1/projects/allowed/configuration", oauthTestAccessToken, 403, `"code":"application_operation_forbidden"`},
		{"/open/v1/projects/allowed/records/" + httpTestRecordID + "/node-flow", oauthTestAccessToken, 403, `"code":"application_operation_forbidden"`},
		{"/open/v1/application-installations", oauthTestAccessToken, 403, `"code":"application_operation_forbidden"`},
		{"/open/v1/me", "ones_app_invalid", 401, `"code":"unauthenticated"`},
	} {
		request := httptest.NewRequest(http.MethodGet, tc.path, nil)
		request.Header.Set("Authorization", "Bearer "+tc.token)
		request.Header.Set("X-Tenant-ID", "untrusted-tenant")
		request.Header.Set("X-Member-ID", "untrusted-member")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
			t.Fatalf("%s returned %d: %s", tc.path, response.Code, response.Body)
		}
		if tc.status == http.StatusUnauthorized && response.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("%s returned authentication challenge %q", tc.path, response.Header().Get("WWW-Authenticate"))
		}
	}
	if data.actor.TenantID != "tenant" || data.actor.MemberID != "" || data.actor.InstallationID != "installation" || data.project != "allowed" || data.record != httpTestRecordID {
		t.Fatalf("application identity or project scope was lost: %+v %q %q", data.actor, data.project, data.record)
	}
}
