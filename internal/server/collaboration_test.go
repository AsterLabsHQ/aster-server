package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

type collaborationTestStore struct {
	definitionTestService
	workitemquery.ProjectReader
	actor     workitembiz.Actor
	defActor  definitionbiz.Actor
	workQuery workitembiz.MyWorkQuery
	project   string
	member    string
	role      string
}

func (s *collaborationTestStore) MyWork(_ context.Context, actor workitembiz.Actor, input workitembiz.MyWorkQuery) (workitembiz.MyWorkPage, error) {
	s.actor, s.workQuery = actor, input
	return workitembiz.MyWorkPage{}, nil
}

func (s *collaborationTestStore) SetProjectMember(_ context.Context, actor definitionbiz.Actor, project, member, role string) (definitionbiz.ProjectMember, error) {
	s.defActor, s.project, s.member, s.role = actor, project, member, role
	return definitionbiz.ProjectMember{ID: member, Role: role}, nil
}

func (s *collaborationTestStore) RemoveProjectMember(_ context.Context, actor definitionbiz.Actor, project, member string) error {
	s.defActor, s.project, s.member = actor, project, member
	return nil
}

func TestMyWorkQueryAndPrincipal(t *testing.T) {
	data := &collaborationTestStore{}
	server := signedInTestServer(t, data)
	for _, query := range []string{"limit=0", "limit=101", "limit=30&limit=50", "cursor=a&cursor=b", "sort=priority", "sort=", "sort=project&sort=dueDate", "includeCompleted=1"} {
		res := httptest.NewRecorder()
		server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/my-work?"+query, nil))
		if res.Code != http.StatusBadRequest || data.actor.MemberID() != "" {
			t.Fatalf("invalid query %s reached store or got %d", query, res.Code)
		}
	}

	res := httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/my-work?limit=15&cursor=abc&sort=dueDate&includeCompleted=true&memberId=somebody-else", nil))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` ||
		data.actor.MemberID() != "member" || data.actor.TenantID() != "tenant" ||
		!reflect.DeepEqual(data.workQuery, workitembiz.MyWorkQuery{Limit: 15, Cursor: "abc", ByDueDate: true, IncludeCompleted: true}) {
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
	if res.Code != http.StatusOK || data.project != "proj" || data.member != "zhou" || data.role != "editor" || data.defActor.MemberID() != "member" {
		t.Fatalf("unexpected role response or store call: %d %s, %+v", res.Code, res.Body, data)
	}
	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodDelete, "/open/v1/projects/proj/members/chen", nil))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 || data.member != "chen" {
		t.Fatalf("unexpected removal response: %d %s", res.Code, res.Body)
	}
}
