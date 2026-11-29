package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type spaceTemplateSyncTestStore struct {
	Store
	actor store.Principal
	space string
	id    string
}

func (s *spaceTemplateSyncTestStore) SpaceTemplateSyncLinks(_ context.Context, actor store.Principal, space string) ([]store.SpaceTemplateSyncLink, error) {
	s.actor, s.space = actor, space
	return nil, nil
}

func (s *spaceTemplateSyncTestStore) DetachSpaceTemplateSyncLink(_ context.Context, actor store.Principal, space, id string) (store.SpaceTemplateSyncLink, error) {
	s.actor, s.space, s.id = actor, space, id
	return store.SpaceTemplateSyncLink{ID: id, TargetSpaceID: space, Status: "detached"}, nil
}

func TestSpaceTemplateSyncRoutes(t *testing.T) {
	data := &spaceTemplateSyncTestStore{}
	server := signedInTestServer(t, data)
	const links = "/open/v1/spaces/space/template-sync-links"
	for _, row := range []struct {
		method, path, contains string
	}{
		{http.MethodGet, links, `"items":[]`},
		{http.MethodPost, links + "/link:detach", `"status":"detached"`},
	} {
		request := httptest.NewRequest(row.method, row.path, nil)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), row.contains) {
			t.Fatalf("%s %s: got %d %q", row.method, row.path, response.Code, response.Body)
		}
	}
	if data.actor.TenantID != "tenant" || data.actor.MemberID != "member" || data.space != "space" || data.id != "link" {
		t.Fatalf("unexpected forwarded link command: %+v", data)
	}
}
