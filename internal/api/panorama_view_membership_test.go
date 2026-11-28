package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type panoramaMembershipHTTPStore struct {
	panoramaQueryTestStore
	view       store.PanoramaView
	actor      store.Principal
	membership *store.PanoramaViewMembershipInput
}

func (s *panoramaMembershipHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (store.Principal, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *panoramaMembershipHTTPStore) CreatePanoramaView(_ context.Context, actor store.Principal, input store.PanoramaViewInput) (store.PanoramaView, error) {
	s.actor, s.viewInput = actor, input
	input.Records, input.Revision = nil, 1
	s.view = store.PanoramaView{PanoramaViewInput: input, ID: "portfolio", CanEdit: true, CanDelete: true}
	return s.view, nil
}

func (s *panoramaMembershipHTTPStore) UpdatePanoramaView(_ context.Context, actor store.Principal, viewID string, input store.PanoramaViewInput) (store.PanoramaView, error) {
	s.actor, s.viewInput = actor, input
	if input.Scope != "" && input.Scope != s.view.Scope {
		return store.PanoramaView{}, &store.Error{Code: "immutable_panorama_view_scope", Status: http.StatusConflict}
	}
	input.Scope = s.view.Scope
	input.Revision++
	s.view.ID, s.view.PanoramaViewInput = viewID, input
	return s.view, nil
}

func (s *panoramaMembershipHTTPStore) UpdatePanoramaViewMembership(_ context.Context, actor store.Principal, viewID string, input store.PanoramaViewMembershipInput) (store.PanoramaView, error) {
	s.actor, s.membership = actor, &input
	if viewID != s.view.ID {
		return store.PanoramaView{}, &store.Error{Code: "panorama_view_not_found", Status: http.StatusNotFound}
	}
	if s.view.Scope != "fixed" {
		return store.PanoramaView{}, &store.Error{Code: "panorama_view_not_fixed", Status: http.StatusConflict}
	}
	if input.Revision != s.view.Revision {
		return store.PanoramaView{}, &store.Error{Code: "stale_panorama_view_revision", Status: http.StatusConflict}
	}
	s.view.Revision++
	return s.view, nil
}

func TestFixedPanoramaViewMembershipTransport(t *testing.T) {
	const collection = "/open/v1/panorama-views"
	const view = collection + "/portfolio"
	const membership = view + "/records"
	const base = `{"name":"Portfolio","spaceId":"home","visibility":"private","sources":[{"projectId":"one","typeId":"issue"},{"projectId":"two","typeId":"issue"}]`
	const refOne = `{"projectId":"one","recordId":"` + httpTestRecordID + `"}`
	const refTwo = `{"projectId":"two","recordId":"` + httpTestRecordID + `"}`
	data := &panoramaMembershipHTTPStore{}
	server := testServer(t, data, false)
	send := func(method, path, body, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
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
		base + `,"scope":"project"}`,
		base + `,"scope":null}`,
		base + `,"records":[]}`,
		base + `,"scope":"condition","records":[` + refOne + `]}`,
		base + `,"scope":"fixed","records":null}`,
		base + `,"scope":"fixed","records":[` + refOne + `,` + refOne + `]}`,
		base + `,"scope":"fixed","records":[{"projectId":"one","recordId":"` + httpTestRecordID + `","recordID":"` + httpTestRecordID + `"}]}`,
		base + `,"scope":"fixed","records":[{"projectId":"one"}]}`,
	} {
		send(http.MethodPost, collection, input, testToken, http.StatusBadRequest)
	}
	send(http.MethodPut, view, base+`,"revision":1,"records":[]}`, testToken, http.StatusBadRequest)
	if data.viewInput.Name != "" {
		t.Fatal("malformed panorama settings reached storage")
	}

	legacy := send(http.MethodPost, collection, base+`}`, testToken, http.StatusCreated)
	if data.viewInput.Scope != "" || data.viewInput.Records != nil || strings.Contains(legacy.Body.String(), `"scope"`) {
		t.Fatalf("existing create did not retain condition scope: %+v %s", data.viewInput, legacy.Body)
	}
	const edit = `{"revision":1,"addRecords":[` + refOne + `],"removeRecords":[` + refTwo + `]}`
	notFixed := send(http.MethodPatch, membership, edit, testToken, http.StatusConflict)
	if !strings.Contains(notFixed.Body.String(), `"panorama_view_not_fixed"`) {
		t.Fatalf("condition-view conflict was not preserved: %s", notFixed.Body)
	}
	data.membership = nil
	created := send(http.MethodPost, collection, base+`,"scope":"fixed","records":[`+refOne+`,`+refTwo+`]}`, testToken, http.StatusCreated)
	if data.viewInput.Scope != "fixed" || data.viewInput.Records == nil || len(*data.viewInput.Records) != 2 ||
		!strings.Contains(created.Body.String(), `"scope":"fixed"`) || strings.Contains(created.Body.String(), `"records"`) {
		t.Fatalf("fixed create did not roundtrip the scope and isolate the seed: %+v %s", data.viewInput, created.Body)
	}

	rows := make([]store.PanoramaViewRecordRef, 500)
	for i := range rows {
		rows[i] = store.PanoramaViewRecordRef{ProjectID: strings.Repeat("x", 128), RecordID: fmt.Sprintf("01961409-0ed9-720a-902a-%012x", i+100)}
	}
	fullBatch, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		`{"addRecords":[` + refOne + `]}`,
		`{"revision":0,"addRecords":[` + refOne + `]}`,
		`{"revision":1,"addRecords":[],"removeRecords":[]}`,
		`{"revision":1,"addRecords":null,"removeRecords":[` + refOne + `]}`,
		`{"revision":1,"addRecords":[null]}`,
		`{"revision":1,"addRecords":[{"projectId":"one","recordId":"with/slash"}]}`,
		`{"revision":1,"addRecords":[{"projectId":"one","recordId":"legacy-record"}]}`,
		`{"revision":1,"addRecords":[{"projectId":"one","recordId":"` + httpTestRecordID + `","title":"Unknown"}]}`,
		`{"revision":1,"addRecords":[` + refOne + `,` + refOne + `]}`,
		`{"revision":1,"addRecords":[` + refOne + `],"removeRecords":[` + refOne + `]}`,
		`{"revision":1,"addRecords":` + string(fullBatch) + `,"removeRecords":[` + refTwo + `]}`,
	} {
		send(http.MethodPatch, membership, input, testToken, http.StatusBadRequest)
	}
	send(http.MethodPatch, membership, edit, "", http.StatusUnauthorized)
	send(http.MethodPatch, membership, edit, oauthTestAccessToken, http.StatusForbidden)
	if data.membership != nil {
		t.Fatal("invalid or unauthorized panorama membership command reached storage")
	}
	updated := send(http.MethodPatch, membership, edit, testToken, http.StatusOK)
	if data.membership == nil || data.membership.Revision != 1 || len(data.membership.AddRecords) != 1 || len(data.membership.RemoveRecords) != 1 ||
		data.membership.AddRecords[0].ProjectID != "one" || data.membership.RemoveRecords[0].ProjectID != "two" || data.actor.MemberID != "member" ||
		!strings.Contains(updated.Body.String(), `"revision":2`) || strings.Contains(updated.Body.String(), `"records"`) {
		t.Fatalf("cross-project membership edit did not roundtrip: %+v %s", data.membership, updated.Body)
	}
	stale := send(http.MethodPatch, membership, edit, testToken, http.StatusConflict)
	if !strings.Contains(stale.Body.String(), `"stale_panorama_view_revision"`) {
		t.Fatalf("membership revision conflict was not preserved: %s", stale.Body)
	}
	send(http.MethodPatch, membership, `{"revision":2,"addRecords":`+string(fullBatch)+`}`, testToken, http.StatusOK)
	updated = send(http.MethodPut, view, base+`,"revision":3}`, testToken, http.StatusOK)
	if data.viewInput.Scope != "" || !strings.Contains(updated.Body.String(), `"scope":"fixed"`) {
		t.Fatalf("settings update did not preserve omitted scope: %+v %s", data.viewInput, updated.Body)
	}
	immutable := send(http.MethodPut, view, base+`,"revision":4,"scope":"condition"}`, testToken, http.StatusConflict)
	if !strings.Contains(immutable.Body.String(), `"immutable_panorama_view_scope"`) {
		t.Fatalf("fixed scope conflict was not preserved: %s", immutable.Body)
	}
}
