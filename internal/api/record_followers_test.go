package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	workitemapi "ones.local/backend/internal/api/workitem"
	"ones.local/backend/internal/authz"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/store"
)

const (
	recordFollowersPath = "/open/v1/projects/delivery/records/" + httpTestRecordID + "/followers"
	followedRecordsPath = "/open/v1/me/followed-work-items"
)

type recordFollowerHTTPStore struct {
	testStore
	workitemapi.Service
	actor                         domainworkitem.Actor
	projectID, recordID, memberID string
	following                     bool
	query                         domainworkitem.RecordPageQuery
	calls                         int
	followerPage                  domainworkitem.RecordFollowerPage
	followedPage                  domainworkitem.FollowedRecordPage
	writeError                    error
}

func (s *recordFollowerHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *recordFollowerHTTPStore) RecordFollowers(_ context.Context, actor domainworkitem.Actor, projectID, recordID string,
	query domainworkitem.RecordPageQuery,
) (domainworkitem.RecordFollowerPage, error) {
	s.actor, s.projectID, s.recordID, s.query = actor, projectID, recordID, query
	s.calls++
	return s.followerPage, nil
}

func (s *recordFollowerHTTPStore) SetRecordFollower(_ context.Context, actor domainworkitem.Actor, projectID, recordID, memberID string,
	following bool,
) error {
	s.actor, s.projectID, s.recordID, s.memberID, s.following = actor, projectID, recordID, memberID, following
	s.calls++
	return s.writeError
}

func (s *recordFollowerHTTPStore) FollowedRecords(_ context.Context, actor domainworkitem.Actor,
	query domainworkitem.FollowedRecordQuery,
) (domainworkitem.FollowedRecordPage, error) {
	s.actor, s.projectID, s.query = actor, query.ProjectID, query.RecordPageQuery
	s.calls++
	return s.followedPage, nil
}

func TestRecordFollowerRoutes(t *testing.T) {
	data := &recordFollowerHTTPStore{}
	server := testServer(t, data)
	for _, endpoint := range []struct{ method, path string }{
		{http.MethodGet, recordFollowersPath}, {http.MethodGet, followedRecordsPath},
		{http.MethodPut, recordFollowersPath + "/me"}, {http.MethodDelete, recordFollowersPath + "/me"},
	} {
		sendPanoramaMetricRequest(t, server, endpoint.method, endpoint.path, "", "", http.StatusUnauthorized)
		sendPanoramaMetricRequest(t, server, endpoint.method, endpoint.path, "", oauthTestAccessToken, http.StatusForbidden)
	}
	if data.calls != 0 {
		t.Fatalf("unauthorized request reached Store: %d calls", data.calls)
	}
	empty := sendPanoramaMetricRequest(t, server, http.MethodGet, followedRecordsPath, "", testToken, http.StatusOK)
	if !strings.Contains(empty.Body.String(), `"items":[]`) || data.query.Limit != 50 || data.projectID != "" {
		t.Fatalf("missing empty page or default query: %s %+v", empty.Body, data.query)
	}
	now := time.Date(2026, time.December, 2, 8, 0, 0, 0, time.UTC)
	follower := domainworkitem.RecordFollower{MemberID: "peer", Name: "同事", FollowedAt: now}
	data.followerPage = domainworkitem.RecordFollowerPage{Items: []domainworkitem.RecordFollower{follower}, NextCursor: "next"}
	list := sendPanoramaMetricRequest(t, server, http.MethodGet, recordFollowersPath+"?limit=5&cursor=previous", "", testToken, http.StatusOK)
	var page domainworkitem.RecordFollowerPage
	if err := json.Unmarshal(list.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0] != follower || page.NextCursor != "next" ||
		data.projectID != "delivery" || data.recordID != httpTestRecordID || data.query.Limit != 5 || data.query.Cursor != "previous" {
		t.Fatalf("follower list lost its scope or contents: %v %s", err, list.Body)
	}
	item := domainworkitem.FollowedRecord{ProjectID: "delivery", ProjectName: "交付", RecordID: httpTestRecordID, Title: "需求", TypeID: "task", TypeName: "任务",
		Status: "todo", FollowedAt: now}
	data.followedPage = domainworkitem.FollowedRecordPage{Items: []domainworkitem.FollowedRecord{item}, NextCursor: "more"}
	list = sendPanoramaMetricRequest(t, server, http.MethodGet, followedRecordsPath+"?projectId=delivery&limit=3&cursor=opaque", "", testToken, http.StatusOK)
	var followed domainworkitem.FollowedRecordPage
	if err := json.Unmarshal(list.Body.Bytes(), &followed); err != nil || len(followed.Items) != 1 || followed.Items[0] != item ||
		followed.NextCursor != "more" || data.projectID != "delivery" || data.query.Limit != 3 || data.query.Cursor != "opaque" {
		t.Fatalf("followed work item list lost its filter or contents: %v %s", err, list.Body)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPut, recordFollowersPath+"/me", "", testToken, http.StatusNoContent)
	if !data.following || data.projectID != "delivery" || data.recordID != httpTestRecordID || data.memberID != "member" ||
		data.actor.MemberID() != "member" || data.actor.TenantID() != "tenant" {
		t.Fatalf("self follow lost its member scope: %+v", data)
	}
	sendPanoramaMetricRequest(t, server, http.MethodDelete, recordFollowersPath+"/peer", "", testToken, http.StatusNoContent)
	if data.following || data.memberID != "peer" {
		t.Fatalf("delegated unfollow lost its target: %+v", data)
	}
	data.writeError = &store.Error{Status: http.StatusForbidden, Code: "project_admin_required", Message: "需要项目管理员权限"}
	response := sendPanoramaMetricRequest(t, server, http.MethodPut, recordFollowersPath+"/peer", "", testToken, http.StatusForbidden)
	if !strings.Contains(response.Body.String(), `"project_admin_required"`) {
		t.Fatalf("delegation denial did not propagate: %s", response.Body)
	}
}

func TestRecordFollowerRejectsMalformedRequests(t *testing.T) {
	data := &recordFollowerHTTPStore{}
	server := testServer(t, data)
	for _, request := range []struct{ method, path, body, code string }{
		{http.MethodGet, recordFollowersPath + "?projectId=delivery", "", "invalid_query"},
		{http.MethodGet, recordFollowersPath + "?limit=101", "", "invalid_limit"},
		{http.MethodGet, recordFollowersPath + "?cursor=", "", "invalid_cursor"},
		{http.MethodGet, recordFollowersPath + "?cursor=x&cursor=y", "", "invalid_query"},
		{http.MethodGet, followedRecordsPath + "?projectId=delivery&projectId=elsewhere", "", "invalid_query"},
		{http.MethodGet, followedRecordsPath + "?projectId=", "", "invalid_identifier"},
		{http.MethodGet, followedRecordsPath + "?actorId=peer", "", "invalid_query"},
		{http.MethodGet, followedRecordsPath + "?cursor=%ZZ", "", "invalid_query"},
		{http.MethodPut, recordFollowersPath + "/me", "{}", "unexpected_request_body"},
		{http.MethodDelete, recordFollowersPath + "/me?memberId=peer", "", "invalid_query"},
		{http.MethodPut, recordFollowersPath + "/invalid%20id", "", "invalid_path"},
		{http.MethodGet, strings.ReplaceAll(recordFollowersPath, httpTestRecordID, "not-a-uuid"), "", "invalid_path"},
	} {
		response := sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"`+request.code+`"`) {
			t.Fatalf("expected %s for %s %s: %s", request.code, request.method, request.path, response.Body)
		}
	}
	if data.calls != 0 {
		t.Fatalf("malformed requests reached Store: %d calls", data.calls)
	}
}
