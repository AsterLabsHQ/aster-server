package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type templateRecycleHTTPStore struct {
	testStore
	actor      definitionbiz.Actor
	method, id string
	revision   int64
	query      definitionbiz.RecordPageQuery
	calls      int
	entry      definitionbiz.TemplateRecycleBinEntry
	err        error
}

func (s *templateRecycleHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *templateRecycleHTTPStore) TemplateRecycleBin(_ context.Context, actor definitionbiz.Actor, query definitionbiz.RecordPageQuery) (definitionbiz.TemplateRecycleBinPage, error) {
	s.actor, s.query, s.method = actor, query, http.MethodGet
	s.calls++
	return definitionbiz.TemplateRecycleBinPage{}, s.err
}

func (s *templateRecycleHTTPStore) DeleteTemplate(_ context.Context, actor definitionbiz.Actor, id string, revision int64) (definitionbiz.TemplateRecycleBinEntry, error) {
	s.actor, s.id, s.revision, s.method = actor, id, revision, http.MethodDelete
	s.calls++
	return s.entry, s.err
}

func (s *templateRecycleHTTPStore) RestoreTemplateFromRecycleBin(_ context.Context, actor definitionbiz.Actor, id string, revision int64) (definitionbiz.TemplateRecycleBinEntry, error) {
	s.actor, s.id, s.revision, s.method = actor, id, revision, http.MethodPost
	s.calls++
	return s.entry, s.err
}

func TestTemplateRecycleBinTransport(t *testing.T) {
	const (
		id      = "custom-template"
		list    = "/open/v1/templates/recycle-bin"
		delete  = "/open/v1/templates/" + id
		restore = list + "/" + id + ":restore"
	)
	data := &templateRecycleHTTPStore{}
	server := testServer(t, data)
	for _, route := range []struct{ method, path, body string }{
		{http.MethodGet, list, ""},
		{http.MethodDelete, delete + "?revision=4", ""},
		{http.MethodPost, restore, `{"revision":5}`},
	} {
		sendPanoramaMetricRequest(t, server, route.method, route.path, route.body, "", http.StatusUnauthorized)
		sendPanoramaMetricRequest(t, server, route.method, route.path, route.body, oauthTestAccessToken, http.StatusForbidden)
	}
	for _, query := range []string{"", "?revision=0", "?revision=1&revision=2", "?revision=4&force=true"} {
		sendPanoramaMetricRequest(t, server, http.MethodDelete, delete+query, "", testToken, http.StatusBadRequest)
	}
	sendPanoramaMetricRequest(t, server, http.MethodDelete, delete+"?revision=4", `{}`, testToken, http.StatusBadRequest)
	sendPanoramaMetricRequest(t, server, http.MethodGet, list+"?limit=101", "", testToken, http.StatusBadRequest)
	sendPanoramaMetricRequest(t, server, http.MethodPost, restore, `{"revision":5,"revision":6}`, testToken, http.StatusBadRequest)
	if data.calls != 0 {
		t.Fatalf("invalid or unauthorized requests reached the store %d times", data.calls)
	}
	response := sendPanoramaMetricRequest(t, server, http.MethodGet, list+"?limit=3&cursor=next", "", testToken, http.StatusOK)
	if data.method != http.MethodGet || data.actor.MemberID() != "member" || data.query.Limit != 3 || data.query.Cursor != "next" ||
		!strings.Contains(response.Body.String(), `"items":[]`) {
		t.Fatalf("list lost caller, pagination or empty array: %+v %s", data.query, response.Body)
	}
	deletedAt := time.Date(2026, time.November, 28, 9, 0, 0, 0, time.UTC)
	data.entry = configmodel.TemplateRecycleBinEntry{ID: id, Name: "Release checklist", Revision: 5, DeletedAt: &deletedAt, DeletedByMemberID: "member"}
	response = sendPanoramaMetricRequest(t, server, http.MethodDelete, delete+"?revision=4", "", testToken, http.StatusOK)
	var result configmodel.TemplateRecycleBinEntry
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.ID != id || result.DeletedAt == nil ||
		!result.DeletedAt.Equal(deletedAt) || result.DeletedByMemberID != "member" || data.revision != 4 || data.id != id {
		t.Fatalf("deletion lost lifecycle revision, route or audit metadata: %v %s", err, response.Body)
	}
	data.entry.Revision, data.entry.DeletedAt, data.entry.DeletedByMemberID = 6, nil, ""
	response = sendPanoramaMetricRequest(t, server, http.MethodPost, restore, `{"revision":5}`, testToken, http.StatusOK)
	if data.method != http.MethodPost || data.id != id || data.revision != 5 || strings.Contains(response.Body.String(), "deletedAt") {
		t.Fatalf("restore lost route or returned stale deletion metadata: %s", response.Body)
	}
	data.err = &errs.Error{Status: http.StatusConflict, Code: "stale_template_lifecycle_revision"}
	response = sendPanoramaMetricRequest(t, server, http.MethodDelete, delete+"?revision=4", "", testToken, http.StatusConflict)
	if !strings.Contains(response.Body.String(), `"code":"stale_template_lifecycle_revision"`) {
		t.Fatalf("deletion hid the domain error: %s", response.Body)
	}
}
