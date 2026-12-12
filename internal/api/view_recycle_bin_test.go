package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/tools/testworld"
)

type viewRecycleBinHTTPStore struct {
	testStore
	viewsWriteTestService
	actor                  testworld.Actor
	kind, targetID, viewID string
	query                  viewscontract.RecordPageQuery
	revision               viewscontract.ProjectViewLifecycleRevision
	panoramaRevision       viewscontract.PanoramaRecycleRevision
	calls                  int
	page                   viewscontract.ViewRecycleBinPage
	entry                  viewscontract.ViewRecycleBinEntry
	panoramaPage           viewscontract.PanoramaViewRecycleBinPage
	panoramaEntry          viewscontract.PanoramaView
	err                    error
}

func (s *viewRecycleBinHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *viewRecycleBinHTTPStore) capture(actor testworld.Actor, kind, targetID string) {
	s.actor, s.kind, s.targetID = actor, kind, targetID
	s.calls++
}

func (s *viewRecycleBinHTTPStore) ViewRecycleBin(_ context.Context, actor viewscontract.Actor, projectID string,
	query viewscontract.RecordPageQuery,
) (viewscontract.ViewRecycleBinPage, error) {
	s.capture(viewsActorPrincipal(actor), "project", projectID)
	s.query = query
	return s.page, s.err
}

func (s *viewRecycleBinHTTPStore) PanoramaViewRecycleBin(_ context.Context, actor viewscontract.Actor, spaceID string,
	query viewscontract.RecordPageQuery,
) (viewscontract.PanoramaViewRecycleBinPage, error) {
	s.capture(viewsActorPrincipal(actor), "panorama", spaceID)
	s.query = query
	return s.panoramaPage, s.err
}

func (s *viewRecycleBinHTTPStore) RestoreViewFromRecycleBin(_ context.Context, actor viewscontract.Actor, projectID, viewID string,
	revision viewscontract.ProjectViewLifecycleRevision,
) (viewscontract.ViewRecycleBinEntry, error) {
	s.capture(viewsActorPrincipal(actor), "project", projectID)
	s.viewID, s.revision = viewID, revision
	return s.entry, s.err
}

func (s *viewRecycleBinHTTPStore) RestorePanoramaViewFromRecycleBin(_ context.Context, actor viewscontract.Actor, spaceID, viewID string,
	revision viewscontract.PanoramaRecycleRevision,
) (viewscontract.PanoramaView, error) {
	s.capture(viewsActorPrincipal(actor), "panorama", spaceID)
	s.viewID, s.panoramaRevision = viewID, revision
	return s.panoramaEntry, s.err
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
			const tombstoneRevision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			panorama := scope.kind == "panorama"
			body, invalidRevision := `{"revision":"`+tombstoneRevision+`"}`, `{"revision":"invalid"}`
			invalidShapes := []string{
				`{}`, `{"revision":null}`, `{"revision":7}`,
				`{"revision":"` + tombstoneRevision + `","revision":"` + tombstoneRevision + `"}`,
				`{"revision":"` + tombstoneRevision + `","visibility":"shared"}`,
			}
			restore := scope.list + "/saved-view:restore"
			data := &viewRecycleBinHTTPStore{}
			server := testServer(t, data)
			sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list, "", "", http.StatusUnauthorized)
			sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, "", http.StatusUnauthorized)
			sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list, "", oauthTestAccessToken, http.StatusForbidden)
			sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, oauthTestAccessToken, http.StatusForbidden)
			for _, query := range []string{"limit=0", "limit=101", "limit=1&limit=2", "cursor=a&cursor=b", "unknown=true",
				"cursor=" + strings.Repeat("x", 513)} {
				sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list+"?"+query, "", testToken, http.StatusBadRequest)
			}
			for _, invalid := range invalidShapes {
				response := sendPanoramaMetricRequest(t, server, http.MethodPost, restore, invalid, testToken, http.StatusBadRequest)
				if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
					t.Fatalf("invalid restore shape used the wrong code: %s", response.Body)
				}
			}
			response := sendPanoramaMetricRequest(t, server, http.MethodPost, restore, invalidRevision, testToken, http.StatusBadRequest)
			if data.calls != 0 || !strings.Contains(response.Body.String(), `"code":"invalid_revision"`) {
				t.Fatalf("unauthorized or invalid request reached storage: %s", response.Body)
			}

			response = sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list, "", testToken, http.StatusOK)
			if !strings.Contains(response.Body.String(), `"items":[]`) || data.query.Limit != 50 || data.actor.MemberID != "member" ||
				data.kind != scope.kind || data.targetID != scope.targetID {
				t.Fatalf("recycle bin list lost caller, scope, default paging or empty items: %s", response.Body)
			}
			deleted := viewscontract.ViewRecycleBinEntry{ID: "saved-view", Name: "Release", Visibility: "shared", Revision: tombstoneRevision,
				DeletedAt: time.Date(2026, time.November, 28, 9, 30, 0, 0, time.UTC), DeletedByMemberID: "member"}
			tombstone := viewscontract.PanoramaViewRecycleBinEntry{ID: deleted.ID, Name: deleted.Name, Visibility: deleted.Visibility,
				Revision: tombstoneRevision, DeletedAt: deleted.DeletedAt, DeletedByMemberID: deleted.DeletedByMemberID}
			data.page = viewscontract.ViewRecycleBinPage{Items: []viewscontract.ViewRecycleBinEntry{deleted}, NextCursor: "next-page"}
			data.panoramaPage = viewscontract.PanoramaViewRecycleBinPage{Items: []viewscontract.PanoramaViewRecycleBinEntry{tombstone}, NextCursor: "next-page"}
			response = sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list+"?limit=14&cursor=first-page", "", testToken, http.StatusOK)
			if data.query.Limit != 14 || data.query.Cursor != "first-page" {
				t.Fatalf("recycle bin request lost paging: %+v", data.query)
			}
			if panorama {
				var page viewscontract.PanoramaViewRecycleBinPage
				if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Items) != 1 ||
					page.Items[0] != tombstone || page.NextCursor != "next-page" {
					t.Fatalf("panorama recycle bin lost tombstone metadata or continuation: %v %s", err, response.Body)
				}
			} else {
				var page viewscontract.ViewRecycleBinPage
				if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Items) != 1 ||
					page.Items[0] != deleted || page.NextCursor != "next-page" {
					t.Fatalf("project recycle bin lost deletion metadata or continuation: %v %s", err, response.Body)
				}
			}
			data.err = &errs.Error{Status: http.StatusBadRequest, Code: "invalid_cursor"}
			response = sendPanoramaMetricRequest(t, server, http.MethodGet, scope.list+"?cursor=other-scope", "", testToken, http.StatusBadRequest)
			if !strings.Contains(response.Body.String(), `"code":"invalid_cursor"`) {
				t.Fatalf("recycle bin hid invalid scoped cursor: %s", response.Body)
			}

			data.err = nil
			data.entry = deleted
			data.entry.Revision = testViewLifecycleRevision
			data.panoramaEntry = viewscontract.PanoramaView{ID: tombstone.ID, Revision: testPanoramaSettingsToken, CanEdit: true,
				PanoramaViewInput: viewscontract.PanoramaViewInput{Name: tombstone.Name, Visibility: tombstone.Visibility, SpaceID: scope.targetID}}
			response = sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, testToken, http.StatusOK)
			if data.viewID != deleted.ID || data.targetID != scope.targetID || data.kind != scope.kind {
				t.Fatalf("restore request lost its scoped identity: %+v", data)
			}
			if panorama {
				var view viewscontract.PanoramaView
				if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil || view.ID != data.panoramaEntry.ID ||
					view.Name != data.panoramaEntry.Name || view.Revision != data.panoramaEntry.Revision || !view.CanEdit ||
					data.panoramaRevision != tombstone.Revision || strings.Contains(response.Body.String(), `"deletedAt"`) {
					t.Fatalf("panorama restore lost the tombstone precondition or live view: %v %s", err, response.Body)
				}
			} else {
				var entry viewscontract.ViewRecycleBinEntry
				if err := json.Unmarshal(response.Body.Bytes(), &entry); err != nil || entry != data.entry || data.revision != deleted.Revision {
					t.Fatalf("project restore lost prior deletion metadata or revision: %v %s", err, response.Body)
				}
			}
			for _, issue := range []errs.Error{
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
