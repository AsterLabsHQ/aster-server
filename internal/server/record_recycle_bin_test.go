package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type recordRecycleBinHTTPStore struct {
	testStore
	actor               testworld.Actor
	method              string
	projectID, recordID string
	revision            workitemmodel.WorkItemRevision
	query               viewsmodel.RecordPageQuery
	calls               int
	page                workitembiz.RecordRecycleBinPage
	entry               workitembiz.RecordRecycleBinEntry
	err                 error
}

func (s *recordRecycleBinHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *recordRecycleBinHTTPStore) capture(actor testworld.Actor, method, projectID, recordID string, revision workitemmodel.WorkItemRevision) {
	s.actor, s.method = actor, method
	s.projectID, s.recordID, s.revision = projectID, recordID, revision
	s.calls++
}

func (s *recordRecycleBinHTTPStore) DeleteRecord(_ context.Context, actor workitembiz.Actor, projectID, recordID string, revision workitemmodel.WorkItemRevision) error {
	s.capture(workItemActorPrincipal(actor), http.MethodDelete, projectID, recordID, revision)
	return s.err
}

func (s *recordRecycleBinHTTPStore) RecordRecycleBin(_ context.Context, actor workitembiz.Actor, projectID string, query viewsmodel.RecordPageQuery) (workitembiz.RecordRecycleBinPage, error) {
	s.capture(workItemActorPrincipal(actor), http.MethodGet, projectID, "", "")
	s.query = query
	return s.page, s.err
}

func (s *recordRecycleBinHTTPStore) RestoreRecordFromRecycleBin(_ context.Context, actor workitembiz.Actor, projectID, recordID string, revision workitemmodel.WorkItemRevision) (workitembiz.RecordRecycleBinEntry, error) {
	s.capture(workItemActorPrincipal(actor), http.MethodPost, projectID, recordID, revision)
	return s.entry, s.err
}

func TestRecordRecycleBinTransport(t *testing.T) {
	const (
		list    = "/open/v1/projects/delivery/record-recycle-bin"
		restore = list + "/" + httpTestRecordID + ":restore"
		record  = "/open/v1/projects/delivery/records/" + httpTestRecordID
		body    = `{"revision":"7777777777777777777777777777777777777777777777777777777777777777"}`
	)
	data := &recordRecycleBinHTTPStore{}
	server := testServer(t, data)
	for _, request := range []struct{ method, path, body string }{
		{http.MethodDelete, record + "?revision=7777777777777777777777777777777777777777777777777777777777777777", ""},
		{http.MethodGet, list, ""},
		{http.MethodPost, restore, body},
	} {
		sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, "", http.StatusUnauthorized)
		sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, oauthTestAccessToken, http.StatusForbidden)
	}
	for _, query := range []string{"", "?revision=0", "?revision=-1", "?revision=1.5", "?revision=1&revision=2",
		"?revision=9223372036854775808", "?revision=7&force=true"} {
		response := sendPanoramaMetricRequest(t, server, http.MethodDelete, record+query, "", testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_revision"`) {
			t.Fatalf("invalid deletion revision returned the wrong code: %s", response.Body)
		}
	}
	response := sendPanoramaMetricRequest(t, server, http.MethodDelete, record+"?revision=7777777777777777777777777777777777777777777777777777777777777777", body, testToken, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), `"code":"unexpected_request_body"`) {
		t.Fatalf("unexpected deletion body returned the wrong code: %s", response.Body)
	}
	for _, query := range []string{"limit=0", "limit=101", "limit=1&limit=2", "cursor=a&cursor=b", "unknown=true",
		"cursor=" + strings.Repeat("x", 513)} {
		sendPanoramaMetricRequest(t, server, http.MethodGet, list+"?"+query, "", testToken, http.StatusBadRequest)
	}
	for _, invalid := range []string{`{"revision":7.1}`,
		`{"revision":7,"revision":8}`, `{"revision":7,"title":"other"}`} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, restore, invalid, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid restore body returned the wrong code: %s", response.Body)
		}
	}
	response = sendPanoramaMetricRequest(t, server, http.MethodPost, restore, `{"revision":"0"}`, testToken, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), `"code":"invalid_revision"`) || data.calls != 0 {
		t.Fatalf("invalid or unauthorized request reached the store: %s", response.Body)
	}

	response = sendPanoramaMetricRequest(t, server, http.MethodDelete, record+"?revision=6666666666666666666666666666666666666666666666666666666666666666", "", testToken, http.StatusNoContent)
	if response.Body.Len() != 0 || data.method != http.MethodDelete || data.actor.MemberID != "member" ||
		data.projectID != "delivery" || data.recordID != httpTestRecordID || data.revision != "6666666666666666666666666666666666666666666666666666666666666666" {
		t.Fatalf("delete lost caller, scope, revision or empty response: %s", response.Body)
	}
	response = sendPanoramaMetricRequest(t, server, http.MethodGet, list, "", testToken, http.StatusOK)
	if !strings.Contains(response.Body.String(), `"items":[]`) || data.method != http.MethodGet ||
		data.projectID != "delivery" || data.query.Limit != 50 {
		t.Fatalf("recycle bin lost its project, empty array or default page size: %s", response.Body)
	}
	archived := time.Date(2026, time.November, 27, 9, 30, 0, 0, time.UTC)
	deleted := workitembiz.RecordRecycleBinEntry{
		ID: httpTestRecordID, TypeID: "task", Title: "Assigned work", DisplayCode: "DEL-1", Revision: "7777777777777777777777777777777777777777777777777777777777777777",
		DeletedAt: time.Date(2026, time.November, 28, 9, 30, 0, 0, time.UTC), DeletedByMemberID: "member", ArchivedAt: &archived,
	}
	data.page = workitembiz.RecordRecycleBinPage{Items: []workitembiz.RecordRecycleBinEntry{deleted}, NextCursor: "next-page"}
	response = sendPanoramaMetricRequest(t, server, http.MethodGet, list+"?limit=14&cursor=first-page", "", testToken, http.StatusOK)
	var page workitembiz.RecordRecycleBinPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || data.query.Limit != 14 || data.query.Cursor != "first-page" ||
		len(page.Items) != 1 || !reflect.DeepEqual(page.Items[0], deleted) || page.NextCursor != "next-page" {
		t.Fatalf("recycle bin lost paging or deletion metadata: %v %s", err, response.Body)
	}
	data.entry = deleted
	data.entry.Revision = "8888888888888888888888888888888888888888888888888888888888888888"
	response = sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, testToken, http.StatusOK)
	var entry workitembiz.RecordRecycleBinEntry
	if err := json.Unmarshal(response.Body.Bytes(), &entry); err != nil || !reflect.DeepEqual(entry, data.entry) || data.method != http.MethodPost ||
		data.projectID != "delivery" || data.recordID != deleted.ID || data.revision != deleted.Revision {
		t.Fatalf("restore lost path, revision or prior deletion metadata: %v %s", err, response.Body)
	}

	for _, failure := range []struct {
		method, path, body, code string
		status                   int
	}{
		{http.MethodDelete, record + "?revision=6666666666666666666666666666666666666666666666666666666666666666", "", "project_admin_required", http.StatusForbidden},
		{http.MethodGet, list, "", "project_admin_required", http.StatusForbidden},
		{http.MethodPost, restore, body, "project_admin_required", http.StatusForbidden},
		{http.MethodDelete, record + "?revision=6666666666666666666666666666666666666666666666666666666666666666", "", "record_delete_blocked", http.StatusConflict},
		{http.MethodDelete, record + "?revision=5555555555555555555555555555555555555555555555555555555555555555", "", "stale_revision", http.StatusConflict},
		{http.MethodGet, list + "?cursor=foreign", "", "invalid_cursor", http.StatusBadRequest},
		{http.MethodPost, restore, body, "record_not_found", http.StatusNotFound},
		{http.MethodPost, restore, body, "record_restore_blocked", http.StatusConflict},
		{http.MethodPost, restore, body, "stale_revision", http.StatusConflict},
	} {
		data.err = &errs.Error{Status: failure.status, Code: failure.code}
		response := sendPanoramaMetricRequest(t, server, failure.method, failure.path, failure.body, testToken, failure.status)
		if !strings.Contains(response.Body.String(), `"code":"`+failure.code+`"`) {
			t.Fatalf("recycle bin hid a domain error: %s", response.Body)
		}
	}
}
