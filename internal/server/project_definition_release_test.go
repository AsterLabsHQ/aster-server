package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type projectDefinitionHistoryHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	actor     definitionbiz.Actor
	projectID string
	operation string
	revisions [3]int64
}

func (s *projectDefinitionHistoryHTTPStore) ProjectDefinitionReleases(_ context.Context, actor definitionbiz.Actor, projectID string, before int64, limit int) (definitionbiz.ProjectDefinitionReleasePage, error) {
	s.actor, s.projectID, s.operation, s.revisions = actor, projectID, "list", [3]int64{before, int64(limit)}
	return definitionbiz.ProjectDefinitionReleasePage{Items: []configmodel.ProjectDefinitionReleaseSummary{definitionReleaseFixture(7)}, NextBeforeRevision: 7}, nil
}

func (s *projectDefinitionHistoryHTTPStore) ProjectDefinitionRelease(_ context.Context, actor definitionbiz.Actor, projectID string, revision int64) (definitionbiz.ProjectDefinitionRelease, error) {
	s.actor, s.projectID, s.operation, s.revisions = actor, projectID, "read", [3]int64{revision}
	if revision == 99 {
		return definitionbiz.ProjectDefinitionRelease{}, &errs.Error{Status: http.StatusNotFound, Code: "project_definition_release_not_found", Message: "the release is unavailable"}
	}
	return definitionbiz.ProjectDefinitionRelease{ProjectDefinitionReleaseSummary: definitionReleaseFixture(revision)}, nil
}

func (s *projectDefinitionHistoryHTTPStore) CompareProjectDefinitionReleases(_ context.Context, actor definitionbiz.Actor, projectID string, from, to int64) (definitionbiz.ProjectDefinitionReleaseComparison, error) {
	s.actor, s.projectID, s.operation, s.revisions = actor, projectID, "compare", [3]int64{from, to}
	result := definitionbiz.ProjectDefinitionReleaseComparison{FromRevision: from, ToRevision: to, Changes: []configmodel.ProjectDefinitionReleaseChange{}}
	if from != to {
		result.Changes = append(result.Changes, configmodel.ProjectDefinitionReleaseChange{
			ProjectDefinitionPublishChange: configmodel.ProjectDefinitionPublishChange{Kind: "type", ID: "delivery", Name: "Delivery", Action: "updated"},
			Before:                         json.RawMessage(`{"id":"delivery","name":"Task"}`), After: json.RawMessage(`{"id":"delivery","name":"Delivery"}`),
		})
	}
	return result, nil
}

func (s *projectDefinitionHistoryHTTPStore) RestoreProjectDefinitionDraft(_ context.Context, actor definitionbiz.Actor, projectID string, source int64, input definitionbiz.RestoreProjectDefinitionDraftInput) (definitionbiz.ProjectDefinitionDraft, error) {
	s.actor, s.projectID, s.operation, s.revisions = actor, projectID, "restore", [3]int64{source, input.Revision, input.BaseProjectRevision}
	if input.BaseProjectRevision != 8 {
		return definitionbiz.ProjectDefinitionDraft{}, &errs.Error{Status: http.StatusConflict, Code: "stale_config_revision", Message: "the project configuration changed"}
	}
	return definitionbiz.ProjectDefinitionDraft{ProjectID: projectID, Revision: input.Revision + 1, BaseProjectRevision: input.BaseProjectRevision, RestoredFromRevision: source}, nil
}

func definitionReleaseFixture(revision int64) configmodel.ProjectDefinitionReleaseSummary {
	return configmodel.ProjectDefinitionReleaseSummary{Revision: revision, DraftRevision: revision - 1, BaseProjectRevision: revision - 1,
		RestoredFromRevision: 2, PublishedAt: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), IsCurrent: revision == 7}
}

func TestProjectDefinitionReleaseRoutes(t *testing.T) {
	const releases = "/open/v1/projects/allowed/definition-releases"
	const compare = releases + ":compare"
	const restore = releases + "/7:restore-draft"
	for _, tc := range []struct {
		name, method, path, body, token, operation, contains string
		status                                               int
		revisions                                            [3]int64
	}{
		{name: "list defaults", method: http.MethodGet, path: releases, token: testToken, operation: "list", contains: `"nextBeforeRevision":7`, status: 200, revisions: [3]int64{0, 25}},
		{name: "list explicit page", method: http.MethodGet, path: releases + "?beforeRevision=8&limit=2", token: testToken, operation: "list", contains: `"isCurrent":true`, status: 200, revisions: [3]int64{8, 2}},
		{name: "explicit zero boundary", method: http.MethodGet, path: releases + "?beforeRevision=0", token: testToken, contains: `"invalid_revision"`, status: 400},
		{name: "empty boundary", method: http.MethodGet, path: releases + "?beforeRevision=", token: testToken, contains: `"invalid_revision"`, status: 400},
		{name: "duplicate limit", method: http.MethodGet, path: releases + "?limit=2&limit=3", token: testToken, contains: `"invalid_query"`, status: 400},
		{name: "oversized limit", method: http.MethodGet, path: releases + "?limit=101", token: testToken, contains: `"invalid_limit"`, status: 400},
		{name: "exact release", method: http.MethodGet, path: releases + "/7", token: testToken, operation: "read", contains: `"restoredFromRevision":2`, status: 200, revisions: [3]int64{7}},
		{name: "invalid path revision", method: http.MethodGet, path: releases + "/zero", token: testToken, contains: `"invalid_revision"`, status: 400},
		{name: "missing release", method: http.MethodGet, path: releases + "/99", token: testToken, operation: "read", contains: `"project_definition_release_not_found"`, status: 404, revisions: [3]int64{99}},
		{name: "compare changes", method: http.MethodPost, path: compare, body: `{"fromRevision":5,"toRevision":7}`, token: testToken, operation: "compare", contains: `"before":{"id":"delivery","name":"Task"}`, status: 200, revisions: [3]int64{5, 7}},
		{name: "compare same revision", method: http.MethodPost, path: compare, body: `{"fromRevision":7,"toRevision":7}`, token: testToken, operation: "compare", contains: `"changes":[]`, status: 200, revisions: [3]int64{7, 7}},
		{name: "comparison absent revision", method: http.MethodPost, path: compare, body: `{"fromRevision":5}`, token: testToken, contains: `"invalid_revision"`, status: 400},
		{name: "restore draft zero", method: http.MethodPost, path: restore, body: `{"revision":0,"baseProjectRevision":8}`, token: testToken, operation: "restore", contains: `"restoredFromRevision":7`, status: 200, revisions: [3]int64{7, 0, 8}},
		{name: "restore omitted revision", method: http.MethodPost, path: restore, body: `{"baseProjectRevision":8}`, token: testToken, contains: `"invalid_revision"`, status: 400},
		{name: "restore stale config", method: http.MethodPost, path: restore, body: `{"revision":4,"baseProjectRevision":7}`, token: testToken, operation: "restore", contains: `"stale_config_revision"`, status: 409, revisions: [3]int64{7, 4, 7}},
		{name: "application list", method: http.MethodGet, path: releases, token: oauthTestAccessToken, contains: `"application_operation_forbidden"`, status: 403},
		{name: "application detail", method: http.MethodGet, path: releases + "/7", token: oauthTestAccessToken, contains: `"application_operation_forbidden"`, status: 403},
		{name: "application compare", method: http.MethodPost, path: compare, token: oauthTestAccessToken, contains: `"application_operation_forbidden"`, status: 403},
		{name: "application restore", method: http.MethodPost, path: restore, token: oauthTestAccessToken, contains: `"application_operation_forbidden"`, status: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &projectDefinitionHistoryHTTPStore{}
			server := testServer(t, data)
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			request.Header.Set("Authorization", "Bearer "+tc.token)
			if tc.method == http.MethodPost {
				request.Header.Set("Content-Type", "application/json")
			}
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
				t.Fatalf("release route got %d: %s", response.Code, response.Body)
			}
			if data.operation != tc.operation || data.revisions != tc.revisions {
				t.Fatalf("unexpected store operation %s with revisions %v", data.operation, data.revisions)
			}
			if data.operation != "" && (data.projectID != "allowed" || data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.actor.RequestID != response.Header().Get("X-Request-ID")) {
				t.Fatalf("unexpected store scope: project %s, actor %+v", data.projectID, data.actor)
			}
		})
	}
}
