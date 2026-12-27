package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const panoramaACLFirst = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

const panoramaACLSecond = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

const panoramaACLThird = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

type panoramaAccessHTTPStore struct {
	panoramaQueryTestStore
	policy viewsmodel.PanoramaViewAccessInput
	update *viewsmodel.PanoramaViewAccessInput
	actor  testworld.Actor
	reads  int
}

func (s *panoramaAccessHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *panoramaAccessHTTPStore) CreatePanoramaView(_ context.Context, actor viewsmodel.Actor, input viewsmodel.PanoramaViewInput) (viewsmodel.PanoramaView, error) {
	s.actor, s.viewInput = viewsActorPrincipal(actor), input
	s.policy = viewsmodel.PanoramaViewAccessInput{ViewAccessSettings: viewsmodel.ViewAccessSettings{
		Mode: "space", Grants: []viewsmodel.ViewAccessGrant{}, GroupGrants: []viewsmodel.ViewAccessGroupGrant{},
	}, Revision: panoramaACLFirst}
	if input.Access != nil {
		s.policy.ViewAccessSettings = *input.Access
	}
	input.Access = nil
	view := viewsmodel.PanoramaView{PanoramaViewInput: input, ID: "portfolio", Revision: panoramaACLFirst, CanEdit: true, CanDelete: true}
	if input.Visibility == "shared" {
		view.AccessMode, view.CanManageAccess = s.policy.Mode, true
	}
	return view, nil
}

func (s *panoramaAccessHTTPStore) PanoramaViewAccess(_ context.Context, actor viewsmodel.Actor, viewID string) (viewsmodel.PanoramaViewAccessInput, error) {
	s.actor = viewsActorPrincipal(actor)
	s.reads++
	if viewID != "portfolio" {
		return viewsmodel.PanoramaViewAccessInput{}, &errs.Error{Code: "panorama_view_not_found", Status: http.StatusNotFound}
	}
	return s.policy, nil
}

func (s *panoramaAccessHTTPStore) UpdatePanoramaViewAccess(_ context.Context, actor viewsmodel.Actor, viewID string, input viewsmodel.PanoramaViewAccessInput) (viewsmodel.PanoramaViewAccessInput, error) {
	s.actor, s.update = viewsActorPrincipal(actor), &input
	if viewID != "portfolio" {
		return viewsmodel.PanoramaViewAccessInput{}, &errs.Error{Code: "space_admin_required", Status: http.StatusForbidden}
	}
	if input.Revision != s.policy.Revision {
		return viewsmodel.PanoramaViewAccessInput{}, &errs.Error{Code: "stale_panorama_view_revision", Status: http.StatusConflict}
	}
	current := input
	if current.GroupGrants == nil {
		current.GroupGrants = []viewsmodel.ViewAccessGroupGrant{}
	}
	current.Revision = panoramaACLSecond
	if s.policy.Revision == panoramaACLSecond {
		current.Revision = panoramaACLThird
	}
	s.policy = current
	return current, nil
}

func TestPanoramaViewAccessTransport(t *testing.T) {
	const collection = "/open/v1/panorama-views"
	const view = collection + "/portfolio"
	const access = view + "/access"
	const create = `{"name":"Portfolio","spaceId":"home","visibility":"shared","sources":[{"projectId":"one","typeId":"issue"}]`
	const spacePolicy = `{"mode":"space","grants":[{"memberId":"coordinator","role":"collaborator"}],"groupGrants":[{"groupId":"review-team","role":"viewer"}]}`
	data := &panoramaAccessHTTPStore{}
	server := testServer(t, data)
	send := func(method, path, body, token string, want int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != want || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s returned HTTP %d, cache %q: %s", method, path, response.Code, response.Header().Get("Cache-Control"), response.Body)
		}
		return response
	}
	for _, body := range []string{
		create + `,"access":{"mode":"project","grants":[]}}`,
		create + `,"access":{"mode":"restricted","grants":[],"revision":1}}`,
		create + `,"access":{"mode":"space","grants":[],"groupGrants":null}}`,
		create + `,"access":null}`,
		strings.Replace(create, `"shared"`, `"private"`, 1) + `,"access":` + spacePolicy + `}`,
	} {
		send(http.MethodPost, collection, body, testToken, http.StatusBadRequest)
	}
	send(http.MethodPut, view, create+`,"revision":1,"access":`+spacePolicy+`}`, testToken, http.StatusBadRequest)
	if data.viewInput.Name != "" {
		t.Fatal("invalid panorama request reached the store")
	}
	private := send(http.MethodPost, collection, strings.Replace(create, `"shared"`, `"private"`, 1)+`}`, testToken, http.StatusCreated)
	if data.viewInput.Access != nil || strings.Contains(private.Body.String(), `"accessMode"`) || !strings.Contains(private.Body.String(), `"canManageAccess":false`) {
		t.Fatalf("personal panorama without access retained shared authoring settings: %s", private.Body)
	}
	created := send(http.MethodPost, collection, create+`,"access":`+spacePolicy+`}`, testToken, http.StatusCreated)
	if data.viewInput.Access == nil || data.viewInput.Access.Mode != "space" || len(data.viewInput.Access.Grants) != 1 || len(data.viewInput.Access.GroupGrants) != 1 ||
		data.viewInput.Access.GroupGrants[0].GroupID != "review-team" || data.viewInput.Access.GroupGrants[0].Role != "viewer" {
		t.Fatalf("panorama creation dropped the access settings: %+v", data.viewInput)
	}
	for _, expected := range []string{`"accessMode":"space"`, `"canEdit":true`, `"canDelete":true`, `"canManageAccess":true`} {
		if !strings.Contains(created.Body.String(), expected) {
			t.Fatalf("panorama metadata is missing %s: %s", expected, created.Body)
		}
	}
	if strings.Contains(created.Body.String(), `"access"`) || strings.Contains(created.Body.String(), `"groupGrants"`) {
		t.Fatalf("panorama metadata exposed the access roster: %s", created.Body)
	}
	const update = `{"mode":"restricted","grants":[],"groupGrants":[],"revision":"` + panoramaACLFirst + `"}`
	send(http.MethodGet, access, "", "", http.StatusUnauthorized)
	send(http.MethodGet, access, "", oauthTestAccessToken, http.StatusForbidden)
	send(http.MethodPut, access, update, oauthTestAccessToken, http.StatusForbidden)
	if data.reads != 0 || data.update != nil {
		t.Fatal("unauthorized panorama access request reached storage")
	}
	current := send(http.MethodGet, access, "", testToken, http.StatusOK)
	var policy viewsmodel.PanoramaViewAccessInput
	if err := json.Unmarshal(current.Body.Bytes(), &policy); err != nil || policy.Mode != "space" || policy.Revision != panoramaACLFirst || len(policy.Grants) != 1 ||
		len(policy.GroupGrants) != 1 || data.actor.MemberID != "member" || data.actor.TenantID != "tenant" {
		t.Fatalf("unexpected panorama access response or actor: %s %+v", current.Body, data.actor)
	}
	for _, malformed := range []string{
		`{"mode":"restricted","grants":[],"revision":"` + panoramaACLFirst + `"}`,
		`{"mode":"restricted","grants":[],"groupGrants":[],"revision":1}`,
		`{"mode":"restricted","grants":[],"groupGrants":[],"revision":"not-an-access-token"}`,
		`{"mode":"project","grants":[],"groupGrants":[],"revision":"` + panoramaACLFirst + `"}`,
		`{"mode":"restricted","grants":[],"groupGrants":[]}`,
		`{"mode":"restricted","groupGrants":[],"revision":"` + panoramaACLFirst + `"}`,
		`{"mode":"restricted","grants":[],"groupGrants":null,"revision":"` + panoramaACLFirst + `"}`,
		`{"mode":"restricted","grants":[],"groupGrants":[{"groupId":"team","role":"viewer","Role":"collaborator"}],"revision":"` + panoramaACLFirst + `"}`,
	} {
		send(http.MethodPut, access, malformed, testToken, http.StatusBadRequest)
	}
	if data.update != nil {
		t.Fatal("invalid panorama access update reached storage")
	}
	updated := send(http.MethodPut, access, update, testToken, http.StatusOK)
	if data.update == nil || len(data.update.GroupGrants) != 0 || !strings.Contains(updated.Body.String(), `"revision":"`+panoramaACLSecond+`"`) ||
		!strings.Contains(updated.Body.String(), `"groupGrants":[]`) {
		t.Fatalf("update kept group grants: %s", updated.Body)
	}
	stale := send(http.MethodPut, access, update, testToken, http.StatusConflict)
	if !strings.Contains(stale.Body.String(), `"stale_panorama_view_revision"`) {
		t.Fatalf("store revision error was not returned: %s", stale.Body)
	}
	const clear = `{"mode":"restricted","grants":[],"groupGrants":[],"revision":"` + panoramaACLSecond + `"}`
	cleared := send(http.MethodPut, access, clear, testToken, http.StatusOK)
	if data.update.GroupGrants == nil || len(data.update.GroupGrants) != 0 || !strings.Contains(cleared.Body.String(), `"grants":[]`) ||
		!strings.Contains(cleared.Body.String(), `"groupGrants":[]`) || !strings.Contains(cleared.Body.String(), `"revision":"`+panoramaACLThird+`"`) {
		t.Fatalf("explicit clear did not roundtrip empty grant arrays: %s", cleared.Body)
	}
	send(http.MethodGet, collection+"/hidden/access", "", testToken, http.StatusNotFound)
	send(http.MethodPut, collection+"/forbidden/access", clear, testToken, http.StatusForbidden)
}
