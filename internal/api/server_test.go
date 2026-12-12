package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	automationapi "ones.local/backend/internal/api/automation"
	crossspaceapi "ones.local/backend/internal/api/crossspace"
	definitionapi "ones.local/backend/internal/api/definition"
	identityapi "ones.local/backend/internal/api/identity"
	importexportapi "ones.local/backend/internal/api/importexport"
	metricsapi "ones.local/backend/internal/api/metrics"
	notificationapi "ones.local/backend/internal/api/notification"
	"ones.local/backend/internal/api/openplatform"
	panoramaapi "ones.local/backend/internal/api/panorama"
	planningapi "ones.local/backend/internal/api/planning"
	reviewapi "ones.local/backend/internal/api/review"
	scheduleapi "ones.local/backend/internal/api/schedule"
	searchapi "ones.local/backend/internal/api/search"
	viewsapi "ones.local/backend/internal/api/views"
	workitemapi "ones.local/backend/internal/api/workitem"
	workitemqueryapi "ones.local/backend/internal/api/workitemquery"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/domain/definition"
	domainidentity "ones.local/backend/internal/domain/identity"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/tools/testworld"
)

const testToken = domainidentity.MemberAccessTokenPrefix + "test-only-key-not-for-deployment"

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
	input            domainworkitem.CreateWorkItemInput
	createError      error
}

const (
	httpTestRecordID        = "01961409-0ed9-720a-902a-100000000001"
	httpTestPeerRecordID    = "01961409-0ed9-720a-902a-100000000002"
	httpTestMissingRecordID = "01961409-0ed9-720a-902a-100000000003"
	httpTestBrokenRecordID  = "01961409-0ed9-720a-902a-100000000004"
	httpTestTaskRecordID    = "01961409-0ed9-720a-902a-100000000005"
)

func (s *testStore) Projects(_ context.Context, actor definition.Actor) ([]definition.Project, error) {
	s.projectPrincipal = testworld.Actor{
		TenantID:       actor.TenantID(),
		MemberID:       actor.MemberID(),
		AppID:          actor.ApplicationID(),
		InstallationID: actor.InstallationID(),
		RequestID:      actor.RequestID,
	}
	return nil, nil
}

func (s *testStore) CreateWorkItem(_ context.Context, _ domainworkitem.Actor, project string, input domainworkitem.CreateWorkItemInput, key string) (domainworkitem.Record, error) {
	s.created, s.project, s.key, s.input = true, project, key, input
	return domainworkitem.Record{ID: "record-123"}, s.createError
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
	viewsReader, _ := data.(viewsapi.Reader)
	viewsWrite, _ := data.(viewsapi.WriteService)
	scheduleReader, _ := data.(scheduleapi.Reader)
	searchReader, _ := data.(searchapi.Reader)
	searchWriter, _ := data.(searchapi.Writer)
	panoramaReader, _ := data.(panoramaapi.Reader)
	metricsReader, _ := data.(metricsapi.Reader)
	holidays, _ := data.(planningapi.HolidayCalendarStore)
	workCalendars, _ := data.(planningapi.WorkCalendarStore)
	planningTeams, _ := data.(planningapi.PlanningTeamStore)
	workTime, _ := data.(planningapi.WorkTimeStore)
	dateRuleBindings, _ := data.(planningapi.DateRuleBindingsStore)
	personalPlan, _ := data.(planningapi.PersonalPlanStore)
	taskTemplates, _ := data.(planningapi.TaskTemplatesStore)
	nodeTasks, _ := data.(planningapi.NodeTasksStore)
	recordPlan, _ := data.(planningapi.RecordPlanStore)
	planBaselines, _ := data.(planningapi.PlanBaselinesStore)
	recordPlanDraft, _ := data.(planningapi.RecordPlanDraftStore)
	crossProjectPlan, _ := data.(planningapi.CrossProjectPlanStore)
	recordPlanSchedule, _ := data.(planningapi.RecordPlanScheduleStore)
	planningSvc, _ := data.(planningapi.Service)
	workItemQueryReader, _ := data.(workitemqueryapi.Reader)
	workItems, _ := data.(workitemapi.Service)
	automations, _ := data.(automationapi.Service)
	crossSpace, _ := data.(crossspaceapi.Service)
	notifications, _ := data.(notificationapi.Service)
	imports, _ := data.(importexportapi.Service)
	reviews, _ := data.(reviewapi.Service)
	definition, _ := data.(definitionapi.Service)
	if err := registerFixture(server, Config{
		Identity: testIdentity(data), OpenPlatform: testOpenPlatform(data),
		HolidayCalendars: holidays, WorkCalendars: workCalendars, PlanningTeams: planningTeams, WorkTime: workTime,
		DateRuleBindings: dateRuleBindings, PersonalPlan: personalPlan,
		TaskTemplates: taskTemplates, NodeTasks: nodeTasks, RecordPlan: recordPlan, PlanBaselines: planBaselines,
		RecordPlanDraft: recordPlanDraft, CrossProjectPlan: crossProjectPlan, RecordPlanSchedule: recordPlanSchedule,
		Planning: planningSvc,
		Views:    viewsReader, ViewsWrite: viewsWrite, Schedule: scheduleReader, Search: searchReader, SearchWriter: searchWriter, Panorama: panoramaReader, Metrics: metricsReader, WorkItemQuery: workItemQueryReader, WorkItem: workItems,
		Automation: automations, CrossSpace: crossSpace, Notifications: notifications, ImportExport: imports, Review: reviews, Definition: definition,
	}); err != nil {
		t.Fatal(err)
	}
	return server
}

type automationTestService = automationapi.Service

type crossSpaceTestService = crossspaceapi.Service

type definitionTestService = definitionapi.Service

type viewsWriteTestService = viewsapi.WriteService

type workItemTestService = workitemapi.Service

func workItemActorPrincipal(actor domainworkitem.Actor) testworld.Actor {
	return testworld.Actor{
		TenantID:       actor.TenantID(),
		MemberID:       actor.MemberID(),
		AppID:          actor.ApplicationID(),
		InstallationID: actor.InstallationID(),
		RequestID:      actor.RequestID,
	}
}

func viewsActorPrincipal(actor viewscontract.Actor) testworld.Actor {
	return testworld.ObserveActor(actor.Subject, actor.Bearer, actor.RequestID)
}

func planningActorPrincipal(actor planningcontract.Actor) testworld.Actor {
	result := testworld.ObserveActor(actor.Subject, actor.Bearer, actor.RequestID)
	result.TenantID = actor.TenantID()
	return result
}

type taskTemplatesTestStore = planningapi.TaskTemplatesStore
type recordPlanTestStoreInterface = planningapi.RecordPlanStore

type testInstallationResolver interface {
	ResolveApplicationToken(context.Context, string) (authz.InstallationBearer, error)
}

// Unit tests for unrelated routes may need a resolver only. An unexpected
// platform operation on such a fixture fails by invoking its nil service.
type testResolverOnlyOpenPlatform struct {
	openplatform.Service
	resolver testInstallationResolver
}

func (platform testResolverOnlyOpenPlatform) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return platform.resolver.ResolveApplicationToken(ctx, token)
}

func testOpenPlatform(data any) openplatform.Service {
	if platform, ok := data.(openplatform.Service); ok {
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
func testIdentity(data any) identityapi.Service {
	identity, _ := data.(identityapi.Service)
	return fixtureMemberIdentity{Service: identity}
}

type fixtureMemberIdentity struct{ identityapi.Service }

func (fixtureMemberIdentity) ResolveMemberAccessToken(_ context.Context, _, token string) (authz.Subject, error) {
	if token != testToken {
		return authz.Subject{}, &errs.Error{Code: "invalid_member_access_token", Message: "invalid member access token", Status: http.StatusUnauthorized}
	}
	return authz.NewMemberSubject("tenant", "member")
}
