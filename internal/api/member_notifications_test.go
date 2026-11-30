package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

type memberNotificationHTTPStore struct {
	applicationHTTPTestStore
	actor           store.Principal
	query           store.MemberNotificationQuery
	notificationID  string
	page            store.MemberNotificationPage
	notification    store.MemberNotification
	marked          int64
	err             error
	listCalls       int
	singleMarkCalls int
	bulkMarkCalls   int
}

func (s *memberNotificationHTTPStore) MemberNotifications(_ context.Context, actor store.Principal,
	query store.MemberNotificationQuery,
) (store.MemberNotificationPage, error) {
	s.actor, s.query = actor, query
	s.listCalls++
	return s.page, s.err
}

func (s *memberNotificationHTTPStore) MarkMemberNotificationRead(_ context.Context, actor store.Principal,
	notificationID string,
) (store.MemberNotification, error) {
	s.actor, s.notificationID = actor, notificationID
	s.singleMarkCalls++
	return s.notification, s.err
}

func (s *memberNotificationHTTPStore) MarkAllMemberNotificationsRead(_ context.Context, actor store.Principal) (int64, error) {
	s.actor = actor
	s.bulkMarkCalls++
	return s.marked, s.err
}

func TestMemberNotificationTransport(t *testing.T) {
	const list = "/open/v1/me/notifications"
	const markOne = list + "/notice-a:read"
	const markAll = list + ":mark-all-read"
	data := &memberNotificationHTTPStore{}
	server := testServer(t, data)
	request := func(method, path, token string, body io.Reader) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, body)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s omitted no-store: %d %s", method, path, res.Code, res.Body)
		}
		return res
	}
	assertError := func(res *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if res.Code != status || !strings.Contains(res.Body.String(), `"`+code+`"`) {
			t.Fatalf("want %d %s, got %d %s", status, code, res.Code, res.Body)
		}
	}
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, list}, {http.MethodPost, markOne}, {http.MethodPost, markAll},
	} {
		assertError(request(route.method, route.path, "", nil), http.StatusUnauthorized, "unauthenticated")
		assertError(request(route.method, route.path, oauthTestAccessToken, nil), http.StatusForbidden, "application_operation_forbidden")
	}
	for _, bad := range []struct{ query, code string }{
		{"unreadOnly=FALSE", "invalid_query"}, {"unreadOnly=1", "invalid_query"},
		{"unreadOnly=", "invalid_query"}, {"unreadOnly=false&unreadOnly=true", "invalid_query"},
		{"cursor=a&cursor=b", "invalid_query"}, {"limit=1&limit=2", "invalid_query"},
		{"tenantId=other", "invalid_query"}, {"cursor=%ZZ", "invalid_query"},
		{"limit=0", "invalid_limit"}, {"limit=101", "invalid_limit"}, {"cursor=", "invalid_cursor"},
		{"cursor=" + strings.Repeat("c", 513), "invalid_query"},
	} {
		assertError(request(http.MethodGet, list+"?"+bad.query, testToken, nil), http.StatusBadRequest, bad.code)
	}
	for _, path := range []string{markOne, markAll} {
		assertError(request(http.MethodPost, path+"?unreadOnly=true", testToken, nil), http.StatusBadRequest, "invalid_query")
		assertError(request(http.MethodPost, path, testToken, strings.NewReader("{}")), http.StatusBadRequest, "unexpected_request_body")
		assertError(request(http.MethodPost, path, testToken, io.NopCloser(strings.NewReader(" "))), http.StatusBadRequest, "unexpected_request_body")
	}
	assertError(request(http.MethodPost, list+"/notice!:read", testToken, nil), http.StatusBadRequest, "invalid_path")
	if data.listCalls != 0 || data.singleMarkCalls != 0 || data.bulkMarkCalls != 0 {
		t.Fatalf("invalid or unauthorized requests reached the Store: %+v", data)
	}

	res := request(http.MethodGet, list, testToken, nil)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[],"unreadCount":0}` ||
		data.query.Limit != 50 || data.query.UnreadOnly || data.actor.TenantID != "tenant" || data.actor.MemberID != "member" ||
		data.actor.RequestID == "" {
		t.Fatalf("default inbox request lost current member or pagination scope: %+v %d %s", data.query, res.Code, res.Body)
	}
	res = request(http.MethodGet, list+"?unreadOnly=false", testToken, nil)
	if res.Code != http.StatusOK || data.query.UnreadOnly {
		t.Fatalf("explicit false changed inbox filtering: %+v %d %s", data.query, res.Code, res.Body)
	}
	created := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	notice := store.MemberNotification{ID: "notice-a", Kind: "space_access_review", SpaceID: "space-a",
		RequestID: "request-a", Status: "pending", Actionable: true, CreatedAt: created}
	data.page = store.MemberNotificationPage{Items: []store.MemberNotification{notice}, NextCursor: "next-a", UnreadCount: 12}
	res = request(http.MethodGet, list+"?unreadOnly=true&limit=100&cursor=previous", testToken, nil)
	var page store.MemberNotificationPage
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || !data.query.UnreadOnly || data.query.Limit != 100 || data.query.Cursor != "previous" ||
		page.UnreadCount != 12 || page.NextCursor != "next-a" || len(page.Items) != 1 || page.Items[0] != notice ||
		strings.Contains(res.Body.String(), `"readAt"`) {
		t.Fatalf("inbox lost projected fields, unread count or filters: %+v %d %s", data.query, res.Code, res.Body)
	}
	data.err = &store.Error{Status: http.StatusBadRequest, Code: "invalid_cursor"}
	assertError(request(http.MethodGet, list+"?cursor=invalid-scope", testToken, nil), http.StatusBadRequest, "invalid_cursor")
	data.err = nil

	readAt := created.Add(time.Minute)
	notice.ReadAt = &readAt
	data.notification = notice
	for range 2 {
		res = request(http.MethodPost, markOne, testToken, nil)
		var marked store.MemberNotification
		if err := json.Unmarshal(res.Body.Bytes(), &marked); err != nil {
			t.Fatal(err)
		}
		if res.Code != http.StatusOK || marked.ID != notice.ID || data.notificationID != notice.ID ||
			marked.ReadAt == nil || !marked.ReadAt.Equal(readAt) || data.bulkMarkCalls != 0 {
			t.Fatalf("single mark lost ID or read time: %d %s", res.Code, res.Body)
		}
	}
	data.err = &store.Error{Status: http.StatusNotFound, Code: "member_notification_not_found"}
	assertError(request(http.MethodPost, markOne, testToken, nil), http.StatusNotFound, "member_notification_not_found")
	data.err = nil
	data.marked = 9
	res = request(http.MethodPost, markAll, testToken, nil)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"markedCount":9}` ||
		data.bulkMarkCalls != 1 || data.singleMarkCalls != 3 {
		t.Fatalf("bulk mark returned wrong count or used the wrong operation: %d %s", res.Code, res.Body)
	}
	data.marked = 0
	res = request(http.MethodPost, markAll, testToken, io.NopCloser(strings.NewReader("")))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"markedCount":0}` || data.bulkMarkCalls != 2 {
		t.Fatalf("empty streamed command did not preserve zero marked count: %d %s", res.Code, res.Body)
	}

	reminder := store.MemberNotification{ID: "notice-b", Kind: "automation_work_item", ProjectID: "project-a",
		RecordID: "record-a", Content: &store.NotificationContent{Title: "请检查 <反馈>"}, CreatedAt: created}
	data.page = store.MemberNotificationPage{Items: []store.MemberNotification{reminder}, UnreadCount: 1}
	res = request(http.MethodGet, list, testToken, nil)
	var payload struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || len(payload.Items) != 1 || len(payload.Items[0]) != 7 ||
		string(payload.Items[0]["kind"]) != `"automation_work_item"` || string(payload.Items[0]["projectId"]) != `"project-a"` ||
		string(payload.Items[0]["recordId"]) != `"record-a"` || string(payload.Items[0]["actionable"]) != "false" {
		t.Fatalf("automated inbox variant lost definition or exposed other notification metadata: %d %s", res.Code, res.Body)
	}
	var content store.NotificationContent
	if err := json.Unmarshal(payload.Items[0]["content"], &content); err != nil || content.Title != reminder.Content.Title {
		t.Fatalf("reminder content was not preserved: %d %s", res.Code, res.Body)
	}
	reminder.ReadAt = &readAt
	data.notification = reminder
	res = request(http.MethodPost, list+"/notice-b:read", testToken, nil)
	var readReminder store.MemberNotification
	if err := json.Unmarshal(res.Body.Bytes(), &readReminder); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || data.notificationID != "notice-b" || readReminder.Kind != reminder.Kind ||
		readReminder.Content == nil || readReminder.Content.Title != reminder.Content.Title || readReminder.ReadAt == nil || !readReminder.ReadAt.Equal(readAt) {
		t.Fatalf("marking a reminder read lost its variant or read time: %d %s", res.Code, res.Body)
	}

	deletion := store.MemberNotification{ID: "notice-c", Kind: "followed_work_item", EventType: "work_item.deleted",
		ProjectID: "project-a", Content: &store.NotificationContent{Title: "关注的工作项已移入回收站"}, CreatedAt: created}
	data.page = store.MemberNotificationPage{Items: []store.MemberNotification{deletion}, UnreadCount: 1}
	res = request(http.MethodGet, list, testToken, nil)
	var followed store.MemberNotificationPage
	if err := json.Unmarshal(res.Body.Bytes(), &followed); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || len(followed.Items) != 1 ||
		followed.Items[0].Kind != deletion.Kind || followed.Items[0].EventType != deletion.EventType ||
		followed.Items[0].Content == nil || followed.Items[0].Content.Title != deletion.Content.Title ||
		strings.Contains(res.Body.String(), `"recordId"`) || strings.Contains(res.Body.String(), `"link"`) {
		t.Fatalf("redacted follower notification lost its kind or returned a work item target: %d %s", res.Code, res.Body)
	}
}
