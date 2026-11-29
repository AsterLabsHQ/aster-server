package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

type eventSubscriptionTestStore struct {
	Store
	actor        store.Principal
	created      store.CreateEventSubscriptionInput
	subscription string
	query        store.EventFeedQuery
}

func (s *eventSubscriptionTestStore) CreateEventSubscription(_ context.Context, actor store.Principal, input store.CreateEventSubscriptionInput) (store.EventSubscription, error) {
	s.actor, s.created = actor, input
	return store.EventSubscription{ID: "subscription", ProjectID: input.ProjectID, InstallationID: input.InstallationID, EventTypes: input.EventTypes}, nil
}

func (s *eventSubscriptionTestStore) EventSubscriptionEvents(_ context.Context, actor store.Principal, subscriptionID string, query store.EventFeedQuery) (store.EventFeedPage, error) {
	s.actor, s.subscription, s.query = actor, subscriptionID, query
	return store.EventFeedPage{Items: []store.SubscriptionEvent{}, NextCursor: "next-cursor"}, nil
}

func TestEventSubscriptionRoutesValidateEndpointAndCursor(t *testing.T) {
	data := &eventSubscriptionTestStore{}
	server := kratoshttp.NewServer()
	if err := Register(server, fixtureMemberStore{Store: data}, Config{WebhookSigningKey: bytes.Repeat([]byte{1}, 32)}); err != nil {
		t.Fatal(err)
	}
	const path = "/open/v1/subscriptions"
	for _, tc := range []struct {
		method, route, body string
		status              int
		contains            string
	}{
		{http.MethodPost, path, `{"installationId":"install","projectId":"project","eventTypes":["work_item.created"],"endpointUrl":"http://host.example.com/events"}`, 400, "invalid_webhook_endpoint"},
		{http.MethodPost, path, `{"installationId":"install","projectId":"project","eventTypes":["work_item.created"],"endpointUrl":"https://host.example.com/events"}`, 201, `"webhookSecret":"whsec_`},
		{http.MethodGet, path + "/subscription/events?cursor=x&cursor=y", "", 400, "invalid_query"},
		{http.MethodGet, path + "/subscription/events?limit=2&cursor=caller-cursor", "", 200, `"nextCursor":"next-cursor"`},
	} {
		request := httptest.NewRequest(tc.method, tc.route, strings.NewReader(tc.body))
		request.Header.Set("Authorization", "Bearer "+testToken)
		if tc.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s returned %d", tc.method, tc.route, response.Code)
		}
	}
	if data.actor.TenantID != "tenant" || data.actor.MemberID != "member" || len(data.created.SigningSeed) != 32 ||
		data.subscription != "subscription" || data.query.Limit != 2 || data.query.Cursor != "caller-cursor" {
		t.Fatal("subscription request lost scope, paging, or signing seed")
	}
}
