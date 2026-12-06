package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/store"
)

type nodeGrantsHTTPStore struct {
	Store
	actor store.Principal
	space string
	line  string
	input *store.ReplaceBusinessLineNodeGrantsInput
}

func (*nodeGrantsHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *nodeGrantsHTTPStore) SpaceBusinessLineNodeGrants(_ context.Context, actor store.Principal, spaceID, lineID string) (store.BusinessLineNodeGrants, error) {
	s.actor, s.space, s.line = actor, spaceID, lineID
	if spaceID == "member-space" {
		return store.BusinessLineNodeGrants{}, &store.Error{Status: http.StatusForbidden, Code: "space_admin_required"}
	}
	if lineID == "missing" {
		return store.BusinessLineNodeGrants{}, &store.Error{Status: http.StatusNotFound, Code: "business_line_not_found"}
	}
	return store.BusinessLineNodeGrants{
		Grants: []store.BusinessLineNodeGrant{}, Candidates: []store.Member{{ID: "member-a", Name: "Candidate A"}},
	}, nil
}

func (s *nodeGrantsHTTPStore) ReplaceSpaceBusinessLineNodeGrants(_ context.Context, actor store.Principal, spaceID, lineID string, input store.ReplaceBusinessLineNodeGrantsInput) (store.BusinessLineNodeGrants, error) {
	s.actor, s.space, s.line, s.input = actor, spaceID, lineID, &input
	if input.Revision != 0 {
		return store.BusinessLineNodeGrants{}, &store.Error{Status: http.StatusConflict, Code: "stale_business_line_node_grants_revision"}
	}
	return store.BusinessLineNodeGrants{Revision: 1, Grants: input.Grants}, nil
}

func TestBusinessLineNodeGrantIdentity(t *testing.T) {
	const path = "/open/v1/spaces/space-a/business-lines/root/node-grants"
	for _, tc := range []struct {
		method, path, token, responsePart string
		status                            int
		reachesStore                      bool
	}{
		{http.MethodGet, path, "", "unauthenticated", http.StatusUnauthorized, false},
		{http.MethodGet, path, oauthTestAccessToken, "application_operation_forbidden", http.StatusForbidden, false},
		{http.MethodPut, path, oauthTestAccessToken, "application_operation_forbidden", http.StatusForbidden, false},
		{http.MethodGet, path, testToken, `"candidates":[{"id":"member-a","name":"Candidate A"}]`, http.StatusOK, true},
		{http.MethodGet, "/open/v1/spaces/member-space/business-lines/root/node-grants", testToken, "space_admin_required", http.StatusForbidden, true},
		{http.MethodGet, "/open/v1/spaces/space-a/business-lines/missing/node-grants", testToken, "business_line_not_found", http.StatusNotFound, true},
	} {
		repo := &nodeGrantsHTTPStore{}
		res := serveBusinessLineRequest(testServer(t, repo), tc.method, tc.path, tc.token, "")
		if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.responsePart) ||
			(repo.space != "") != tc.reachesStore || repo.actor.IsApplication() {
			t.Fatalf("%s %s returned %d: %s; store scope %s/%s and caller %+v", tc.method, tc.path, res.Code, res.Body, repo.space, repo.line, repo.actor)
		}
	}
}

func TestBusinessLineNodeGrantReplacement(t *testing.T) {
	const path = "/open/v1/spaces/space-a/business-lines/root/node-grants"
	const memberGrant = `{"memberId":"member-a","role":"admin"}`
	for _, body := range []string{
		`{"grants":[]}`,
		`{"revision":0,"grants":[],"candidates":[]}`,
		`{"revision":1.5,"grants":[]}`,
		`{"revision":-1,"grants":[]}`,
		`{"revision":0,"grants":null}`,
		`{"revision":0,"grants":[null]}`,
		`{"revision":0,"grants":[{"memberId":"member-a"}]}`,
		`{"revision":0,"grants":[{"memberId":"member-a","role":"space_admin"}]}`,
		`{"revision":0,"grants":[{"memberId":"bad id","role":"admin"}]}`,
		`{"revision":0,"grants":[{"memberId":"member-a","role":"admin","includeDescendants":null}]}`,
		`{"revision":0,"grants":[{"memberId":"member-a","role":"admin","includeDescendants":"true"}]}`,
		`{"revision":0,"grants":[{"memberId":"member-a","role":"admin","effective":true}]}`,
		`{"revision":0,"grants":[{"memberId":"a","memberId":"b","role":"admin"}]}`,
		`{"revision":0,"grants":[` + memberGrant + `,{"memberId":"member-a","role":"super_admin"}]}`,
		`{"revision":0,"grants":[` + strings.Repeat(memberGrant+",", 200) + memberGrant + `]}`,
	} {
		repo := &nodeGrantsHTTPStore{}
		res := serveBusinessLineRequest(testServer(t, repo), http.MethodPut, path, testToken, body)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_json") || repo.input != nil {
			t.Fatalf("invalid grant input returned %d: %s, request length %d", res.Code, res.Body, len(body))
		}
	}

	repo := &nodeGrantsHTTPStore{}
	server := testServer(t, repo)
	body := `{"revision":0,"grants":[` + memberGrant + `,{"memberId":"member-b","role":"super_admin","includeDescendants":true}]}`
	res := serveBusinessLineRequest(server, http.MethodPut, path, testToken, body)
	if res.Code != http.StatusOK || repo.input == nil || repo.space != "space-a" || repo.line != "root" ||
		len(repo.input.Grants) != 2 || repo.input.Grants[0].IncludeDescendants || !repo.input.Grants[1].IncludeDescendants ||
		!strings.Contains(res.Body.String(), `"includeDescendants":false`) || !strings.Contains(res.Body.String(), `"revision":1`) {
		t.Fatalf("valid grant replacement returned %d: %s, input %+v", res.Code, res.Body, repo.input)
	}
	res = serveBusinessLineRequest(server, http.MethodPut, path, testToken, `{"revision":9,"grants":[]}`)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "stale_business_line_node_grants_revision") ||
		repo.input == nil || repo.input.Revision != 9 || repo.input.Grants == nil || len(repo.input.Grants) != 0 {
		t.Fatalf("stale clear returned %d: %s, input %+v", res.Code, res.Body, repo.input)
	}
}
