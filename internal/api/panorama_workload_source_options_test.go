package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/store"
)

type panoramaWorkloadSourceOptionsHTTPStore struct {
	testStore
	actor     store.Principal
	projectID string
	result    store.PanoramaWorkloadSourceOptions
	err       error
}

func (s *panoramaWorkloadSourceOptionsHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *panoramaWorkloadSourceOptionsHTTPStore) PanoramaWorkloadSourceOptions(_ context.Context, actor store.Principal,
	projectID string,
) (store.PanoramaWorkloadSourceOptions, error) {
	s.actor, s.projectID = actor, projectID
	return s.result, s.err
}

func TestPanoramaWorkloadSourceOptionsTransport(t *testing.T) {
	const path = "/open/v1/projects/delivery/workload-source-options"
	data := &panoramaWorkloadSourceOptionsHTTPStore{result: store.PanoramaWorkloadSourceOptions{
		ProjectID: "delivery", ProjectName: "Release delivery",
	}}
	server := testServer(t, data)
	sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", "", http.StatusUnauthorized)
	sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", oauthTestAccessToken, http.StatusForbidden)
	response := sendPanoramaMetricRequest(t, server, http.MethodGet,
		"/open/v1/projects/invalid%20id/workload-source-options", "", testToken, http.StatusBadRequest)
	if data.projectID != "" || !strings.Contains(response.Body.String(), `"code":"invalid_path"`) {
		t.Fatalf("an unauthorized or invalid source request reached storage: %s", response.Body)
	}

	response = sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", testToken, http.StatusOK)
	var options store.PanoramaWorkloadSourceOptions
	if err := json.Unmarshal(response.Body.Bytes(), &options); err != nil || options.ProjectID != "delivery" ||
		options.ProjectName != "Release delivery" || options.ConfigRevision != 0 || options.Types == nil || len(options.Types) != 0 ||
		data.actor.MemberID != "member" || data.actor.TenantID != "tenant" || data.projectID != "delivery" ||
		!strings.Contains(response.Body.String(), `"configRevision":0`) {
		t.Fatalf("unpublished project response lost identity, revision or empty options: %v %s", err, response.Body)
	}

	node := store.PanoramaWorkloadSourceNode{ID: "review", Name: "Review"}
	data.result.ConfigRevision = 8
	data.result.Types = []store.PanoramaWorkloadSourceOption{{
		TypeID: "request", Name: "Request", ScheduleKinds: []string{"node", "overall"},
		TeamWorkloadConfigured: true, Nodes: []store.PanoramaWorkloadSourceNode{node},
	}, {TypeID: "container", Name: "Parent work item"}}
	response = sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", testToken, http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &options); err != nil || options.ConfigRevision != 8 || len(options.Types) != 2 ||
		options.Types[0].TypeID != "request" || options.Types[0].Name != "Request" || !options.Types[0].TeamWorkloadConfigured ||
		!slices.Equal(options.Types[0].ScheduleKinds, []string{"node", "overall"}) ||
		!slices.Equal(options.Types[0].Nodes, []store.PanoramaWorkloadSourceNode{node}) {
		t.Fatalf("configured options lost shape or metadata: %v %s", err, response.Body)
	}
	container := options.Types[1]
	if container.TypeID != "container" || container.Nodes == nil || len(container.Nodes) != 0 ||
		container.ScheduleKinds == nil || len(container.ScheduleKinds) != 0 || container.TeamWorkloadConfigured ||
		!strings.Contains(response.Body.String(), `"teamWorkloadConfigured":false`) {
		t.Fatalf("parent-only type lost mandatory structural values: %s", response.Body)
	}
	data.err = &store.Error{Status: http.StatusNotFound, Code: "project_not_found"}
	response = sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", testToken, http.StatusNotFound)
	if !strings.Contains(response.Body.String(), `"code":"project_not_found"`) {
		t.Fatalf("project authorization error was hidden: %s", response.Body)
	}
}
