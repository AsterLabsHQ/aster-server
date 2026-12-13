package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type panoramaWorkloadPinsHTTPStore struct {
	testStore
	viewsWriteTestService
	actor  testworld.Actor
	target string
	calls  int
	items  []viewsmodel.PanoramaWorkloadViewPin
	pin    viewsmodel.PanoramaWorkloadViewPin
	err    error
}

func (s *panoramaWorkloadPinsHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *panoramaWorkloadPinsHTTPStore) capture(actor testworld.Actor, target string) {
	s.actor, s.target = actor, target
	s.calls++
}

func (s *panoramaWorkloadPinsHTTPStore) PanoramaWorkloadViewPins(_ context.Context, actor viewsmodel.Actor, spaceID string) ([]viewsmodel.PanoramaWorkloadViewPin, error) {
	s.capture(viewsActorPrincipal(actor), spaceID)
	return s.items, s.err
}

func (s *panoramaWorkloadPinsHTTPStore) PinPanoramaWorkloadView(_ context.Context, actor viewsmodel.Actor, viewID string) (viewsmodel.PanoramaWorkloadViewPin, error) {
	s.capture(viewsActorPrincipal(actor), viewID)
	return s.pin, s.err
}

func (s *panoramaWorkloadPinsHTTPStore) UnpinPanoramaWorkloadView(_ context.Context, actor viewsmodel.Actor, viewID string) error {
	s.capture(viewsActorPrincipal(actor), viewID)
	return s.err
}

func TestPanoramaWorkloadViewPinTransport(t *testing.T) {
	const listPath = "/open/v1/spaces/production/workload-view-pins"
	const pinPath = testPanoramaMetricView + "/workload-pin"
	pinnedAt := time.Date(2026, time.November, 28, 9, 0, 0, 0, time.UTC)
	pin := viewsmodel.PanoramaWorkloadViewPin{ViewID: "portfolio", SpaceID: "production", Name: "Personnel schedule", PinnedAt: pinnedAt}
	data := &panoramaWorkloadPinsHTTPStore{pin: pin}
	server := testServer(t, data)
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, listPath}, {http.MethodPut, pinPath}, {http.MethodDelete, pinPath},
	} {
		sendPanoramaMetricRequest(t, server, route.method, route.path, "", "", http.StatusUnauthorized)
		sendPanoramaMetricRequest(t, server, route.method, route.path, "", oauthTestAccessToken, http.StatusForbidden)
	}
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/open/v1/spaces/bad%20id/workload-view-pins"},
		{http.MethodPut, "/open/v1/panorama-views/bad%20id/workload-pin"},
		{http.MethodDelete, "/open/v1/panorama-views/bad%20id/workload-pin"},
	} {
		response := sendPanoramaMetricRequest(t, server, route.method, route.path, "", testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_path"`) {
			t.Fatalf("malformed identifier returned the wrong error: %s", response.Body)
		}
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		response := sendPanoramaMetricRequest(t, server, method, pinPath, "{}", testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"unexpected_request_body"`) {
			t.Fatalf("bodyless mutation returned the wrong error: %s", response.Body)
		}
	}
	if data.calls != 0 {
		t.Fatal("unauthorized or malformed request reached the pin store")
	}

	response := sendPanoramaMetricRequest(t, server, http.MethodGet, listPath, "", testToken, http.StatusOK)
	if !strings.Contains(response.Body.String(), `"items":[]`) || data.target != "production" || data.actor.MemberID != "member" {
		t.Fatalf("empty list or caller scope was lost: %s", response.Body)
	}
	data.items = []viewsmodel.PanoramaWorkloadViewPin{pin}
	response = sendPanoramaMetricRequest(t, server, http.MethodGet, listPath, "", testToken, http.StatusOK)
	var list itemList[viewsmodel.PanoramaWorkloadViewPin]
	if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil || len(list.Items) != 1 || list.Items[0] != pin {
		t.Fatalf("personal shortcuts lost their wire fields: %v %s", err, response.Body)
	}

	response = sendPanoramaMetricRequest(t, server, http.MethodPut, pinPath, "", testToken, http.StatusOK)
	var result viewsmodel.PanoramaWorkloadViewPin
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result != pin || data.target != "portfolio" {
		t.Fatalf("pin changed view identity or timestamp: %v %s", err, response.Body)
	}
	for _, issue := range []*errs.Error{
		{Status: http.StatusNotFound, Code: "panorama_view_not_found"},
		{Status: http.StatusConflict, Code: "panorama_workload_defaults_unavailable"},
	} {
		data.err = issue
		response = sendPanoramaMetricRequest(t, server, http.MethodPut, pinPath, "", testToken, issue.Status)
		if !strings.Contains(response.Body.String(), `"code":"`+issue.Code+`"`) {
			t.Fatalf("pin hid an authoritative store error: %s", response.Body)
		}
	}
	data.err = nil
	const absent = "/open/v1/panorama-views/unknown/workload-pin"
	for range 2 {
		response = sendPanoramaMetricRequest(t, server, http.MethodDelete, absent, "", testToken, http.StatusNoContent)
		if response.Body.Len() != 0 || data.target != "unknown" {
			t.Fatalf("idempotent unpin returned content or changed identity: %s", response.Body)
		}
	}
}
