package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/errs"
)

type projectCrossProjectDateRuleBindingsTestStore struct {
	testStore
	actor          definition.Actor
	planningActor  planningcontract.Actor
	project        string
	readCalls      int
	replaceCalls   int
	createCalls    int
	previewCalls   int
	err            error
	state          planningcontract.ProjectCrossProjectDateRuleBindings
	replace        planningcontract.ReplaceProjectCrossProjectDateRuleBindingsInput
	createRequest  configmodel.CreateProjectInput
	previewRequest configmodel.CreateProjectInput
}

func (s *projectCrossProjectDateRuleBindingsTestStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *projectCrossProjectDateRuleBindingsTestStore) ProjectCrossProjectDateRuleBindings(_ context.Context, actor planningcontract.Actor, projectID string) (planningcontract.ProjectCrossProjectDateRuleBindings, error) {
	s.planningActor, s.project = actor, projectID
	s.readCalls++
	return s.state, s.err
}

func (s *projectCrossProjectDateRuleBindingsTestStore) ReplaceProjectCrossProjectDateRuleBindings(_ context.Context, actor planningcontract.Actor, projectID string, input planningcontract.ReplaceProjectCrossProjectDateRuleBindingsInput) (planningcontract.ProjectCrossProjectDateRuleBindings, error) {
	s.planningActor, s.project, s.replace = actor, projectID, input
	s.replaceCalls++
	return s.state, s.err
}

func (s *projectCrossProjectDateRuleBindingsTestStore) CreateProject(_ context.Context, actor definition.Actor, input definition.CreateProjectInput) (definition.Project, error) {
	s.actor, s.createRequest = actor, input
	s.createCalls++
	return definition.Project{ID: "created", Name: input.Name}, s.err
}

func (s *projectCrossProjectDateRuleBindingsTestStore) PreviewProjectCreation(_ context.Context, actor definition.Actor, input definition.CreateProjectInput) (definition.ProjectCreationPreview, error) {
	s.actor, s.previewRequest = actor, input
	s.previewCalls++
	return definition.ProjectCreationPreview{
		CanCreate: true, PreviewHash: strings.Repeat("a", 64),
		Dependencies: definition.ProjectCreationDependencies{CrossProjectDateRuleSlots: s.state.Slots},
	}, s.err
}

const testProjectDateRuleBindingJSON = `{"workflowId":"work","key":"upstream","projectId":"peer","rootRecordId":"` + httpTestPeerRecordID + `","activityId":"node:` + httpTestPeerRecordID + `:confirm"}`

func TestProjectCrossProjectDateRuleBindingsHTTP(t *testing.T) {
	t.Parallel()
	data := &projectCrossProjectDateRuleBindingsTestStore{
		state: planningcontract.ProjectCrossProjectDateRuleBindings{
			Revision: 2, ConfigRevision: 6,
			Bindings:    []planningcontract.CrossProjectDateRuleBinding{},
			Slots:       []planningcontract.ProjectCrossProjectDateRuleSlot{{WorkflowID: "work", Key: "upstream"}},
			Unavailable: []planningcontract.ProjectCrossProjectDateRuleSlot{{WorkflowID: "work", Key: "upstream"}},
		},
	}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/cross-project-date-rule-bindings"
	request := func(method, token, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	if response := request(http.MethodGet, "", ""); response.Code != http.StatusUnauthorized || data.readCalls != 0 {
		t.Fatalf("unauthenticated read was not rejected: %d %s", response.Code, response.Body)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		response := request(method, oauthTestAccessToken, `{"expectedRevision":0,"bindings":[]}`)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"application_operation_forbidden"`) || data.readCalls != 0 || data.replaceCalls != 0 {
			t.Fatalf("application request was not rejected: %d %s", response.Code, response.Body)
		}
	}
	read := request(http.MethodGet, testToken, "")
	if read.Code != http.StatusOK || read.Header().Get("Cache-Control") != "no-store" || data.readCalls != 1 ||
		data.planningActor.MemberID() != "member" || data.project != "project" || strings.Contains(read.Body.String(), "peer-root") ||
		!strings.Contains(read.Body.String(), `"unavailable":[{"workflowId":"work","key":"upstream"}]`) {
		t.Fatalf("unexpected binding read: %d %s", read.Code, read.Body)
	}
	for _, input := range []string{
		`{"bindings":[]}`,
		`{"expectedRevision":0}`,
		`{"expectedRevision":-1,"bindings":[]}`,
		`{"expectedRevision":0,"expectedConfigRevision":0,"bindings":[]}`,
		`{"expectedRevision":0,"bindings":null}`,
		`{"expectedRevision":0,"bindings":[null]}`,
		`{"expectedRevision":0,"bindings":[{"key":"missing"}]}`,
		`{"expectedRevision":0,"bindings":[` + strings.Replace(testProjectDateRuleBindingJSON, `"key":"upstream"`, `"Key":"upstream"`, 1) + `]}`,
		`{"expectedRevision":0,"bindings":[` + strings.Replace(testProjectDateRuleBindingJSON, `"key":"upstream"`, `"key":"upstream","Key":"other"`, 1) + `]}`,
		`{"expectedRevision":0,"bindings":[` + strings.Replace(testProjectDateRuleBindingJSON, `"node:`+httpTestPeerRecordID+`:confirm"`, `"not-a-plan-row"`, 1) + `]}`,
		`{"expectedRevision":0,"bindings":[` + strings.Repeat(testProjectDateRuleBindingJSON+",", 128) + testProjectDateRuleBindingJSON + `]}`,
	} {
		response := request(http.MethodPut, testToken, input)
		if response.Code != http.StatusBadRequest || data.replaceCalls != 0 {
			t.Fatalf("invalid replacement reached store: %d %s", response.Code, response.Body)
		}
	}
	const input = `{"expectedRevision":2,"expectedConfigRevision":6,"bindings":[` + testProjectDateRuleBindingJSON + `]}`
	response := request(http.MethodPut, testToken, input)
	binding := planningcontract.CrossProjectDateRuleBinding{WorkflowID: "work", Key: "upstream", CrossProjectPlanEndpoint: planningcontract.CrossProjectPlanEndpoint{
		ProjectID: "peer", RootRecordID: httpTestPeerRecordID, ActivityID: "node:" + httpTestPeerRecordID + ":confirm",
	}}
	if response.Code != http.StatusOK || data.replaceCalls != 1 || data.replace.ExpectedRevision != 2 ||
		data.replace.ExpectedConfigRevision == nil || *data.replace.ExpectedConfigRevision != 6 ||
		!slices.Equal(data.replace.Bindings, []planningcontract.CrossProjectDateRuleBinding{binding}) {
		t.Fatalf("unexpected replacement: %d %s, %+v", response.Code, response.Body, data.replace)
	}
	response = request(http.MethodPut, testToken, `{"expectedRevision":2,"bindings":[]}`)
	if response.Code != http.StatusOK || data.replaceCalls != 2 || data.replace.Bindings == nil || len(data.replace.Bindings) != 0 {
		t.Fatalf("empty replacement did not reach store: %d %s", response.Code, response.Body)
	}
	data.err = &errs.Error{Status: http.StatusConflict, Code: "stale_project_cross_project_date_rule_bindings_revision", Message: "reload bindings"}
	response = request(http.MethodPut, testToken, input)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"stale_project_cross_project_date_rule_bindings_revision"`) {
		t.Fatalf("binding conflict was not preserved: %d %s", response.Code, response.Body)
	}
}

func TestProjectCreationCrossProjectDateRuleBindingsHTTP(t *testing.T) {
	t.Parallel()
	data := &projectCrossProjectDateRuleBindingsTestStore{
		state: planningcontract.ProjectCrossProjectDateRuleBindings{
			Slots: []planningcontract.ProjectCrossProjectDateRuleSlot{{WorkflowID: "work", Key: "upstream"}},
		},
	}
	server := testServer(t, data)
	request := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+testToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	for _, path := range []string{"/open/v1/projects:preview", "/open/v1/projects"} {
		for _, bindingList := range []string{`null`, `{}`, `[null]`, `[{"key":"x"}]`, `[` + strings.Repeat(testProjectDateRuleBindingJSON+",", 128) + testProjectDateRuleBindingJSON + `]`} {
			response := request(path, `{"name":"Example","crossProjectDateRuleBindings":`+bindingList+`}`)
			if response.Code != http.StatusBadRequest || data.previewCalls != 0 || data.createCalls != 0 {
				t.Fatalf("invalid project bindings reached store: %s %d %s", path, response.Code, response.Body)
			}
		}
	}
	// A legal set with long identifiers can exceed the old project request limit.
	bindings := make([]planningcontract.CrossProjectDateRuleBinding, 128)
	peerID, rootID := strings.Repeat("p", 128), httpTestPeerRecordID
	for i := range bindings {
		bindings[i] = planningcontract.CrossProjectDateRuleBinding{
			WorkflowID: fmt.Sprintf("%s%03d", strings.Repeat("w", 125), i/16), Key: fmt.Sprintf("%s%03d", strings.Repeat("k", 125), i%16),
			CrossProjectPlanEndpoint: planningcontract.CrossProjectPlanEndpoint{ProjectID: peerID, RootRecordID: rootID, ActivityID: "node:" + rootID + ":" + strings.Repeat("n", 128)},
		}
	}
	requestBody := configmodel.CreateProjectInput{Name: "Example", SpaceID: "space-a", CrossProjectDateRuleBindings: bindings}
	previewBody, err := json.Marshal(requestBody)
	if err != nil {
		t.Fatal(err)
	}
	if len(previewBody) <= maxJSONBody {
		t.Fatal("fixture did not exercise the increased project request limit")
	}
	preview := request("/open/v1/projects:preview", string(previewBody))
	if preview.Code != http.StatusOK || data.previewCalls != 1 || !slices.Equal(data.previewRequest.CrossProjectDateRuleBindings, bindings) ||
		!strings.Contains(preview.Body.String(), `"crossProjectDateRuleSlots":[{"workflowId":"work","key":"upstream"}]`) {
		t.Fatalf("preview did not carry project bindings and slots: %d %s", preview.Code, preview.Body)
	}
	requestBody.PreviewHash = strings.Repeat("a", 64)
	createBody, err := json.Marshal(requestBody)
	if err != nil {
		t.Fatal(err)
	}
	created := request("/open/v1/projects", string(createBody))
	if created.Code != http.StatusCreated || data.createCalls != 1 || data.createRequest.PreviewHash != requestBody.PreviewHash ||
		!slices.Equal(data.createRequest.CrossProjectDateRuleBindings, bindings) {
		t.Fatalf("project creation did not carry previewed bindings: %d %s", created.Code, created.Body)
	}
}
