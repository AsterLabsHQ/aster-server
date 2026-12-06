package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/api/openplatform"
	domain "ones.local/backend/internal/domain/openplatform"
)

type eventSubscriptionTestStore struct {
	Store
	openplatform.Service
	actor        domain.EventActor
	created      domain.CreateEventSubscriptionInput
	subscription string
	query        domain.EventFeedQuery
}

func (s *eventSubscriptionTestStore) CreateEventSubscription(_ context.Context, actor domain.EventActor, input domain.CreateEventSubscriptionInput) (domain.EventSubscription, error) {
	s.actor, s.created = actor, input
	return domain.EventSubscription{ID: "subscription", ProjectID: input.ProjectID, InstallationID: input.InstallationID, EventTypes: input.EventTypes}, nil
}

func (s *eventSubscriptionTestStore) EventSubscriptionEvents(_ context.Context, actor domain.EventActor, subscriptionID string, query domain.EventFeedQuery) (domain.EventFeedPage, error) {
	s.actor, s.subscription, s.query = actor, subscriptionID, query
	return domain.EventFeedPage{Items: []domain.SubscriptionEvent{}, NextCursor: "next-cursor"}, nil
}

func TestEventSubscriptionRoutesValidateEndpointAndCursor(t *testing.T) {
	data := &eventSubscriptionTestStore{}
	server := kratoshttp.NewServer()
	if err := Register(server, data, Config{Identity: testIdentity(data), WebhookSigningKey: bytes.Repeat([]byte{1}, 32), OpenPlatform: data}); err != nil {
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
	if data.actor.Subject.TenantID() != "tenant" || data.actor.Subject.MemberID() != "member" || len(data.created.SigningSeed) != 32 ||
		data.subscription != "subscription" || data.query.Limit != 2 || data.query.Cursor != "caller-cursor" {
		t.Fatal("subscription request lost scope, paging, or signing seed")
	}
}
