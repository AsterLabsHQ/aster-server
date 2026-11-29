package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type collaborationTestStore struct {
	Store
	actor     store.Principal
	workQuery store.MyWorkQuery
	project   string
	member    string
	role      string
}

func (s *collaborationTestStore) MyWork(_ context.Context, actor store.Principal, input store.MyWorkQuery) (store.MyWorkPage, error) {
	s.actor, s.workQuery = actor, input
	return store.MyWorkPage{}, nil
}

func (s *collaborationTestStore) SetProjectMember(_ context.Context, actor store.Principal, project, member, role string) (store.ProjectMember, error) {
	s.actor, s.project, s.member, s.role = actor, project, member, role
	return store.ProjectMember{ID: member, Role: role}, nil
}

func (s *collaborationTestStore) RemoveProjectMember(_ context.Context, actor store.Principal, project, member string) error {
	s.actor, s.project, s.member = actor, project, member
	return nil
}

func TestMyWorkQueryAndPrincipal(t *testing.T) {
	data := &collaborationTestStore{}
	server := signedInTestServer(t, data)
	for _, query := range []string{"limit=0", "limit=101", "limit=30&limit=50", "cursor=a&cursor=b"} {
		res := httptest.NewRecorder()
		server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/my-work?"+query, nil))
		if res.Code != http.StatusBadRequest || data.actor.MemberID != "" {
			t.Fatalf("invalid query %s reached store or got %d", query, res.Code)
		}
	}

	res := httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/my-work?limit=15&cursor=abc&memberId=somebody-else", nil))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` ||
		data.actor.MemberID != "member" || data.actor.TenantID != "tenant" ||
		data.workQuery.Limit != 15 || data.workQuery.Cursor != "abc" {
		t.Fatalf("unexpected my work response or store call: %d %s, %+v", res.Code, res.Body, data)
	}
}

func TestProjectMemberRoleCommands(t *testing.T) {
	data := &collaborationTestStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/proj/members/zhou"
	for _, body := range []string{`{"role":"owner"}`, `{"role":"editor","tenantId":"other"}`} {
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || data.member != "" {
			t.Fatalf("invalid role command reached store or got %d", res.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"role":"editor"}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || data.project != "proj" || data.member != "zhou" || data.role != "editor" || data.actor.MemberID != "member" {
		t.Fatalf("unexpected role response or store call: %d %s, %+v", res.Code, res.Body, data)
	}
	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodDelete, "/open/v1/projects/proj/members/chen", nil))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 || data.member != "chen" {
		t.Fatalf("unexpected removal response: %d %s", res.Code, res.Body)
	}
}
