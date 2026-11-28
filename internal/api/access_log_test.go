package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

type accessLogHTTPStore struct{ applicationHTTPTestStore }

func (data *accessLogHTTPStore) Record(ctx context.Context, actor store.Principal, projectID, recordID string) (store.Record, error) {
	data.actor = actor
	if recordID == httpTestBrokenRecordID {
		return store.Record{}, errors.New("hidden-driver-message")
	}
	if recordID == httpTestMissingRecordID {
		return store.Record{}, &store.Error{Code: "record_not_found", Message: "hidden-domain-message", Status: http.StatusNotFound}
	}
	return store.Record{ID: recordID, Title: "hidden-response-content"}, nil
}

func (data *accessLogHTTPStore) TenantMember(_ context.Context, actor store.Principal, memberID string) (store.TenantMember, error) {
	return store.TenantMember{ID: memberID, TenantID: actor.TenantID, Active: true}, nil
}

func TestAccessLogFilterCoversMatchedAndUnmatchedRequests(t *testing.T) {
	var logOutput bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logOutput, nil))
	server := kratoshttp.NewServer(kratoshttp.Filter(AccessLogFilter(logger)), kratoshttp.MethodNotAllowedHandler(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusMethodNotAllowed) }),
	))
	data := &accessLogHTTPStore{}
	if err := Register(server, activeFixtureMemberStore{Store: data}, Config{TenantID: "tenant", MemberID: "member", BearerToken: testToken}); err != nil {
		t.Fatal(err)
	}
	const recordPath = "/open/v1/projects/delivery/records/"
	const recordRoute = "/open/v1/projects/{projectId}/records/{recordId}"
	const commentRoute = recordRoute + "/comments"
	requestIDPattern := regexp.MustCompile(`^[0-9a-f]{32}$`)
	for _, trial := range []struct {
		name, method, path, credential, body       string
		route, code, actorKind, tenant, member     string
		project, record, application, installation string
		status                                     int
	}{
		{name: "member", method: http.MethodGet, path: recordPath + httpTestRecordID + "?cursor=hidden-query", credential: testToken,
			route: recordRoute, actorKind: "member", tenant: "tenant", member: "member", project: "delivery", record: httpTestRecordID, status: http.StatusOK},
		{name: "application", method: http.MethodGet, path: recordPath + httpTestRecordID, credential: oauthTestAccessToken,
			route: recordRoute, actorKind: "application", tenant: "installed-tenant", application: "integration", installation: "installation",
			project: "delivery", record: httpTestRecordID, status: http.StatusOK},
		{name: "application denied", method: http.MethodGet, path: recordPath + httpTestRecordID + "/comments", credential: oauthTestAccessToken,
			route: commentRoute, code: "application_operation_forbidden", actorKind: "application", tenant: "installed-tenant",
			application: "integration", installation: "installation", status: http.StatusForbidden},
		{name: "authentication denied", method: http.MethodGet, path: recordPath + httpTestRecordID, credential: "hidden-invalid-token",
			route: recordRoute, code: "unauthenticated", status: http.StatusUnauthorized},
		{name: "invalid path", method: http.MethodGet, path: recordPath + "hidden%20path", credential: testToken,
			route: recordRoute, code: "invalid_path", actorKind: "member", tenant: "tenant", member: "member", status: http.StatusBadRequest},
		{name: "hidden item", method: http.MethodGet, path: recordPath + httpTestMissingRecordID, credential: testToken,
			route: recordRoute, code: "record_not_found", actorKind: "member", tenant: "tenant", member: "member",
			project: "delivery", record: httpTestMissingRecordID, status: http.StatusNotFound},
		{name: "unexpected error", method: http.MethodGet, path: recordPath + httpTestBrokenRecordID, credential: testToken,
			route: recordRoute, code: "internal", actorKind: "member", tenant: "tenant", member: "member",
			project: "delivery", record: httpTestBrokenRecordID, status: http.StatusInternalServerError},
		{name: "invalid JSON", method: http.MethodPost, path: recordPath + httpTestRecordID + "/comments", credential: testToken,
			body: `{"body":"hidden-request-content","unrecognized":true}`, route: commentRoute, code: "invalid_json",
			actorKind: "member", tenant: "tenant", member: "member", project: "delivery", record: httpTestRecordID, status: http.StatusBadRequest},
		{name: "router 404", method: http.MethodGet, path: "/hidden-raw-path?secret=hidden-query", credential: testToken,
			route: "unmatched", status: http.StatusNotFound},
		{name: "router 405", method: http.MethodPut, path: recordPath + httpTestRecordID, credential: testToken,
			route: "unmatched", status: http.StatusMethodNotAllowed},
	} {
		t.Run(trial.name, func(t *testing.T) {
			logOutput.Reset()
			data.actor = store.Principal{}
			request := httptest.NewRequest(trial.method, trial.path, strings.NewReader(trial.body))
			request.Header.Set("Authorization", "Bearer "+trial.credential)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Request-ID", "hidden-client-correlation")
			request.Header.Set("Cookie", "any=hidden-cookie")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != trial.status {
				t.Fatalf("HTTP %d, want %d: %s", response.Code, trial.status, response.Body)
			}
			entry := decodeSingleAccessLog(t, &logOutput)
			id := response.Header().Get("X-Request-ID")
			if !requestIDPattern.MatchString(id) || entry["request_id"] != id ||
				(data.actor.RequestID != "" && data.actor.RequestID != id) {
				t.Fatalf("request correlation drift: header=%q actor=%q log=%v", id, data.actor.RequestID, entry)
			}
			want := map[string]string{"event": "http.request.completed", "method": trial.method, "route": trial.route,
				"error_code": trial.code, "actor_kind": trial.actorKind, "tenant_id": trial.tenant, "member_id": trial.member,
				"project_id": trial.project, "record_id": trial.record, "application_id": trial.application, "installation_id": trial.installation}
			for key, expected := range want {
				value, ok := entry[key].(string)
				if value != expected || (expected != "" && !ok) {
					t.Errorf("%s: got %v, want %q in %v", key, entry[key], expected, entry)
				}
			}
			duration, ok := entry["duration_ms"].(float64)
			if entry["status"] != float64(trial.status) || !ok || duration < 0 {
				t.Fatalf("request status/duration was lost: %v", entry)
			}
			if trial.code != "" && !strings.Contains(response.Body.String(), `"requestId":"`+id+`"`) {
				t.Fatalf("API error body lost its correlation ID: %s", response.Body)
			}
			if trial.code == "internal" && (entry["error_type"] != "*errors.errorString" || entry["level"] != "ERROR") {
				t.Fatalf("internal error metadata was absent: %v", entry)
			}
			for _, forbidden := range []string{testToken, oauthTestAccessToken, "hidden-query", "hidden-invalid-token", "hidden-client-correlation",
				"hidden-cookie", "hidden-driver-message", "hidden-domain-message", "hidden-raw-path", "hidden path", "hidden%20path",
				"hidden-request-content", "hidden-response-content"} {
				if strings.Contains(logOutput.String(), forbidden) {
					t.Fatalf("request log contains sensitive content %q: %s", forbidden, &logOutput)
				}
			}
		})
	}
}

func TestAccessLogFilterOAuthRedactsCredentials(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	server := kratoshttp.NewServer(kratoshttp.Filter(AccessLogFilter(logger)))
	if err := Register(server, &applicationHTTPTestStore{}, Config{TenantID: "tenant", MemberID: "member", BearerToken: testToken}); err != nil {
		t.Fatal(err)
	}
	for _, trial := range []struct {
		secret, code string
		status       int
	}{
		{"fixture-only-secret", "", http.StatusOK},
		{"unverified-secret", "invalid_client", http.StatusUnauthorized},
	} {
		output.Reset()
		request := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader("grant_type=client_credentials"))
		request.SetBasicAuth("verified-installation", trial.secret)
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		entry := decodeSingleAccessLog(t, &output)
		code, _ := entry["error_code"].(string)
		if response.Code != trial.status || entry["request_id"] != response.Header().Get("X-Request-ID") ||
			entry["route"] != "/oauth/token" || code != trial.code {
			t.Fatalf("OAuth request outcome or ID was lost: HTTP %d, %v", response.Code, entry)
		}
		if trial.status == http.StatusOK && (entry["actor_kind"] != "application" || entry["installation_id"] != "verified-installation") {
			t.Fatalf("verified installation was absent: %v", entry)
		}
		if trial.status != http.StatusOK && (entry["actor_kind"] != nil || entry["installation_id"] != nil) {
			t.Fatalf("unverified installation was logged: %v", entry)
		}
		for _, value := range []string{trial.secret, "grant_type", oauthTestAccessToken} {
			if strings.Contains(output.String(), value) {
				t.Fatalf("sensitive OAuth value %q appears in %s", value, &output)
			}
		}
	}
}

func TestAccessLogFilterMemberSession(t *testing.T) {
	var output bytes.Buffer
	server := kratoshttp.NewServer(kratoshttp.Filter(AccessLogFilter(slog.New(slog.NewJSONHandler(&output, nil)))))
	data := &memberSessionTestStore{info: store.MemberSession{
		TenantID: "signed-in-tenant", MemberID: "signed-in-member", Name: "hide-session-name", ExpiresAt: time.Now().Add(time.Hour),
	}}
	if err := Register(server, data, Config{MemberOIDC: &testMemberOIDC{}}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/open/v1/auth/session", nil)
	request.AddCookie(&http.Cookie{Name: "__Host-ones_session", Value: testMemberToken})
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	entry := decodeSingleAccessLog(t, &output)
	if response.Code != http.StatusOK || entry["request_id"] != response.Header().Get("X-Request-ID") ||
		entry["actor_kind"] != "member" || entry["tenant_id"] != data.info.TenantID || entry["member_id"] != data.info.MemberID {
		t.Fatalf("member session was not logged with authenticated identity: HTTP %d, %v", response.Code, entry)
	}
	for _, value := range []string{data.info.Name, testMemberToken, memberSessionCSRF(testMemberToken)} {
		if strings.Contains(output.String(), value) {
			t.Fatalf("secret session content %q appeared in %s", value, &output)
		}
	}
}

func TestAccessLogFilterRecordsKnownNestedResourceIDs(t *testing.T) {
	var output bytes.Buffer
	server := kratoshttp.NewServer(kratoshttp.Filter(AccessLogFilter(slog.New(slog.NewJSONHandler(&output, nil)))))
	if err := Register(server, activeFixtureMemberStore{Store: &accessLogHTTPStore{}}, Config{TenantID: "tenant", MemberID: "member", BearerToken: testToken}); err != nil {
		t.Fatal(err)
	}
	for _, trial := range []struct {
		method, path, body, resourceKey, resourceID string
		status                                      int
	}{
		{http.MethodGet, "/open/v1/tenant/members/queried-member", "", "memberId", "queried-member", http.StatusOK},
		{http.MethodPost, "/open/v1/spaces/design/access-requests/space-request:decide", `{"decision":"later"}`,
			"requestId", "space-request", http.StatusBadRequest},
		{http.MethodGet, "/open/v1/projects/project/definition-releases/invalid-revision", "", "", "", http.StatusBadRequest},
	} {
		output.Reset()
		response := sendPanoramaMetricRequest(t, server, trial.method, trial.path, trial.body, testToken, trial.status)
		entry := decodeSingleAccessLog(t, &output)
		ids, _ := entry["resource_ids"].(map[string]any)
		if entry["member_id"] != "member" || entry["request_id"] != response.Header().Get("X-Request-ID") ||
			(trial.resourceKey != "" && (len(ids) != 1 || ids[trial.resourceKey] != trial.resourceID)) ||
			(trial.resourceKey == "" && len(ids) != 0) {
			t.Fatalf("safe resource IDs were lost or confused with authenticated identity: %v", entry)
		}
	}
}

func TestAccessLogFilterPanicRedaction(t *testing.T) {
	for _, trial := range []struct {
		name, code             string
		written, explicitAbort bool
		status                 int
	}{
		{name: "before headers", code: "internal", status: http.StatusInternalServerError},
		{name: "partial response", code: "internal", written: true, status: http.StatusAccepted},
		{name: "explicit transport abort", code: "request_aborted", explicitAbort: true},
	} {
		t.Run(trial.name, func(t *testing.T) {
			var output bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&output, nil))
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/panic-path", nil)
			target := AccessLogFilter(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if trial.explicitAbort {
					panic(http.ErrAbortHandler)
				}
				if trial.written {
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte("partial"))
				} else {
					w.Header().Set("Set-Cookie", "login=sensitive-pending-cookie")
					w.Header().Set("Content-Length", "0")
				}
				panic(map[string]string{"sensitive-panic-value": "internal"})
			}))
			var aborted any
			func() {
				defer func() { aborted = recover() }()
				target.ServeHTTP(response, request)
			}()
			if trial.written || trial.explicitAbort {
				if aborted != http.ErrAbortHandler {
					t.Fatalf("partial or explicit abort was not propagated safely: %v", aborted)
				}
			} else if aborted != nil || response.Code != http.StatusInternalServerError || response.Header().Get("Cache-Control") != "no-store" ||
				response.Header().Get("Content-Length") != "" || len(response.Result().Cookies()) != 0 ||
				!strings.Contains(response.Body.String(), `"code":"internal"`) {
				t.Fatalf("panic before commit left an unsafe response: HTTP %d, headers %v, %s", response.Code, response.Header(), response.Body)
			}
			if trial.written && response.Body.String() != "partial" {
				t.Fatalf("partial response was rewritten: %s", response.Body)
			}
			entry := decodeSingleAccessLog(t, &output)
			if entry["status"] != float64(trial.status) || entry["error_code"] != trial.code ||
				strings.Contains(output.String(), "sensitive-") || strings.Contains(response.Body.String(), "sensitive-") {
				t.Fatalf("panic or abort was mishandled: %v / %s", entry, response.Body)
			}
		})
	}
}

func TestAccessLogFilterPreservesResponseController(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	response := httptest.NewRecorder()
	target := AccessLogFilter(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Test", "original")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("stream"))
	}))
	target.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	entry := decodeSingleAccessLog(t, &output)
	if !response.Flushed || response.Code != http.StatusOK || response.Header().Get("X-Test") != "original" ||
		response.Body.String() != "stream" || entry["status"] != float64(http.StatusOK) {
		t.Fatalf("recording changed writer behavior: %+v / %v", response.Result(), entry)
	}
}

func decodeSingleAccessLog(t *testing.T, output *bytes.Buffer) map[string]any {
	t.Helper()
	var entry map[string]any
	if err := json.Unmarshal(output.Bytes(), &entry); err != nil {
		t.Fatalf("expected one JSON log entry: %v: %s", err, output)
	}
	return entry
}
