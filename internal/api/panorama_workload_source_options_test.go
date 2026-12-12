package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	panoramaapi "ones.local/backend/internal/api/panorama"
	querypanorama "ones.local/backend/internal/app/query/panorama"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

type panoramaWorkloadSourceOptionsHTTPStore struct {
	testStore
	panoramaapi.Reader
	subject   authz.Subject
	projectID string
	result    querypanorama.WorkloadSourceOptions
	err       error
}

func (s *panoramaWorkloadSourceOptionsHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *panoramaWorkloadSourceOptionsHTTPStore) PanoramaWorkloadSourceOptions(_ context.Context, subject authz.Subject,
	projectID string,
) (querypanorama.WorkloadSourceOptions, error) {
	s.subject, s.projectID = subject, projectID
	return s.result, s.err
}

func TestPanoramaWorkloadSourceOptionsTransport(t *testing.T) {
	const path = "/open/v1/projects/delivery/workload-source-options"
	data := &panoramaWorkloadSourceOptionsHTTPStore{result: querypanorama.WorkloadSourceOptions{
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
	var options querypanorama.WorkloadSourceOptions
	if err := json.Unmarshal(response.Body.Bytes(), &options); err != nil || options.ProjectID != "delivery" ||
		options.ProjectName != "Release delivery" || options.ConfigRevision != 0 || options.Types == nil || len(options.Types) != 0 ||
		data.subject.MemberID() != "member" || data.subject.TenantID() != "tenant" || data.projectID != "delivery" ||
		!strings.Contains(response.Body.String(), `"configRevision":0`) {
		t.Fatalf("unpublished project response lost identity, revision or empty options: %v %s", err, response.Body)
	}

	node := querypanorama.WorkloadSourceNode{ID: "review", Name: "Review"}
	data.result.ConfigRevision = 8
	data.result.Types = []querypanorama.WorkloadSourceOption{{
		TypeID: "request", Name: "Request", ScheduleKinds: []string{"node", "overall"},
		TeamWorkloadConfigured: true, Nodes: []querypanorama.WorkloadSourceNode{node},
	}, {TypeID: "container", Name: "Parent work item"}}
	response = sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", testToken, http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &options); err != nil || options.ConfigRevision != 8 || len(options.Types) != 2 ||
		options.Types[0].TypeID != "request" || options.Types[0].Name != "Request" || !options.Types[0].TeamWorkloadConfigured ||
		!slices.Equal(options.Types[0].ScheduleKinds, []string{"node", "overall"}) ||
		!slices.Equal(options.Types[0].Nodes, []querypanorama.WorkloadSourceNode{node}) {
		t.Fatalf("configured options lost shape or metadata: %v %s", err, response.Body)
	}
	container := options.Types[1]
	if container.TypeID != "container" || container.Nodes == nil || len(container.Nodes) != 0 ||
		container.ScheduleKinds == nil || len(container.ScheduleKinds) != 0 || container.TeamWorkloadConfigured ||
		!strings.Contains(response.Body.String(), `"teamWorkloadConfigured":false`) {
		t.Fatalf("parent-only type lost mandatory structural values: %s", response.Body)
	}
	data.err = errs.New(http.StatusNotFound, "project_not_found", "")
	response = sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", testToken, http.StatusNotFound)
	if !strings.Contains(response.Body.String(), `"code":"project_not_found"`) {
		t.Fatalf("project authorization error was hidden: %s", response.Body)
	}
}
