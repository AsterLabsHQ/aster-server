package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const panoramaPinsFirst = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

const panoramaPinsSecond = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

const panoramaPinsThird = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

type panoramaMembershipHTTPStore struct {
	panoramaQueryTestStore
	view       viewsmodel.PanoramaView
	actor      testworld.Actor
	membership *viewsmodel.PanoramaViewMembershipInput
}

func (s *panoramaMembershipHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *panoramaMembershipHTTPStore) CreatePanoramaView(_ context.Context, actor viewsmodel.Actor, input viewsmodel.PanoramaViewInput) (viewsmodel.PanoramaView, error) {
	s.actor, s.viewInput = viewsActorPrincipal(actor), input
	input.Records = nil
	s.view = viewsmodel.PanoramaView{PanoramaViewInput: input, ID: "portfolio", Revision: panoramaPinsFirst, CanEdit: true, CanDelete: true}
	return s.view, nil
}

func (s *panoramaMembershipHTTPStore) UpdatePanoramaView(_ context.Context, actor viewsmodel.Actor, viewID string, input viewsmodel.PanoramaViewEditInput) (viewsmodel.PanoramaView, error) {
	s.actor = viewsActorPrincipal(actor)
	if viewID != s.view.ID || input.Revision != s.view.Revision {
		return viewsmodel.PanoramaView{}, &errs.Error{Code: "stale_panorama_view_revision", Status: http.StatusConflict}
	}
	return s.view, nil
}

func (s *panoramaMembershipHTTPStore) UpdatePanoramaViewMembership(_ context.Context, actor viewsmodel.Actor, viewID string, input viewsmodel.PanoramaViewMembershipInput) (viewsmodel.PanoramaView, error) {
	s.actor, s.membership = viewsActorPrincipal(actor), &input
	if viewID != s.view.ID {
		return viewsmodel.PanoramaView{}, &errs.Error{Code: "panorama_view_not_found", Status: http.StatusNotFound}
	}
	if s.view.Scope != "fixed" {
		return viewsmodel.PanoramaView{}, &errs.Error{Code: "panorama_view_not_fixed", Status: http.StatusConflict}
	}
	if input.Revision != s.view.Revision {
		return viewsmodel.PanoramaView{}, &errs.Error{Code: "stale_panorama_view_revision", Status: http.StatusConflict}
	}
	if s.view.Revision == panoramaPinsFirst {
		s.view.Revision = panoramaPinsSecond
	} else {
		s.view.Revision = panoramaPinsThird
	}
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
	server := testServer(t, data)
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

	conditional := send(http.MethodPost, collection, base+`,"scope":"condition"}`, testToken, http.StatusCreated)
	if data.viewInput.Scope != "condition" || data.viewInput.Records != nil || !strings.Contains(conditional.Body.String(), `"scope":"condition"`) {
		t.Fatalf("condition scope did not round-trip: %+v %s", data.viewInput, conditional.Body)
	}
	const edit = `{"revision":"` + panoramaPinsFirst + `","addRecords":[` + refOne + `],"removeRecords":[` + refTwo + `]}`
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

	rows := make([]viewsmodel.PanoramaViewRecordRef, 500)
	for i := range rows {
		rows[i] = viewsmodel.PanoramaViewRecordRef{ProjectID: strings.Repeat("x", 128), RecordID: fmt.Sprintf("01961409-0ed9-720a-902a-%012x", i+100)}
	}
	fullBatch, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		`{"addRecords":[` + refOne + `]}`,
		`{"revision":0,"addRecords":[` + refOne + `]}`,
		`{"revision":"` + panoramaPinsFirst + `","addRecords":[],"removeRecords":[]}`,
		`{"revision":"` + panoramaPinsFirst + `","addRecords":null,"removeRecords":[` + refOne + `]}`,
		`{"revision":"` + panoramaPinsFirst + `","addRecords":[null]}`,
		`{"revision":"` + panoramaPinsFirst + `","addRecords":[{"projectId":"one","recordId":"with/slash"}]}`,
		`{"revision":"` + panoramaPinsFirst + `","addRecords":[{"projectId":"one","recordId":"legacy-record"}]}`,
		`{"revision":"` + panoramaPinsFirst + `","addRecords":[{"projectId":"one","recordId":"` + httpTestRecordID + `","title":"Unknown"}]}`,
		`{"revision":"` + panoramaPinsFirst + `","addRecords":[` + refOne + `,` + refOne + `]}`,
		`{"revision":"` + panoramaPinsFirst + `","addRecords":[` + refOne + `],"removeRecords":[` + refOne + `]}`,
		`{"revision":"` + panoramaPinsFirst + `","addRecords":` + string(fullBatch) + `,"removeRecords":[` + refTwo + `]}`,
	} {
		send(http.MethodPatch, membership, input, testToken, http.StatusBadRequest)
	}
	send(http.MethodPatch, membership, edit, "", http.StatusUnauthorized)
	send(http.MethodPatch, membership, edit, oauthTestAccessToken, http.StatusForbidden)
	if data.membership != nil {
		t.Fatal("invalid or unauthorized panorama membership command reached storage")
	}
	updated := send(http.MethodPatch, membership, edit, testToken, http.StatusOK)
	if data.membership == nil || data.membership.Revision != panoramaPinsFirst || len(data.membership.AddRecords) != 1 || len(data.membership.RemoveRecords) != 1 ||
		data.membership.AddRecords[0].ProjectID != "one" || data.membership.RemoveRecords[0].ProjectID != "two" || data.actor.MemberID != "member" ||
		!strings.Contains(updated.Body.String(), `"revision":"`+panoramaPinsSecond+`"`) || strings.Contains(updated.Body.String(), `"records"`) {
		t.Fatalf("cross-project membership edit did not roundtrip: %+v %s", data.membership, updated.Body)
	}
	stale := send(http.MethodPatch, membership, edit, testToken, http.StatusConflict)
	if !strings.Contains(stale.Body.String(), `"stale_panorama_view_revision"`) {
		t.Fatalf("membership revision conflict was not preserved: %s", stale.Body)
	}
	send(http.MethodPatch, membership, `{"revision":"`+panoramaPinsSecond+`","addRecords":`+string(fullBatch)+`}`, testToken, http.StatusOK)
	updated = send(http.MethodPut, view, `{"revision":"`+panoramaPinsThird+`"}`, testToken, http.StatusOK)
	if !strings.Contains(updated.Body.String(), `"scope":"fixed"`) {
		t.Fatalf("partial settings update did not preserve fixed scope: %s", updated.Body)
	}
	send(http.MethodPut, view, `{"revision":"`+panoramaPinsThird+`","scope":"condition"}`, testToken, http.StatusBadRequest)
}
