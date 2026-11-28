package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

type viewRecycleBinHTTPStore struct {
	testStore
	actor                  store.Principal
	kind, targetID, viewID string
	query                  store.RecordPageQuery
	revision               int64
	calls                  int
	page                   store.ViewRecycleBinPage
	entry                  store.ViewRecycleBinEntry
	err                    error
}

func (s *viewRecycleBinHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (store.Principal, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *viewRecycleBinHTTPStore) capture(actor store.Principal, kind, targetID string) {
	s.actor, s.kind, s.targetID = actor, kind, targetID
	s.calls++
}

func (s *viewRecycleBinHTTPStore) ViewRecycleBin(_ context.Context, actor store.Principal, projectID string,
	query store.RecordPageQuery,
) (store.ViewRecycleBinPage, error) {
	s.capture(actor, "project", projectID)
	s.query = query
	return s.page, s.err
}

func (s *viewRecycleBinHTTPStore) PanoramaViewRecycleBin(_ context.Context, actor store.Principal, spaceID string,
	query store.RecordPageQuery,
) (store.ViewRecycleBinPage, error) {
	s.capture(actor, "panorama", spaceID)
	s.query = query
	return s.page, s.err
}

func (s *viewRecycleBinHTTPStore) RestoreViewFromRecycleBin(_ context.Context, actor store.Principal, projectID, viewID string,
	revision int64,
) (store.ViewRecycleBinEntry, error) {
	s.capture(actor, "project", projectID)
	s.viewID, s.revision = viewID, revision
	return s.entry, s.err
}

func (s *viewRecycleBinHTTPStore) RestorePanoramaViewFromRecycleBin(_ context.Context, actor store.Principal, spaceID, viewID string,
	revision int64,
) (store.ViewRecycleBinEntry, error) {
	s.capture(actor, "panorama", spaceID)
	s.viewID, s.revision = viewID, revision
	return s.entry, s.err
}

func TestViewRecycleBinTransport(t *testing.T) {
	type route struct {
		list, kind, targetID, notFound, stale string
	}
	for _, scope := range []route{
		{"/open/v1/projects/delivery/view-recycle-bin", "project", "delivery", "view_not_found", "stale_view_revision"},
		{"/open/v1/spaces/production/panorama-view-recycle-bin", "panorama", "production", "panorama_view_not_found", "stale_panorama_view_revision"},
	} {
		t.Run(scope.kind, func(t *testing.T) {
			const body = `{"revision":7}`
			restore := scope.list + "/saved-view:restore"
			data := &viewRecycleBinHTTPStore{}
			server := testServer(t, data, false)
			sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list, "", "", http.StatusUnauthorized)
			sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, "", http.StatusUnauthorized)
			sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list, "", oauthTestAccessToken, http.StatusForbidden)
			sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, oauthTestAccessToken, http.StatusForbidden)
			for _, query := range []string{"limit=0", "limit=101", "limit=1&limit=2", "cursor=a&cursor=b", "unknown=true",
				"cursor=" + strings.Repeat("x", 513)} {
				sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list+"?"+query, "", testToken, http.StatusBadRequest)
			}
			for _, invalid := range []string{
				`{}`, `{"revision":null}`, `{"revision":"7"}`, `{"revision":7.1}`,
				`{"revision":7,"revision":8}`, `{"revision":7,"visibility":"shared"}`,
			} {
				response := sendPanoramaMetricRequest(t, server, http.MethodPost, restore, invalid, testToken, http.StatusBadRequest)
				if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
					t.Fatalf("invalid restore shape used the wrong code: %s", response.Body)
				}
			}
			response := sendPanoramaMetricRequest(t, server, http.MethodPost, restore, `{"revision":0}`, testToken, http.StatusBadRequest)
			if data.calls != 0 || !strings.Contains(response.Body.String(), `"code":"invalid_revision"`) {
				t.Fatalf("unauthorized or invalid request reached storage: %s", response.Body)
			}

			response = sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list, "", testToken, http.StatusOK)
			if !strings.Contains(response.Body.String(), `"items":[]`) || data.query.Limit != 50 || data.actor.MemberID != "member" ||
				data.kind != scope.kind || data.targetID != scope.targetID {
				t.Fatalf("recycle bin list lost caller, scope, default paging or empty items: %s", response.Body)
			}
			deleted := store.ViewRecycleBinEntry{ID: "saved-view", Name: "Release", Visibility: "shared", Revision: 7,
				DeletedAt: time.Date(2026, time.November, 28, 9, 30, 0, 0, time.UTC), DeletedByMemberID: "member"}
			data.page = store.ViewRecycleBinPage{Items: []store.ViewRecycleBinEntry{deleted}, NextCursor: "next-page"}
			response = sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list+"?limit=14&cursor=first-page", "", testToken, http.StatusOK)
			var page store.ViewRecycleBinPage
			if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || data.query.Limit != 14 || data.query.Cursor != "first-page" ||
				len(page.Items) != 1 || page.Items[0] != deleted || page.NextCursor != "next-page" {
				t.Fatalf("recycle bin paging or deletion metadata was lost: %v %s", err, response.Body)
			}
			data.err = &store.Error{Status: http.StatusBadRequest, Code: "invalid_cursor"}
			response = sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list+"?cursor=other-scope", "", testToken, http.StatusBadRequest)
			if !strings.Contains(response.Body.String(), `"code":"invalid_cursor"`) {
				t.Fatalf("recycle bin hid invalid scoped cursor: %s", response.Body)
			}

			data.err = nil
			data.entry = deleted
			data.entry.Revision++
			response = sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, testToken, http.StatusOK)
			var entry store.ViewRecycleBinEntry
			if err := json.Unmarshal(response.Body.Bytes(), &entry); err != nil || entry != data.entry || data.viewID != deleted.ID ||
				data.targetID != scope.targetID || data.kind != scope.kind || data.revision != deleted.Revision {
				t.Fatalf("restoration lost its path, revision or prior deletion metadata: %v %s", err, response.Body)
			}
			for _, issue := range []store.Error{
				{Status: http.StatusNotFound, Code: scope.notFound}, {Status: http.StatusConflict, Code: scope.stale},
			} {
				data.err = &issue
				response = sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, testToken, issue.Status)
				if !strings.Contains(response.Body.String(), `"code":"`+issue.Code+`"`) {
					t.Fatalf("restore hid a domain error: %s", response.Body)
				}
			}
		})
	}
}
