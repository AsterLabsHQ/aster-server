package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	yaml "gopkg.in/yaml.v3"

	contract "github.com/AsterLabsHQ/aster-server/api"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
)

// Every kind of the inbox needs a shape in the response contract, or strict
// clients reject the whole page.
func TestMemberNotificationKindsHaveContractShapes(t *testing.T) {
	var document struct {
		Components struct {
			Schemas map[string]struct {
				OneOf []struct {
					Ref string `yaml:"$ref"`
				} `yaml:"oneOf"`
				Discriminator struct {
					Mapping map[string]string `yaml:"mapping"`
				} `yaml:"discriminator"`
				Properties map[string]yaml.Node `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &document); err != nil {
		t.Fatal(err)
	}
	schema := document.Components.Schemas["MemberNotification"]
	kinds := notificationmodel.MemberNotificationKinds()
	if len(schema.Discriminator.Mapping) != len(kinds) {
		t.Errorf("contract maps %d kinds, the inbox has %d", len(schema.Discriminator.Mapping), len(kinds))
	}
	for _, kind := range kinds {
		ref := schema.Discriminator.Mapping[kind]
		listed := slices.ContainsFunc(schema.OneOf, func(variant struct {
			Ref string `yaml:"$ref"`
		}) bool {
			return variant.Ref == ref
		})
		var property struct {
			Const string   `yaml:"const"`
			Enum  []string `yaml:"enum"`
		}
		if node, found := document.Components.Schemas[strings.TrimPrefix(ref, "#/components/schemas/")].Properties["kind"]; found {
			if err := node.Decode(&property); err != nil {
				t.Fatal(err)
			}
		}
		if ref == "" || !listed || property.Const != kind && !slices.Contains(property.Enum, kind) {
			t.Errorf("kind %s has no shape in the response contract", kind)
		}
	}
}

type memberNotificationHTTPStore struct {
	applicationHTTPTestStore
	notificationbiz.Repo
	actor           authz.Subject
	query           notificationbiz.MemberNotificationQuery
	notificationID  string
	mergeCount      int
	snapshots       []notificationbiz.MemberNotificationReadSnapshot
	page            notificationbiz.MemberNotificationPage
	notification    notificationbiz.MemberNotification
	marked          int64
	unreadCount     int64
	countProjectID  string
	countKind       string
	bulkProjectID   string
	err             error
	listCalls       int
	countCalls      int
	singleMarkCalls int
	bulkMarkCalls   int
}

func (s *memberNotificationHTTPStore) MemberNotifications(_ context.Context, actor authz.Subject,
	query notificationbiz.MemberNotificationQuery,
) (notificationbiz.MemberNotificationPage, error) {
	s.actor, s.query = actor, query
	s.listCalls++
	return s.page, s.err
}

func (s *memberNotificationHTTPStore) MarkMemberNotificationRead(_ context.Context, actor authz.Subject,
	notificationID string, mergeCount int,
) (notificationbiz.MemberNotification, error) {
	s.actor, s.notificationID, s.mergeCount = actor, notificationID, mergeCount
	s.singleMarkCalls++
	return s.notification, s.err
}

func (s *memberNotificationHTTPStore) MarkMemberNotificationsRead(_ context.Context, actor authz.Subject, projectID string,
	snapshots []notificationbiz.MemberNotificationReadSnapshot,
) (int64, error) {
	s.actor, s.bulkProjectID, s.snapshots = actor, projectID, snapshots
	s.bulkMarkCalls++
	return s.marked, s.err
}

func (s *memberNotificationHTTPStore) CountUnreadMemberNotifications(_ context.Context, actor authz.Subject, projectID, kind string) (int64, error) {
	s.actor, s.countProjectID, s.countKind = actor, projectID, kind
	s.countCalls++
	return s.unreadCount, s.err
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
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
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
		assertError(request(http.MethodPost, path, testToken, nil), http.StatusUnsupportedMediaType, "unsupported_media_type")
		assertError(request(http.MethodPost, path, testToken, strings.NewReader(`{"unknown":1}`)), http.StatusBadRequest, "invalid_json")
		assertError(request(http.MethodPost, path, testToken, io.NopCloser(strings.NewReader(" "))), http.StatusBadRequest, "invalid_json")
	}
	assertError(request(http.MethodPost, markOne, testToken, strings.NewReader(`{"mergeCount":1,"mergeCount":2}`)),
		http.StatusBadRequest, "invalid_json")
	assertError(request(http.MethodPost, markAll, testToken, strings.NewReader(`{"items":[{"id":"notice-a","mergeCount":1,"unknown":2}]}`)),
		http.StatusBadRequest, "invalid_json")
	assertError(request(http.MethodPost, list+"/notice!:read", testToken, nil), http.StatusBadRequest, "invalid_path")
	if data.listCalls != 0 || data.singleMarkCalls != 0 || data.bulkMarkCalls != 0 {
		t.Fatalf("invalid or unauthorized requests reached the Store: %+v", data)
	}

	res := request(http.MethodGet, list, testToken, nil)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[],"unreadCount":0}` ||
		data.query.Limit != 50 || data.query.UnreadOnly || data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" ||
		res.Header().Get("X-Request-ID") == "" {
		t.Fatalf("default inbox request lost current member or pagination scope: %+v %d %s", data.query, res.Code, res.Body)
	}
	res = request(http.MethodGet, list+"?unreadOnly=false", testToken, nil)
	if res.Code != http.StatusOK || data.query.UnreadOnly {
		t.Fatalf("explicit false changed inbox filtering: %+v %d %s", data.query, res.Code, res.Body)
	}
	created := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	notice := notificationbiz.MemberNotification{ID: "notice-a", Kind: "space_access_review", SpaceID: "space-a",
		RequestID: "request-a", Status: "pending", Actionable: true, CreatedAt: created, LatestAt: created, MergeCount: 1}
	data.page = notificationbiz.MemberNotificationPage{Items: []notificationbiz.MemberNotification{notice}, NextCursor: "next-a", UnreadCount: 12}
	res = request(http.MethodGet, list+"?unreadOnly=true&limit=100&cursor=previous", testToken, nil)
	var page notificationbiz.MemberNotificationPage
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || !data.query.UnreadOnly || data.query.Limit != 100 || data.query.Cursor != "previous" ||
		page.UnreadCount != 12 || page.NextCursor != "next-a" || len(page.Items) != 1 || page.Items[0] != notice ||
		strings.Contains(res.Body.String(), `"readAt"`) {
		t.Fatalf("inbox lost projected fields, unread count or filters: %+v %d %s", data.query, res.Code, res.Body)
	}
	data.err = &errs.Error{Status: http.StatusBadRequest, Code: "invalid_cursor"}
	assertError(request(http.MethodGet, list+"?cursor=invalid-scope", testToken, nil), http.StatusBadRequest, "invalid_cursor")
	data.err = nil

	readAt := created.Add(time.Minute)
	notice.ReadAt = &readAt
	data.notification = notice
	for range 2 {
		res = request(http.MethodPost, markOne, testToken, strings.NewReader(`{"mergeCount":1}`))
		var marked notificationbiz.MemberNotification
		if err := json.Unmarshal(res.Body.Bytes(), &marked); err != nil {
			t.Fatal(err)
		}
		if res.Code != http.StatusOK || marked.ID != notice.ID || data.notificationID != notice.ID || data.mergeCount != 1 ||
			marked.ReadAt == nil || !marked.ReadAt.Equal(readAt) || data.bulkMarkCalls != 0 {
			t.Fatalf("single mark lost ID or read time: %d %s", res.Code, res.Body)
		}
	}
	data.err = &errs.Error{Status: http.StatusNotFound, Code: "member_notification_not_found"}
	assertError(request(http.MethodPost, markOne, testToken, strings.NewReader(`{"mergeCount":1}`)), http.StatusNotFound, "member_notification_not_found")
	data.err = nil
	data.marked = 1
	const snapshotBody = `{"items":[{"id":"notice-a","mergeCount":1}]}`
	res = request(http.MethodPost, markAll, testToken, strings.NewReader(snapshotBody))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"markedCount":1}` ||
		data.bulkMarkCalls != 1 || data.singleMarkCalls != 3 || data.bulkProjectID != "" ||
		!slices.Equal(data.snapshots, []notificationbiz.MemberNotificationReadSnapshot{{ID: "notice-a", MergeCount: 1}}) {
		t.Fatalf("bulk mark returned wrong count or used the wrong operation: %d %s", res.Code, res.Body)
	}
	data.marked = 0
	res = request(http.MethodPost, markAll, testToken, strings.NewReader(snapshotBody))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"markedCount":0}` || data.bulkMarkCalls != 2 {
		t.Fatalf("replayed snapshot did not preserve zero marked count: %d %s", res.Code, res.Body)
	}

	reminder := notificationbiz.MemberNotification{ID: "notice-b", Kind: "automation_work_item", ProjectID: "project-a",
		RecordID: "record-a", Content: &notificationbiz.NotificationContent{Title: "请检查 <反馈>"}, CreatedAt: created,
		LatestAt: created.Add(7 * time.Minute), MergeCount: 3}
	data.page = notificationbiz.MemberNotificationPage{Items: []notificationbiz.MemberNotification{reminder}, UnreadCount: 1}
	res = request(http.MethodGet, list, testToken, nil)
	var payload struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || len(payload.Items) != 1 || len(payload.Items[0]) != 9 ||
		string(payload.Items[0]["kind"]) != `"automation_work_item"` || string(payload.Items[0]["projectId"]) != `"project-a"` ||
		string(payload.Items[0]["recordId"]) != `"record-a"` || string(payload.Items[0]["actionable"]) != "false" ||
		string(payload.Items[0]["mergeCount"]) != "3" || string(payload.Items[0]["latestAt"]) != `"`+reminder.LatestAt.Format(time.RFC3339)+`"` {
		t.Fatalf("automated inbox variant lost definition or exposed other notification metadata: %d %s", res.Code, res.Body)
	}
	var content notificationbiz.NotificationContent
	if err := json.Unmarshal(payload.Items[0]["content"], &content); err != nil || content.Title != reminder.Content.Title {
		t.Fatalf("reminder content was not preserved: %d %s", res.Code, res.Body)
	}
	data.notification = reminder
	res = request(http.MethodPost, list+"/notice-b:read", testToken, strings.NewReader(`{"mergeCount":2}`))
	var staleReminder notificationbiz.MemberNotification
	if err := json.Unmarshal(res.Body.Bytes(), &staleReminder); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || data.mergeCount != 2 || staleReminder.MergeCount != 3 || staleReminder.ReadAt != nil {
		t.Fatalf("stale mark did not return the current unread notification: %d %s", res.Code, res.Body)
	}
	reminder.ReadAt = &readAt
	data.notification = reminder
	res = request(http.MethodPost, list+"/notice-b:read", testToken, strings.NewReader(`{"mergeCount":3}`))
	var readReminder notificationbiz.MemberNotification
	if err := json.Unmarshal(res.Body.Bytes(), &readReminder); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || data.notificationID != "notice-b" || data.mergeCount != 3 || readReminder.Kind != reminder.Kind ||
		readReminder.Content == nil || readReminder.Content.Title != reminder.Content.Title || readReminder.ReadAt == nil || !readReminder.ReadAt.Equal(readAt) {
		t.Fatalf("marking a reminder read lost its variant or read time: %d %s", res.Code, res.Body)
	}

	deletion := notificationbiz.MemberNotification{ID: "notice-c", Kind: "followed_work_item", EventType: "work_item.deleted",
		ProjectID: "project-a", Content: &notificationbiz.NotificationContent{Title: "关注的工作项已移入回收站"}, CreatedAt: created,
		LatestAt: created, MergeCount: 1}
	data.page = notificationbiz.MemberNotificationPage{Items: []notificationbiz.MemberNotification{deletion}, UnreadCount: 1}
	res = request(http.MethodGet, list, testToken, nil)
	var followed notificationbiz.MemberNotificationPage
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

func TestMemberNotificationFiltersAndCount(t *testing.T) {
	const list = "/open/v1/me/notifications"
	const count = list + "/unread-count"
	const markAll = list + ":mark-all-read"
	data := &memberNotificationHTTPStore{unreadCount: 7, marked: 2}
	server := testServer(t, data)
	sendPanoramaMetricRequest(t, server, http.MethodGet, count, "", "", http.StatusUnauthorized)
	sendPanoramaMetricRequest(t, server, http.MethodGet, count, "", oauthTestAccessToken, http.StatusForbidden)
	for _, invalid := range []struct{ method, path string }{
		{http.MethodGet, count + "?limit=2"}, {http.MethodGet, count + "?unreadOnly=true"},
		{http.MethodGet, count + "?projectId="}, {http.MethodGet, count + "?projectId=a&projectId=b"},
		{http.MethodGet, count + "?kind=a"}, {http.MethodGet, count + "?kind="},
		{http.MethodGet, list + "?kind=automation_work_item&kind=comment_mention"},
		{http.MethodGet, list + "?projectId=with%20space"},
		{http.MethodPost, markAll + "?kind=comment_mention"}, {http.MethodPost, markAll + "?projectId="},
		{http.MethodPost, list + "/notice-a:read?projectId=delivery"},
	} {
		response := sendPanoramaMetricRequest(t, server, invalid.method, invalid.path, "", testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_query"`) {
			t.Fatalf("%s %s returned the wrong error: %s", invalid.method, invalid.path, response.Body)
		}
	}
	if data.listCalls != 0 || data.bulkMarkCalls != 0 || data.singleMarkCalls != 0 || data.countCalls != 0 {
		t.Fatalf("invalid or unauthorized filter requests reached Store: %+v", data)
	}
	unread := sendPanoramaMetricRequest(t, server, http.MethodGet, count, "", testToken, http.StatusOK)
	if strings.TrimSpace(unread.Body.String()) != `{"unreadCount":7}` ||
		data.countProjectID != "" || data.countKind != "" || data.listCalls != 0 || data.countCalls != 1 {
		t.Fatalf("default unread count did not use its dedicated Store method: %s %+v", unread.Body, data)
	}
	unread = sendPanoramaMetricRequest(t, server, http.MethodGet, count+"?projectId=delivery&kind=comment_mention", "", testToken, http.StatusOK)
	if strings.TrimSpace(unread.Body.String()) != `{"unreadCount":7}` ||
		data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" ||
		data.countProjectID != "delivery" || data.countKind != "comment_mention" || data.countCalls != 2 {
		t.Fatalf("unread count lost its member or filters: %s %+v", unread.Body, data)
	}
	sendPanoramaMetricRequest(t, server, http.MethodGet, list+"?projectId=delivery&kind=followed_work_item&limit=3&cursor=next", "", testToken, http.StatusOK)
	if data.query.ProjectID != "delivery" || data.query.Kind != "followed_work_item" ||
		data.query.Limit != 3 || data.query.Cursor != "next" {
		t.Fatalf("list lost its project, kind, or paging selector: %+v", data.query)
	}
	marked := sendPanoramaMetricRequest(t, server, http.MethodPost, markAll+"?projectId=delivery",
		`{"items":[{"id":"notice-a","mergeCount":1},{"id":"notice-b","mergeCount":3}]}`, testToken, http.StatusOK)
	if strings.TrimSpace(marked.Body.String()) != `{"markedCount":2}` || data.bulkProjectID != "delivery" || data.bulkMarkCalls != 1 {
		t.Fatalf("project mark-all lost its scope or count: %s %+v", marked.Body, data)
	}
}

func TestMemberNotificationActionsTransport(t *testing.T) {
	const list = "/open/v1/me/notifications"
	now := time.Date(2026, time.December, 3, 8, 0, 0, 0, time.UTC)
	actor := notification.MemberNotificationActor{Kind: "member", ID: "author", Name: "发起人"}
	rule := notification.MemberNotificationRule{ID: "reminder", Name: "交付提醒", Revision: 5}
	actions := []notification.NotificationAction{
		{Action: "confirm", NodeID: "review", Attempt: 2, Revision: "8888888888888888888888888888888888888888888888888888888888888888", Token: "signed-confirm", ExpiresAt: now.Add(5 * time.Minute)},
		{Action: "return", NodeID: "review", Attempt: 2, Revision: "8888888888888888888888888888888888888888888888888888888888888888", TargetNodeID: "draft", Token: "signed-return", ExpiresAt: now.Add(5 * time.Minute)},
	}
	item := notificationbiz.MemberNotification{
		ID: "notice", Kind: "automation_work_item", ProjectID: "delivery", RecordID: httpTestRecordID,
		Actionable: true, CreatedAt: now, LatestAt: now, MergeCount: 1, TriggerActor: &actor, SourceRule: &rule,
		Content: &notificationbiz.NotificationContent{Title: "审阅",
			Link:    &notification.NotificationLink{ProjectID: "delivery", WorkItemID: httpTestRecordID, NodeID: "review", NodeAttempt: 2},
			Actions: actions},
	}
	data := &memberNotificationHTTPStore{page: notificationbiz.MemberNotificationPage{Items: []notificationbiz.MemberNotification{item}}}
	response := sendPanoramaMetricRequest(t, testServer(t, data), http.MethodGet, list, "", testToken, http.StatusOK)
	var page notificationbiz.MemberNotificationPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("invalid inbox page: %v %s", err, response.Body)
	}
	got := page.Items[0]
	if !got.Actionable || got.Content == nil || got.Content.Link == nil || *got.Content.Link != *item.Content.Link ||
		!slices.Equal(got.Content.Actions, actions) || got.TriggerActor == nil || *got.TriggerActor != actor ||
		got.SourceRule == nil || *got.SourceRule != rule {
		t.Fatalf("inbox lost action, origin, or rule metadata: %s", response.Body)
	}
}
