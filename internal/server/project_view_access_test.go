package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

type projectViewAccessHTTPStore struct {
	viewsAndTemplatesTestStore
	accessReads    int
	accessRevision int64
	updates        *viewsmodel.ViewAccessInput
}

func (s *projectViewAccessHTTPStore) ProjectViewAccess(_ context.Context, actor viewsmodel.Actor, projectID, viewID string) (viewsmodel.ViewAccessInput, error) {
	s.accessReads++
	s.actor, s.project = viewsActorPrincipal(actor), projectID
	if viewID != s.viewID {
		return viewsmodel.ViewAccessInput{}, &errs.Error{Code: "project_admin_required", Status: http.StatusForbidden}
	}
	return viewsmodel.ViewAccessInput{ViewAccessSettings: *s.view.Access, Revision: s.accessRevision}, nil
}

func (s *projectViewAccessHTTPStore) UpdateProjectViewAccess(_ context.Context, actor viewsmodel.Actor, projectID, viewID string, input viewsmodel.ViewAccessInput) (viewsmodel.ViewAccessInput, error) {
	s.actor, s.project, s.viewID = viewsActorPrincipal(actor), projectID, viewID
	s.updates = &input
	if input.Revision != s.accessRevision {
		return viewsmodel.ViewAccessInput{}, &errs.Error{Code: "stale_view_revision", Status: http.StatusConflict}
	}
	current := input
	if current.GroupGrants == nil {
		current.GroupGrants = []viewsmodel.ViewAccessGroupGrant{}
	}
	s.view.Access = &current.ViewAccessSettings
	current.Revision++
	s.accessRevision = current.Revision
	return current, nil
}

func TestProjectViewAccessTransport(t *testing.T) {
	const directory = "/open/v1/projects/project-a/views"
	const detail = directory + "/view-a"
	const access = detail + "/access"
	const create = `{"name":"Release review","visibility":"shared","mode":"list"`
	const projectSettings = `{"mode":"project","grants":[{"memberId":"one","role":"collaborator"},{"memberId":"two","role":"viewer"}],"groupGrants":[{"groupId":"one","role":"collaborator"},{"groupId":"reviewers","role":"viewer"}]}`
	data := &projectViewAccessHTTPStore{accessRevision: 1}
	server := testServer(t, data)
	send := func(method, path, payload, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(payload))
		if payload != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != status || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s returned HTTP %d, cache %q: %s", method, path, response.Code, response.Header().Get("Cache-Control"), response.Body)
		}
		return response
	}
	for _, input := range []string{
		create + `,"Access":` + projectSettings + `}`,
		create + `,"access":{"mode":"project","grants":[],"revision":1}}`,
		create + `,"access":{"mode":"project"}}`,
		create + `,"access":{"mode":"space","grants":[]}}`,
		create + `,"access":null}`,
		create + `,"access":{"mode":"project","grants":[],"groupGrants":null}}`,
		create + `,"vi\u017fibility":"private","access":` + projectSettings + `}`,
		`{"name":"Private","visibility":"private","mode":"list","access":` + projectSettings + `}`,
	} {
		send(http.MethodPost, directory, input, testToken, http.StatusBadRequest)
	}
	send(http.MethodPut, detail, create+`,"revision":1,"access":`+projectSettings+`}`, testToken, http.StatusBadRequest)
	if data.viewID != "" {
		t.Fatal("invalid access settings reached view create or settings update")
	}
	send(http.MethodPost, directory, create+`,"access":{"mode":"project","grants":[]}}`, testToken, http.StatusCreated)
	if data.view.Access == nil || data.view.Access.GroupGrants != nil {
		t.Fatal("creating a view without groups added grants")
	}
	created := send(http.MethodPost, directory, create+`,"access":`+projectSettings+`}`, testToken, http.StatusCreated)
	if data.view.Access == nil || data.view.Access.Mode != "project" || len(data.view.Access.Grants) != 2 || len(data.view.Access.GroupGrants) != 2 ||
		data.view.Access.GroupGrants[0].GroupID != "one" || data.view.Access.GroupGrants[0].Role != "collaborator" || created.Header().Get("Location") != detail {
		t.Fatalf("shared access settings did not reach view creation: %s", created.Body)
	}
	for _, response := range []*httptest.ResponseRecorder{created, send(http.MethodGet, detail, "", testToken, http.StatusOK), send(http.MethodGet, directory, "", testToken, http.StatusOK)} {
		if !strings.Contains(response.Body.String(), `"accessMode":"project"`) || !strings.Contains(response.Body.String(), `"canManageAccess":true`) ||
			strings.Contains(response.Body.String(), `"access"`) || strings.Contains(response.Body.String(), `"grants"`) || strings.Contains(response.Body.String(), `"groupGrants"`) {
			t.Fatalf("view metadata projected access settings incorrectly: %s", response.Body)
		}
	}

	memberUpdate, err := json.Marshal(viewsmodel.ViewAccessInput{Revision: 1, ViewAccessSettings: viewsmodel.ViewAccessSettings{
		Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{}, GroupGrants: []viewsmodel.ViewAccessGroupGrant{},
	}})
	if err != nil {
		t.Fatal(err)
	}
	send(http.MethodGet, access, "", "", http.StatusUnauthorized)
	send(http.MethodGet, access, "", oauthTestAccessToken, http.StatusForbidden)
	send(http.MethodPut, access, string(memberUpdate), oauthTestAccessToken, http.StatusForbidden)
	if data.accessReads != 0 || data.updates != nil {
		t.Fatal("unauthorized request reached the access settings store")
	}
	response := send(http.MethodGet, access, "", testToken, http.StatusOK)
	var settings viewsmodel.ViewAccessInput
	if err := json.Unmarshal(response.Body.Bytes(), &settings); err != nil || settings.Mode != "project" || settings.Revision != 1 || len(settings.Grants) != 2 ||
		len(settings.GroupGrants) != 2 || settings.GroupGrants[1].GroupID != "reviewers" || settings.GroupGrants[1].Role != "viewer" || data.project != "project-a" || data.actor.MemberID != "member" {
		t.Fatalf("unexpected access settings or identity: %+v %s", settings, response.Body)
	}
	denied := send(http.MethodGet, directory+"/forbidden/access", "", testToken, http.StatusForbidden)
	if !strings.Contains(denied.Body.String(), `"project_admin_required"`) {
		t.Fatalf("access endpoint did not return the store permission error: %s", denied.Body)
	}
	tooMany := make([]viewsmodel.ViewAccessGrant, 201)
	for i := range tooMany {
		tooMany[i] = viewsmodel.ViewAccessGrant{MemberID: "member-" + strconv.Itoa(i), Role: "viewer"}
	}
	grantsJSON, err := json.Marshal(tooMany)
	if err != nil {
		t.Fatal(err)
	}
	maxMemberGrantsJSON, err := json.Marshal(tooMany[:200])
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		`{"mode":"project","grants":[],"groupGrants":[]}`,
		`{"revision":1,"mode":"project","grants":[]}`,
		`{"revision":0,"mode":"project","grants":[],"groupGrants":[]}`,
		`{"revision":1,"mode":"project","groupGrants":[]}`,
		`{"revision":1,"grants":[],"groupGrants":[]}`,
		`{"revision":1,"mode":"project","grants":null,"groupGrants":[]}`,
		`{"revision":1,"mode":"everyone","grants":[],"groupGrants":[]}`,
		`{"revision":1,"mode":"space","grants":[],"groupGrants":[]}`,
		`{"revision":1,"mode":"project","grants":[{"memberId":"one","role":"admin"}],"groupGrants":[]}`,
		`{"revision":1,"mode":"project","grants":[{"memberId":"one","MemberId":"two","role":"viewer"}],"groupGrants":[]}`,
		`{"revision":1,"mode":"restricted","grants":[{"memberId":"one","role":"viewer"},{"memberId":"one","role":"collaborator"}],"groupGrants":[]}`,
		`{"revision":1,"mode":"restricted","grants":[{"member_id":"one","role":"viewer"}],"groupGrants":[]}`,
		`{"revision":1,"mode":"restricted","grants":` + string(grantsJSON) + `,"groupGrants":[]}`,
		`{"revision":1,"mode":"restricted","grants":[],"groupGrants":null}`,
		`{"revision":1,"mode":"restricted","grants":[],"groupGrants":{}}`,
		`{"revision":1,"mode":"restricted","grants":[],"GroupGrants":[]}`,
		`{"revision":1,"mode":"restricted","grants":[],"groupGrants":[null]}`,
		`{"revision":1,"mode":"restricted","grants":[],"groupGrants":[{"memberId":"one","role":"viewer"}]}`,
		`{"revision":1,"mode":"restricted","grants":[],"groupGrants":[{"groupId":"one","GroupId":"two","role":"viewer"}]}`,
		`{"revision":1,"mode":"restricted","grants":[],"groupGrants":[{"groupId":"one","role":"viewer"},{"groupId":"one","role":"collaborator"}]}`,
		`{"revision":1,"mode":"restricted","grants":[],"groupGrants":[{"groupId":"a/b","role":"viewer"}]}`,
		`{"revision":1,"mode":"restricted","grants":[],"groupGrants":[{"groupId":"one","role":"admin"}]}`,
		`{"revision":1,"mode":"restricted","grants":` + string(maxMemberGrantsJSON) + `,"groupGrants":[{"groupId":"one","role":"viewer"}]}`,
	} {
		send(http.MethodPut, access, invalid, testToken, http.StatusBadRequest)
	}
	if data.updates != nil {
		t.Fatal("malformed access update reached the store")
	}
	stale := send(http.MethodPut, access, strings.Replace(string(memberUpdate), `"revision":1`, `"revision":2`, 1), testToken, http.StatusConflict)
	if !strings.Contains(stale.Body.String(), `"stale_view_revision"`) {
		t.Fatalf("access endpoint did not return the store revision error: %s", stale.Body)
	}
	updated := send(http.MethodPut, access, string(memberUpdate), testToken, http.StatusOK)
	if data.updates == nil || data.updates.Revision != 1 || data.updates.Mode != "restricted" || data.updates.Grants == nil || len(data.updates.GroupGrants) != 0 ||
		!strings.Contains(updated.Body.String(), `"revision":2`) || !strings.Contains(updated.Body.String(), `"grants":[]`) || !strings.Contains(updated.Body.String(), `"groupGrants":[]`) {
		t.Fatalf("update kept the group roster: %s", updated.Body)
	}
	clear, err := json.Marshal(viewsmodel.ViewAccessInput{Revision: 2, ViewAccessSettings: viewsmodel.ViewAccessSettings{
		Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{}, GroupGrants: []viewsmodel.ViewAccessGroupGrant{},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cleared := send(http.MethodPut, access, string(clear), testToken, http.StatusOK)
	if data.updates.GroupGrants == nil || len(data.updates.GroupGrants) != 0 || !strings.Contains(cleared.Body.String(), `"revision":3`) ||
		!strings.Contains(cleared.Body.String(), `"grants":[]`) || !strings.Contains(cleared.Body.String(), `"groupGrants":[]`) {
		t.Fatalf("explicit clear did not roundtrip empty grant arrays: %s", cleared.Body)
	}
}
