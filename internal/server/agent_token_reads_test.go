package server

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func TestAgentTokenReadPathsMatchMemberRoutes(t *testing.T) {
	type route struct{ method, path string }
	registered := make(map[route]bool)
	for _, entry := range AuthorizationHTTPEntries() {
		if entry.Credentials.Allows(authz.CredentialMemberToken) {
			registered[route{entry.Method, entry.Path}] = true
		}
	}
	for method, paths := range agentTokenReadPaths {
		if method != http.MethodGet && method != http.MethodPost {
			t.Errorf("unexpected read method %q", method)
		}
		for _, path := range paths {
			key := route{method, path}
			if !registered[key] {
				t.Errorf("duplicate or unregistered member token read: %s %s", method, path)
			}
			delete(registered, key)
		}
	}
}

func TestAgentTokenRead(t *testing.T) {
	const project = "/open/v1/projects/{projectId}"
	const record = project + "/records/{recordId}"
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodGet, "/open/v1/me", true},
		{http.MethodGet, record, true},
		{http.MethodGet, record + "/comments", true},
		{http.MethodGet, record + "/sprint-report", false},
		{http.MethodGet, "/open/v1/subscriptions/{subscriptionId}/events", true},
		{http.MethodGet, "/open/v1/subscriptions/{subscriptionId}/checkpoint", true},
		{http.MethodPost, "/open/v1/search", true},
		{http.MethodPost, "/open/v1/records:query", true},
		{http.MethodPost, project + "/records:query", true},
		{http.MethodPost, project + "/records:export", true},
		{http.MethodPost, record + "/related-views/{viewId}:query", true},
		{http.MethodPost, project + "/views/{viewId}/charts:preview", true},
		{http.MethodPost, project + "/views/{viewId}/charts", false},
		{http.MethodPost, "/open/v1/metric-boards/{boardId}/charts:preview", true},
		{http.MethodPost, "/open/v1/metric-boards/{boardId}/charts", false},
		{http.MethodPost, "/open/v1/metric-chart-snapshots:history", true},
		{http.MethodPost, "/open/v1/metric-chart-snapshots:refresh", false},
		{http.MethodPost, "/open/v1/me/recent-items", false},
		{http.MethodPost, "/open/v1/me/notifications/{notificationId}:read", false},
		{http.MethodPost, "/open/v1/subscriptions/{subscriptionId}:verify", false},
		{http.MethodPost, "/open/v1/subscriptions/{subscriptionId}/deliveries/{deliveryId}:redeliver", false},
		{http.MethodPost, project + "/record-imports/{importId}:preview", false},
		{http.MethodPost, project + "/records/batch-update:preview", false},
		{http.MethodPost, project + "/records/batch-node-action:apply", false},
		{http.MethodPost, record + "/node-flow/nodes/{nodeId}:act", false},
		{http.MethodPost, record + "/comments", false},
		{http.MethodPatch, record, false},
		{http.MethodDelete, record, false},
		{http.MethodGet, "/open/v1/tenant/members/{memberId}/access-tokens", false},
		{http.MethodGet, "/open/v1/application-installations", false},
		{http.MethodGet, project + "/template-capture-preview", false},
		{http.MethodGet, project + "/access-availability", false},
		{http.MethodGet, project + "/access-requests", false},
		{http.MethodGet, project + "/access-requests/{requestId}", false},
		{http.MethodPost, project + "/access-requests", false},
		{http.MethodPost, project + "/access-requests/{requestId}:decide", false},
		{http.MethodPost, project + "/access-requests/{requestId}:withdraw", false},
		{http.MethodPut, project + "/settings", false},
		{http.MethodGet, project + "/automation-rules/{ruleId}/collection-preview", false},
		{http.MethodGet, record + "/future", false},
		{http.MethodPost, record + "/future:query", false},
		{http.MethodGet, "/open/v1/projects/example/records/123", false},
		{http.MethodGet, project + "/records:query", false},
		{http.MethodHead, record, false},
	} {
		entry := routeauth.HTTPEntry{Binding: routeauth.Binding{Method: tc.method, Path: tc.path}, Credentials: authz.MemberCredentials}
		if got := agentTokenRead(entry); got != tc.want {
			t.Errorf("agentTokenRead(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}
