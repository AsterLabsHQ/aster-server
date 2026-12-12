package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	panoramaapi "ones.local/backend/internal/api/panorama"
	querypanorama "ones.local/backend/internal/app/query/panorama"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/tools/testworld"
)

type panoramaWorkloadNavigationHTTPStore struct {
	testStore
	panoramaapi.Reader
	viewsWriteTestService
	subject     authz.Subject
	actor       testworld.Actor
	spaceID     string
	viewID      string
	navigation  querypanorama.WorkloadNavigation
	detail      viewscontract.PanoramaView
	input       *viewscontract.PanoramaWorkloadNavigationPublication
	publication viewscontract.PanoramaWorkloadNavigationPublication
	err         error
}

func (s *panoramaWorkloadNavigationHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *panoramaWorkloadNavigationHTTPStore) PanoramaWorkloadNavigation(_ context.Context, subject authz.Subject, spaceID string) (querypanorama.WorkloadNavigation, error) {
	s.subject, s.spaceID = subject, spaceID
	return s.navigation, s.err
}

func (s *panoramaWorkloadNavigationHTTPStore) PanoramaView(_ context.Context, _ viewscontract.Actor, _ string) (viewscontract.PanoramaView, error) {
	return s.detail, s.err
}

func (s *panoramaWorkloadNavigationHTTPStore) SetPanoramaWorkloadNavigation(_ context.Context, actor viewscontract.Actor, viewID string,
	input viewscontract.PanoramaWorkloadNavigationPublication,
) (viewscontract.PanoramaWorkloadNavigationPublication, error) {
	s.actor, s.viewID, s.input = viewsActorPrincipal(actor), viewID, &input
	return s.publication, s.err
}

func TestPanoramaWorkloadNavigationTransport(t *testing.T) {
	const navigationPath = "/open/v1/spaces/production/workload-navigation"
	const publicationPath = testPanoramaMetricView + "/workload-navigation"
	const revisionBefore = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const revisionPublished = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const revisionWithdrawn = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	const publish = `{"revision":"` + revisionBefore + `","published":true}`
	const withdraw = `{"revision":"` + revisionPublished + `","published":false}`

	data := &panoramaWorkloadNavigationHTTPStore{}
	server := testServer(t, data)
	sendPanoramaMetricRequest(t, server, http.MethodGet, navigationPath, "", "", http.StatusUnauthorized)
	sendPanoramaMetricRequest(t, server, http.MethodPut, publicationPath, publish, "", http.StatusUnauthorized)
	sendPanoramaMetricRequest(t, server, http.MethodGet, navigationPath, "", oauthTestAccessToken, http.StatusForbidden)
	sendPanoramaMetricRequest(t, server, http.MethodPut, publicationPath, publish, oauthTestAccessToken, http.StatusForbidden)
	if data.input != nil || data.spaceID != "" {
		t.Fatal("unauthorized requests reached navigation storage")
	}

	response := sendPanoramaMetricRequest(t, server, http.MethodGet, navigationPath, "", testToken, http.StatusOK)
	if !strings.Contains(response.Body.String(), `"system":[]`) || !strings.Contains(response.Body.String(), `"personal":[]`) ||
		data.subject.MemberID() != "member" || data.spaceID != "production" {
		t.Fatalf("navigation lost empty arrays or caller scope: %s", response.Body)
	}
	system := querypanorama.WorkloadNavigationView{ViewID: "portfolio", SpaceID: "production", Name: "Shared workload"}
	personal := querypanorama.WorkloadViewPin{ViewID: "mine", SpaceID: "production", Name: "My workload",
		PinnedAt: time.Date(2026, time.November, 28, 9, 0, 0, 0, time.UTC)}
	data.navigation = querypanorama.WorkloadNavigation{
		System: []querypanorama.WorkloadNavigationView{system}, Personal: []querypanorama.WorkloadViewPin{personal},
	}
	response = sendPanoramaMetricRequest(t, server, http.MethodGet, navigationPath, "", testToken, http.StatusOK)
	var navigation querypanorama.WorkloadNavigation
	if err := json.Unmarshal(response.Body.Bytes(), &navigation); err != nil || len(navigation.System) != 1 || navigation.System[0] != system ||
		len(navigation.Personal) != 1 || navigation.Personal[0] != personal || strings.Contains(response.Body.String(), `"revision"`) {
		t.Fatalf("navigation lost separate system and personal entries: %v %s", err, response.Body)
	}

	for _, body := range []string{
		`{}`, `{"revision":7}`, `{"published":true}`, `{"revision":null,"published":false}`, `{"revision":7,"published":null}`,
		`{"revision":7,"published":"false"}`, `{"revision":7.1,"published":false}`,
		`{"revision":7,"published":true,"published":false}`, `{"revision":7,"published":true,"name":"unexpected"}`,
	} {
		response = sendPanoramaMetricRequest(t, server, http.MethodPut, publicationPath, body, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid publication shape returned the wrong error: %s", response.Body)
		}
	}
	response = sendPanoramaMetricRequest(t, server, http.MethodPut, publicationPath, `{"revision":"invalid","published":false}`, testToken, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), `"code":"invalid_revision"`) || data.input != nil {
		t.Fatalf("malformed settings revision was accepted: %s", response.Body)
	}

	data.publication = viewscontract.PanoramaWorkloadNavigationPublication{Revision: revisionPublished, Published: true}
	response = sendPanoramaMetricRequest(t, server, http.MethodPut, publicationPath, publish, testToken, http.StatusOK)
	if !strings.Contains(response.Body.String(), `"published":true`) || !strings.Contains(response.Body.String(), `"revision":"`+revisionPublished+`"`) ||
		data.input == nil || !data.input.Published || data.input.Revision != revisionBefore || data.viewID != "portfolio" {
		t.Fatalf("publication lost desired state or revision: %s", response.Body)
	}
	data.publication = viewscontract.PanoramaWorkloadNavigationPublication{Revision: revisionWithdrawn, Published: false}
	response = sendPanoramaMetricRequest(t, server, http.MethodPut, publicationPath, withdraw, testToken, http.StatusOK)
	if !strings.Contains(response.Body.String(), `"published":false`) || data.input == nil || data.input.Published || data.input.Revision != revisionPublished {
		t.Fatalf("explicit false was dropped: %s", response.Body)
	}
	for _, issue := range []errs.Error{
		{Status: http.StatusForbidden, Code: "space_admin_required"},
		{Status: http.StatusNotFound, Code: "panorama_view_not_found"},
		{Status: http.StatusConflict, Code: "stale_panorama_view_revision"},
		{Status: http.StatusConflict, Code: "panorama_workload_navigation_ineligible"},
	} {
		data.err = &issue
		response = sendPanoramaMetricRequest(t, server, http.MethodPut, publicationPath, publish, testToken, issue.Status)
		if !strings.Contains(response.Body.String(), `"code":"`+issue.Code+`"`) {
			t.Fatalf("publication hid a store error: %s", response.Body)
		}
	}
	data.err = nil
	data.detail = viewscontract.PanoramaView{ID: "portfolio", WorkloadNavigationPublished: true}
	response = sendPanoramaMetricRequest(t, server, http.MethodGet, testPanoramaMetricView, "", testToken, http.StatusOK)
	if !strings.Contains(response.Body.String(), `"workloadNavigationPublished":true`) {
		t.Fatalf("view detail lost its publication marker: %s", response.Body)
	}
	response = sendPanoramaMetricRequest(t, server, http.MethodPut, testPanoramaMetricView,
		`{"revision":8,"workloadNavigationPublished":true}`, testToken, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
		t.Fatalf("ordinary view update accepted a read-only publication marker: %s", response.Body)
	}
}
