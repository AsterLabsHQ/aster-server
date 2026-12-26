package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	viewsbiz "github.com/AsterLabsHQ/aster-server/internal/biz/views"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	automationapi "github.com/AsterLabsHQ/aster-server/internal/service/automation"
	crossspaceapi "github.com/AsterLabsHQ/aster-server/internal/service/crossspace"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const testToken = identitybiz.MemberAccessTokenPrefix + "test-only-key-not-for-deployment"

type itemList[T any] struct {
	Items []T `json:"items"`
}

type testStore struct {
	definitionTestService
	workItemTestService
	projectPrincipal testworld.Actor
	created          bool
	project          string
	key              string
	input            workitembiz.CreateWorkItemInput
	createError      error
}

const (
	httpTestRecordID        = "01961409-0ed9-720a-902a-100000000001"
	httpTestPeerRecordID    = "01961409-0ed9-720a-902a-100000000002"
	httpTestMissingRecordID = "01961409-0ed9-720a-902a-100000000003"
	httpTestBrokenRecordID  = "01961409-0ed9-720a-902a-100000000004"
	httpTestTaskRecordID    = "01961409-0ed9-720a-902a-100000000005"
)

func (s *testStore) Projects(_ context.Context, actor definitionbiz.Actor) ([]definitionbiz.Project, error) {
	s.projectPrincipal = testworld.Actor{
		TenantID:       actor.TenantID(),
		MemberID:       actor.MemberID(),
		AppID:          actor.ApplicationID(),
		InstallationID: actor.InstallationID(),
		RequestID:      actor.RequestID,
	}
	return nil, nil
}

func (s *testStore) CreateWorkItem(_ context.Context, _ workitembiz.Actor, project string, input workitembiz.CreateWorkItemInput, key string) (workitembiz.Record, error) {
	s.created, s.project, s.key, s.input = true, project, key, input
	return workitembiz.Record{ID: "record-123"}, s.createError
}

func TestProjectCredentialSelectsIdentity(t *testing.T) {
	data := &testStore{}
	server := testServer(t, data)
	missing := httptest.NewRecorder()
	server.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/open/v1/projects", nil))
	if missing.Code != http.StatusUnauthorized || missing.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("missing credential got %d: %s", missing.Code, missing.Body)
	}
	if data.projectPrincipal.TenantID != "" {
		t.Fatal("unauthenticated request reached storage")
	}
	req := httptest.NewRequest(http.MethodGet, "/open/v1/projects?tenantId=outside", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Tenant-ID", "outside")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` {
		t.Fatalf("authenticated request got %d: %s", res.Code, res.Body)
	}
	if data.projectPrincipal.TenantID != "tenant" || data.projectPrincipal.MemberID != "member" || data.projectPrincipal.RequestID != res.Header().Get("X-Request-ID") {
		t.Fatalf("unexpected principal: %#v", data.projectPrincipal)
	}
	if len(data.projectPrincipal.RequestID) != 32 {
		t.Fatal("missing request ID")
	}
}

func TestHealthCheckUsesInjectedProbe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		probe  func(context.Context) error
		status int
		body   string
	}{
		{"nil probe unavailable", nil, http.StatusServiceUnavailable, `"status":"unavailable"`},
		{"failing probe unavailable", func(context.Context) error { return errors.New("db down") }, http.StatusServiceUnavailable, `"status":"unavailable"`},
		{"healthy probe ok", func(context.Context) error { return nil }, http.StatusOK, `"status":"ok"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := kratoshttp.NewServer()
			if err := registerFixture(server, Config{HealthCheck: tc.probe}); err != nil {
				t.Fatal(err)
			}
			res := httptest.NewRecorder()
			server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.body) {
				t.Fatalf("GET /healthz got %d %s, want %d %s", res.Code, res.Body.String(), tc.status, tc.body)
			}
		})
	}
}

func TestWorkItemPathRequiresCanonicalUUIDv7(t *testing.T) {
	data := &applicationHTTPTestStore{}
	server := testServer(t, data)
	const records = "/open/v1/projects/allowed/records/"
	for _, id := range []string{
		"legacy-work-item",
		"01961409-0ed9-420a-902a-100000000001",
		"01961409-0ed9-720a-702a-100000000001",
		strings.ToUpper(httpTestRecordID),
	} {
		t.Run(id, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, records+id, nil)
			request.Header.Set("Authorization", "Bearer "+testToken)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_path"`) || data.record != "" {
				t.Fatalf("invalid identity reached the record handler: HTTP %d, %s", response.Code, response.Body)
			}
		})
	}
	request := httptest.NewRequest(http.MethodGet, records+httpTestRecordID, nil)
	request.Header.Set("Authorization", "Bearer "+testToken)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || data.project != "allowed" || data.record != httpTestRecordID {
		t.Fatalf("valid identity lost its project scope: HTTP %d, %s", response.Code, response.Body)
	}
}

func TestCreateRecordRequestValidation(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        string
		key         string
		status      int
	}{
		{"unknown field", "application/json", `{"typeId":"asset","title":"asset","tenantId":"other"}`, "", http.StatusBadRequest},
		{"invalid media type", "text/plain", "{}", "", http.StatusUnsupportedMediaType},
		{"null body", "application/json", "null", "", http.StatusBadRequest},
		{"null field", "application/json", `{"title":null}`, "", http.StatusBadRequest},
		{"empty preset", "application/json", `{"typeId":"asset","title":"asset","presetId":""}`, "", http.StatusBadRequest},
		{"invalid preset", "application/json", `{"typeId":"asset","presetId":"bad"}`, "", http.StatusBadRequest},
		{"explicit empty preset title", "application/json", `{"typeId":"asset","title":"","presetId":"` + httpTestRecordID + `"}`, "", http.StatusBadRequest},
		{"duplicate preset override", "application/json", `{"typeId":"asset","presetId":"` + httpTestRecordID + `","values":{"priority":null,"priority":"p1"}}`, "", http.StatusBadRequest},
		{"non-UUID owner", "application/json", `{"typeId":"task","title":"Child","ownerId":"legacy-parent"}`, "", http.StatusBadRequest},
		{"case-insensitive duplicate", "application/json", `{"title":"first","Title":"second"}`, "", http.StatusBadRequest},
		{"duplicate initial link property", "application/json", `{"typeId":"asset","title":"asset","initialLinks":[{"relationId":"uses","direction":"forward","Direction":"reverse","recordId":"item"}]}`, "", http.StatusBadRequest},
		{"invalid initial link element", "application/json", `{"typeId":"asset","title":"asset","initialLinks":[null]}`, "", http.StatusBadRequest},
		{"duplicate role appearance override", "application/json", `{"typeId":"asset","title":"asset","roleAppearanceOverrides":{"qa":true,"qa":false}}`, "", http.StatusBadRequest},
		{"null role appearance override", "application/json", `{"typeId":"asset","title":"asset","roleAppearanceOverrides":{"qa":null}}`, "", http.StatusBadRequest},
		{"invalid role appearance identifier", "application/json", `{"typeId":"asset","title":"asset","roleAppearanceOverrides":{"invalid id":true}}`, "", http.StatusBadRequest},
		{"multiple objects", "application/json", "{} {}", "", http.StatusBadRequest},
		{"large body", "application/json", `{"title":"` + strings.Repeat("a", maxRecordValueJSONBody) + `"}`, "", http.StatusRequestEntityTooLarge},
		{"invalid key", "application/json", "{}", "bad value", http.StatusBadRequest},
		{"valid", "application/json; charset=utf-8", `{"typeId":"asset","title":"asset","roleAppearanceOverrides":{"qa":true,"owner":false}}`, "my-key", http.StatusCreated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := &testStore{}
			server := signedInTestServer(t, data)
			req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			if tc.key != "" {
				req.Header.Set("Idempotency-Key", tc.key)
			}
			res := httptest.NewRecorder()
			server.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("got %d, want %d: %s", res.Code, tc.status, res.Body)
			}
			if tc.status == http.StatusCreated {
				if !data.created || data.project != "proj" || data.key != tc.key || data.input.Title != "asset" ||
					len(data.input.RoleAppearanceOverrides) != 2 || !data.input.RoleAppearanceOverrides["qa"] || data.input.RoleAppearanceOverrides["owner"] {
					t.Fatalf("unexpected storage call: %#v", data)
				}
				return
			}
			if data.created {
				t.Fatal("invalid request reached storage")
			}
			var payload errorResponse
			if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil || payload.Code == "" || payload.RequestID != res.Header().Get("X-Request-ID") {
				t.Fatalf("invalid error response: %s", res.Body)
			}
		})
	}
}

func TestCreateRecordAcceptsPresetWithoutTitle(t *testing.T) {
	data := &testStore{}
	server := signedInTestServer(t, data)
	body := `{"typeId":"asset","presetId":"` + httpTestRecordID + `","values":{"priority":null}}`
	req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "create-with-preset")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusCreated || data.key != "create-with-preset" || data.input.PresetID != httpTestRecordID ||
		data.input.Title != "" || string(data.input.Values["priority"]) != "null" {
		t.Fatalf("lost preset input or idempotency key: HTTP %d %s %+v", res.Code, res.Body, data.input)
	}
}

func TestRecordPresetRoutesRequireMembers(t *testing.T) {
	server := testServer(t, &applicationHTTPTestStore{})
	const list = "/open/v1/projects/proj/record-presets"
	const item = list + "/" + httpTestRecordID
	for _, request := range []struct{ method, path, body string }{
		{http.MethodGet, list, ""},
		{http.MethodGet, item, ""},
		{http.MethodPost, list, `{"typeId":"story","name":"直接预设"}`},
		{http.MethodPatch, item, `{"revision":1,"title":"更新"}`},
		{http.MethodDelete, item + "?revision=1", ""},
	} {
		sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, "", http.StatusUnauthorized)
		sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, oauthTestAccessToken, http.StatusForbidden)
	}
}

func TestCreateRecordAcceptsRelatedViewSource(t *testing.T) {
	data := &testStore{}
	server := signedInTestServer(t, data)
	body := `{"typeId":"ticket","title":"Linked ticket","expectedConfigRevision":1,"initialLinks":[{"relationId":"origin",` +
		`"direction":"reverse","recordId":"` + httpTestRecordID + `","viewId":"dependencies","sourceId":"primary",` +
		`"expectedFormId":"ticket-detail","expectedAnchorRevision":"` + testRelatedViewAnchorRevision + `"}]}`
	for _, test := range []struct {
		body   string
		status int
	}{
		{body, http.StatusCreated},
		{strings.Replace(body, `,"expectedAnchorRevision":"`+testRelatedViewAnchorRevision+`"`, "", 1), http.StatusBadRequest},
		{strings.Replace(body, `,"viewId":"dependencies","sourceId":"primary","expectedFormId":"ticket-detail","expectedAnchorRevision":"`+testRelatedViewAnchorRevision+`"`, `,"expectedAnchorRevision":0`, 1), http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records", strings.NewReader(test.body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != test.status {
			t.Fatalf("expected status %d, got %d %s", test.status, res.Code, res.Body)
		}
	}
	if len(data.input.InitialLinks) != 1 || data.input.InitialLinks[0].SourceID != "primary" ||
		data.input.InitialLinks[0].ExpectedFormID != "ticket-detail" || data.input.InitialLinks[0].ExpectedAnchorRevision != testRelatedViewAnchorRevision {
		t.Fatalf("configured source guard did not reach record creation: %+v", data.input.InitialLinks)
	}
}

func TestCreateRecordAcceptsFullyEscapedRichText(t *testing.T) {
	data := &testStore{}
	server := signedInTestServer(t, data)
	body := `{"typeId":"ticket","title":"Markdown source","values":{"description":"` + strings.Repeat(`\u0061`, 32768) + `"}}`
	req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	var description string
	if res.Code != http.StatusCreated || json.Unmarshal(data.input.Values["description"], &description) != nil ||
		len(description) != 32768 {
		t.Fatalf("escaped source did not reach record validation: %d %s", res.Code, res.Body)
	}
}

func TestConflictAndOpenAPI(t *testing.T) {
	data := &testStore{createError: &errs.Error{Code: "conflict", Message: "different payload", Status: http.StatusConflict}}
	server := signedInTestServer(t, data)
	create := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records", strings.NewReader(`{"typeId":"asset","title":"asset"}`))
	create.Header.Set("Content-Type", "application/json")
	conflict := httptest.NewRecorder()
	server.ServeHTTP(conflict, create)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("conflict got %d: %s", conflict.Code, conflict.Body)
	}
	spec := httptest.NewRecorder()
	server.ServeHTTP(spec, httptest.NewRequest(http.MethodGet, "/open/v1/openapi.yaml", nil))
	if spec.Code != http.StatusOK || !strings.HasPrefix(spec.Header().Get("Content-Type"), "application/yaml") ||
		!strings.Contains(spec.Body.String(), "/open/v1/projects/{projectId}/records/{recordId}:") {
		t.Fatal("missing OpenAPI description")
	}
}

// testServer serves data to the fixture member, who presents testToken.
func testServer(t *testing.T, data any, options ...kratoshttp.ServerOption) *kratoshttp.Server {
	t.Helper()
	server := kratoshttp.NewServer(options...)
	viewsReader, _ := data.(viewsquery.Reader)
	viewsWrite, _ := data.(viewsbiz.Repo)
	scheduleReader, _ := data.(schedulequery.Reader)
	searchReader, _ := data.(searchquery.Reader)
	searchWriter, _ := data.(searchbiz.Repo)
	panoramaReader, _ := data.(panoramaquery.Reader)
	metricsReader, _ := data.(metricsquery.Reader)
	holidays, _ := data.(planningbiz.HolidayCalendarRepo)
	workCalendars, _ := data.(planningbiz.WorkCalendarRepo)
	planningTeams, _ := data.(planningbiz.PlanningTeamRepo)
	workTime, _ := data.(planningbiz.WorkTimeRepo)
	dateRuleBindings, _ := data.(planningbiz.DateRuleBindingsRepo)
	personalPlan, _ := data.(planningbiz.PersonalPlanRepo)
	taskTemplates, _ := data.(planningbiz.TaskTemplatesRepo)
	nodeTasks, _ := data.(planningbiz.NodeTasksRepo)
	recordPlan, _ := data.(planningbiz.RecordPlanRepo)
	planBaselines, _ := data.(planningbiz.PlanBaselinesRepo)
	recordPlanDraft, _ := data.(planningbiz.RecordPlanDraftOperations)
	crossProjectPlan, _ := data.(planningbiz.CrossProjectPlanRepo)
	recordPlanSchedule, _ := data.(planningbiz.RecordPlanScheduleOperations)
	planningSvc, _ := data.(planningbiz.Operations)
	workItemQueryReader, _ := data.(workitemquery.Reader)
	workItemProjects, _ := data.(workitemquery.ProjectReader)
	workItems, _ := data.(workitembiz.Repo)
	workItemBatches, _ := data.(workitembiz.BatchRepo)
	workItemPresets, _ := data.(workitembiz.PresetRepo)
	workItemSelection, _ := data.(workitembiz.SelectionReader)
	agentWorkItems, _ := data.(workitembiz.AgentToolRepo)
	automations, _ := data.(automationapi.Service)
	crossSpace, _ := data.(crossspaceapi.Service)
	notifications, _ := data.(notificationbiz.Repo)
	imports, _ := data.(importexportbiz.Repo)
	exports, _ := data.(importexportbiz.ExportRepo)
	reviews, _ := data.(reviewbiz.Operations)
	definition, _ := data.(definitionbiz.Repo)
	if err := registerFixture(server, Config{
		Identity: testIdentity(data), OpenPlatform: testOpenPlatform(data),
		HolidayCalendars: holidays, WorkCalendars: workCalendars, PlanningTeams: planningTeams, WorkTime: workTime,
		DateRuleBindings: dateRuleBindings, PersonalPlan: personalPlan,
		TaskTemplates: taskTemplates, NodeTasks: nodeTasks, RecordPlan: recordPlan, PlanBaselines: planBaselines,
		RecordPlanDraft: recordPlanDraft, CrossProjectPlan: crossProjectPlan, RecordPlanSchedule: recordPlanSchedule,
		Planning: planningSvc,
		Views:    viewsReader, ViewsWrite: viewsWrite, Schedule: scheduleReader, Search: searchReader, SearchWriter: searchWriter, Panorama: panoramaReader, Metrics: metricsReader, WorkItemQuery: workItemQueryReader, WorkItemProjects: workItemProjects, WorkItem: workItems,
		WorkItemBatches: workItemBatches, WorkItemPresets: workItemPresets, WorkItemSelection: workItemSelection, AgentWorkItems: agentWorkItems,
		Automation: automations, CrossSpace: crossSpace, Notifications: notifications, ImportExport: imports, Exports: exports, Review: reviews, Definition: definition,
	}); err != nil {
		t.Fatal(err)
	}
	return server
}

type automationTestService = automationapi.Service

type crossSpaceTestService = crossspaceapi.Service

type definitionTestService = definitionbiz.Repo

type viewsWriteTestService = viewsbiz.Repo

type workItemTestService = workitembiz.Repo

func workItemActorPrincipal(actor workitembiz.Actor) testworld.Actor {
	return testworld.Actor{
		TenantID:       actor.TenantID(),
		MemberID:       actor.MemberID(),
		AppID:          actor.ApplicationID(),
		InstallationID: actor.InstallationID(),
		RequestID:      actor.RequestID,
	}
}

func viewsActorPrincipal(actor viewsmodel.Actor) testworld.Actor {
	return testworld.ObserveActor(actor.Subject, actor.Bearer, actor.RequestID)
}

func planningActorPrincipal(actor planningmodel.Actor) testworld.Actor {
	result := testworld.ObserveActor(actor.Subject, actor.Bearer, actor.RequestID)
	result.TenantID = actor.TenantID()
	return result
}

type taskTemplatesTestStore = planningbiz.TaskTemplatesRepo

type recordPlanTestStoreInterface = planningbiz.RecordPlanRepo

type testInstallationResolver interface {
	ResolveApplicationToken(context.Context, string) (authz.InstallationBearer, error)
}

// Unit tests for unrelated routes may need a resolver only. An unexpected
// platform operation on such a fixture fails by invoking its nil service.
type testResolverOnlyOpenPlatform struct {
	openplatformbiz.Repo
	resolver testInstallationResolver
}

func (platform testResolverOnlyOpenPlatform) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return platform.resolver.ResolveApplicationToken(ctx, token)
}

func testOpenPlatform(data any) openplatformbiz.Repo {
	if platform, ok := data.(openplatformbiz.Repo); ok {
		return platform
	}
	if resolver, ok := data.(testInstallationResolver); ok {
		return testResolverOnlyOpenPlatform{resolver: resolver}
	}
	return nil
}

// signedInTestServer sends every request that carries no credential as the fixture member.
func signedInTestServer(t *testing.T, data any) *kratoshttp.Server {
	t.Helper()
	return testServer(t, data, kratoshttp.Filter(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			if request.Header.Get("Authorization") == "" && len(request.Cookies()) == 0 {
				request.Header.Set("Authorization", "Bearer "+testToken)
			}
			next.ServeHTTP(response, request)
		})
	}))
}

// Most handler tests drive the route with a fixture PAT. Endpoints in the
// identity service still use the test's own port implementation.
func testIdentity(data any) identitybiz.Repo {
	identity, _ := data.(identitybiz.Repo)
	return fixtureMemberIdentity{Repo: identity}
}

type fixtureMemberIdentity struct{ identitybiz.Repo }

func (fixtureMemberIdentity) ResolveMemberAccessToken(_ context.Context, _, token string) (authz.Subject, error) {
	if token != testToken {
		return authz.Subject{}, &errs.Error{Code: "invalid_member_access_token", Message: "invalid member access token", Status: http.StatusUnauthorized}
	}
	return authz.NewMemberSubject("tenant", "member")
}
