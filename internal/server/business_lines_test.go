package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	definitiondata "github.com/AsterLabsHQ/aster-server/internal/data/definition"
)

type businessLineHTTPStore struct {
	workItemTestService
	workitemquery.Reader
	definitionbiz.Repo
	resource                  string
	actor                     workitembiz.Actor
	definitionActor           definitionbiz.Actor
	directory                 definitionbiz.ReplaceBusinessLineDirectoryInput
	assignment                *string
	roleOverrides             map[string]bool
	expectedDirectoryRevision *int64
	skipDefault               bool
	createForm                *workitemmodel.RecordBusinessLineCreateForm
	query                     string
}

func (*businessLineHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *businessLineHTTPStore) SpaceBusinessLines(_ context.Context, actor definitionbiz.Actor, id string) (definitionbiz.BusinessLineDirectory, error) {
	s.resource, s.definitionActor = id, actor
	return definitionbiz.BusinessLineDirectory{Items: []definitiondata.BusinessLine{}}, nil
}

func (s *businessLineHTTPStore) ReplaceSpaceBusinessLines(_ context.Context, actor definitionbiz.Actor, id string, input definitionbiz.ReplaceBusinessLineDirectoryInput) (definitionbiz.BusinessLineDirectory, error) {
	s.resource, s.definitionActor, s.directory = id, actor, input
	if input.Revision != 0 {
		return definitionbiz.BusinessLineDirectory{}, &errs.Error{Status: 409, Code: "stale_business_line_directory_revision"}
	}
	items := make([]definitiondata.BusinessLine, 0, len(input.Items))
	for _, item := range input.Items {
		items = append(items, definitiondata.BusinessLine{BusinessLineDefinition: item})
	}
	return definitionbiz.BusinessLineDirectory{Revision: 1, Items: items}, nil
}

func (s *businessLineHTTPStore) ProjectBusinessLines(_ context.Context, actor definitionbiz.Actor, id string) (definitionbiz.BusinessLineDirectory, error) {
	s.resource, s.definitionActor = id, actor
	return definitionbiz.BusinessLineDirectory{Items: []definitiondata.BusinessLine{}}, nil
}

func (s *businessLineHTTPStore) CreateWorkItem(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.CreateWorkItemInput, _ string) (workitembiz.Record, error) {
	s.resource, s.assignment = projectID, &input.BusinessLineID
	s.expectedDirectoryRevision = input.ExpectedBusinessLineDirectoryRevision
	s.skipDefault = input.SkipBusinessLineDefault
	if s.expectedDirectoryRevision != nil && *s.expectedDirectoryRevision != 1 {
		return workitembiz.Record{}, &errs.Error{Status: http.StatusConflict, Code: "stale_business_line_directory_revision"}
	}
	return workitembiz.Record{ID: "item", BusinessLineID: input.BusinessLineID}, nil
}

func (s *businessLineHTTPStore) UpdateWorkItem(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.UpdateWorkItemInput) (workitembiz.Record, error) {
	s.resource, s.assignment = projectID+"/"+recordID, input.BusinessLineID
	s.roleOverrides = input.RoleAppearanceOverrides
	return workitembiz.Record{ID: recordID}, nil
}

func (s *businessLineHTTPStore) QueryRecords(_ context.Context, _ workitemquery.Caller, projectID string, input workitemquery.RecordQueryInput) (workitemquery.RecordQueryPage, error) {
	s.resource, s.query = projectID, input.BusinessLineID
	return workitemquery.RecordQueryPage{Items: []workitemquery.RecordQueryItem{{ID: "item", BusinessLineID: input.BusinessLineID}}}, nil
}

func (s *businessLineHTTPStore) CreateRecordForm(_ context.Context, actor workitembiz.Actor, projectID, typeID string) (workitembiz.RecordForm, error) {
	s.resource, s.actor = projectID+"/"+typeID, actor
	return workitembiz.RecordForm{TypeID: typeID, Context: "create", BusinessLine: s.createForm}, nil
}

func serveBusinessLineRequest(server http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	return response
}

func TestUpdateRecordRoleAppearanceTransport(t *testing.T) {
	const path = "/open/v1/projects/project-a/records/" + httpTestRecordID
	data := &businessLineHTTPStore{}
	server := signedInTestServer(t, data)
	for _, overrides := range []string{`null`, `{}`, `{"qa":"false"}`, `{"qa":null}`, `{"qa":false,"qa":true}`, `{"bad key":false}`} {
		body := `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","roleAppearanceOverrides":` + overrides + `}`
		res := serveBusinessLineRequest(server, http.MethodPatch, path, "", body)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_json") || data.resource != "" {
			t.Fatalf("invalid override %s reached storage: %d %s", overrides, res.Code, res.Body)
		}
	}
	folded := `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","roleAppearanceOverride\u017f":{"qa":null}}`
	res := serveBusinessLineRequest(server, http.MethodPatch, path, "", folded)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_json") || data.resource != "" {
		t.Fatalf("non-ASCII property reached storage: %d %s", res.Code, res.Body)
	}
	body := `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","roleAppearanceOverrides":{"qa":false,"owner":true}}`
	res = serveBusinessLineRequest(server, http.MethodPatch, path, "", body)
	if res.Code != http.StatusOK || data.resource != "project-a/"+httpTestRecordID || len(data.roleOverrides) != 2 ||
		data.roleOverrides["qa"] || !data.roleOverrides["owner"] {
		t.Fatalf("role overrides did not reach storage: %d %s / %+v", res.Code, res.Body, data.roleOverrides)
	}
}

func TestBusinessLineDirectoryIdentity(t *testing.T) {
	const spacePath = "/open/v1/spaces/space-a/business-lines"
	const projectPath = "/open/v1/projects/project-a/business-lines"
	for _, tc := range []struct {
		method, path, token, resource, bodyPart string
		status                                  int
		application                             bool
	}{
		{http.MethodGet, spacePath, "", "", "unauthenticated", http.StatusUnauthorized, false},
		{http.MethodGet, spacePath, testToken, "space-a", `"items":[]`, http.StatusOK, false},
		{http.MethodGet, spacePath, oauthTestAccessToken, "", "application_operation_forbidden", http.StatusForbidden, false},
		{http.MethodPut, spacePath, oauthTestAccessToken, "", "application_operation_forbidden", http.StatusForbidden, false},
		{http.MethodGet, projectPath, oauthTestAccessToken, "project-a", `"items":[]`, http.StatusOK, true},
	} {
		data := &businessLineHTTPStore{}
		response := serveBusinessLineRequest(testServer(t, data), tc.method, tc.path, tc.token, "")
		if tc.application && data.definitionActor.Bearer.Subject() != data.definitionActor.Subject {
			t.Errorf("%s %s did not pass the verified installation bearer to the definition service", tc.method, tc.path)
		}
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.bodyPart) ||
			data.resource != tc.resource || data.definitionActor.IsApplication() != tc.application {
			t.Errorf("%s %s returned %d: %s; store recorded %q, %+v", tc.method, tc.path, response.Code, response.Body, data.resource, data.definitionActor)
		}
	}
}

func TestBusinessLineDirectoryReplacement(t *testing.T) {
	const path = "/open/v1/spaces/space-a/business-lines"
	const item = `{"id":"root","name":"Root","position":0,"active":false,"routingKey":"deliverable-v1"}`
	data := &businessLineHTTPStore{}
	server := signedInTestServer(t, data)
	put := func(body string) *httptest.ResponseRecorder {
		return serveBusinessLineRequest(server, http.MethodPut, path, "", body)
	}
	for _, body := range []string{
		`{"items":[]}`,
		`{"revision":-1,"items":[]}`,
		`{"revision":0}`,
		`{"revision":0,"items":null}`,
		`{"revision":0,"Items":[]}`,
		`{"revision":0,"items":[null]}`,
		`{"revision":0,"items":[{"id":"a","name":"A","position":0}]}`,
		`{"revision":0,"items":[{"id":"a","name":"A","active":true}]}`,
		`{"revision":0,"items":[{"id":"a","name":"A","position":1000001,"active":true}]}`,
		`{"revision":0,"items":[{"id":"a","name":"A","position":0,"active":null}]}`,
		`{"revision":0,"items":[{"id":"a","name":"A","position":0,"active":false,"Active":true}]}`,
		`{"revision":0,"items":[{"id":"a","name":"A","position":0,"active":false,"effectiveActive":false}]}`,
		`{"revision":0,"items":[{"id":"a","name":"A","position":0,"active":true,"parentId":""}]}`,
		`{"revision":0,"items":[{"id":"a","name":"A","position":0,"active":true,"routingKey":""}]}`,
		`{"revision":0,"items":[{"id":"a","name":"A","position":0,"active":true,"routingKey":null}]}`,
		`{"revision":0,"items":[{"id":"a","name":"A","position":0,"active":true,"routingKey":"invalid key"}]}`,
	} {
		response := put(body)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Errorf("PUT %s returned %d: %s", body, response.Code, response.Body)
		}
	}
	response := put(`{"revision":0,"items":[` + strings.Repeat(item+",", 2000) + item + `]}`)
	if response.Code != http.StatusBadRequest || data.resource != "" {
		t.Fatalf("invalid replacement reached storage or returned %d: %s", response.Code, response.Body)
	}
	response = put(`{"revision":0,"items":[` + item + `]}`)
	if response.Code != http.StatusOK || data.resource != "space-a" || data.directory.Revision != 0 ||
		len(data.directory.Items) != 1 || data.directory.Items[0].Active || data.directory.Items[0].Position != 0 ||
		data.directory.Items[0].RoutingKey != "deliverable-v1" || !strings.Contains(response.Body.String(), `"effectiveActive":false`) ||
		!strings.Contains(response.Body.String(), `"routingKey":"deliverable-v1"`) {
		t.Fatalf("valid replacement returned %d: %s; store received %+v", response.Code, response.Body, data.directory)
	}
	response = put(`{"revision":1,"items":[]}`)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "stale_business_line_directory_revision") {
		t.Fatalf("revision conflict returned %d: %s", response.Code, response.Body)
	}
}

func TestCreateRecordBusinessLineDirectoryRevision(t *testing.T) {
	const path = "/open/v1/projects/project-a/records"
	for _, tc := range []struct {
		name, suffix, code string
		status             int
		revision           int64
	}{
		{"negative", `,"businessLineId":"delivery","expectedBusinessLineDirectoryRevision":-1`, "invalid_json", http.StatusBadRequest, -1},
		{"null", `,"businessLineId":"delivery","expectedBusinessLineDirectoryRevision":null`, "invalid_json", http.StatusBadRequest, -1},
		{"fraction", `,"businessLineId":"delivery","expectedBusinessLineDirectoryRevision":1.5`, "invalid_json", http.StatusBadRequest, -1},
		{"folded Unicode property", `,"businessLineId":"delivery","expectedBusinessLineDirectoryRevision":1,"expectedBusine\u017fsLineDirectoryRevision":0`, "invalid_json", http.StatusBadRequest, -1},
		{"stale", `,"expectedBusinessLineDirectoryRevision":0,"businessLineId":"delivery"`, "stale_business_line_directory_revision", http.StatusConflict, 0},
		{"current", `,"businessLineId":"delivery","expectedBusinessLineDirectoryRevision":1`, "", http.StatusCreated, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &businessLineHTTPStore{}
			body := `{"typeId":"issue","title":"X"` + tc.suffix + "}"
			response := serveBusinessLineRequest(signedInTestServer(t, data), http.MethodPost, path, "", body)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.code) {
				t.Fatalf("returned %d: %s", response.Code, response.Body)
			}
			if tc.revision < 0 {
				if data.resource != "" {
					t.Fatal("invalid body reached storage")
				}
				return
			}
			if data.expectedDirectoryRevision == nil || *data.expectedDirectoryRevision != tc.revision || *data.assignment != "delivery" {
				t.Fatalf("store received incorrect business line assignment: %+v", data)
			}
		})
	}
}

func TestCreateRecordBusinessLineDefaultTransport(t *testing.T) {
	const path = "/open/v1/projects/project-a/records"
	for _, tc := range []struct {
		name, fields string
		status       int
		revision     int64
		line         string
		skip         bool
	}{
		{"implicit default", `"expectedBusinessLineDirectoryRevision":1`, http.StatusCreated, 1, "", false},
		{"stale implicit default", `"expectedBusinessLineDirectoryRevision":0`, http.StatusConflict, 0, "", false},
		{"visible default suppressed", `"expectedBusinessLineDirectoryRevision":1,"skipBusinessLineDefault":true`, http.StatusCreated, 1, "", true},
		{"explicit assignment with false", `"businessLineId":"delivery","skipBusinessLineDefault":false`, http.StatusCreated, -1, "delivery", false},
		{"conflicting choices", `"businessLineId":"delivery","skipBusinessLineDefault":true`, http.StatusBadRequest, -1, "", false},
		{"null", `"skipBusinessLineDefault":null`, http.StatusBadRequest, -1, "", false},
		{"string", `"skipBusinessLineDefault":"true"`, http.StatusBadRequest, -1, "", false},
		{"number", `"skipBusinessLineDefault":1`, http.StatusBadRequest, -1, "", false},
		{"duplicate", `"skipBusinessLineDefault":true,"SkipBusinessLineDefault":false`, http.StatusBadRequest, -1, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &businessLineHTTPStore{}
			body := `{"typeId":"issue","title":"X",` + tc.fields + `}`
			response := serveBusinessLineRequest(signedInTestServer(t, data), http.MethodPost, path, "", body)
			if response.Code != tc.status {
				t.Fatalf("returned %d: %s", response.Code, response.Body)
			}
			if tc.status == http.StatusBadRequest {
				if data.resource != "" || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
					t.Fatalf("invalid body reached storage: %s, %+v", response.Body, data)
				}
				return
			}
			if data.assignment == nil || *data.assignment != tc.line || data.skipDefault != tc.skip ||
				(tc.revision < 0 && data.expectedDirectoryRevision != nil) ||
				(tc.revision >= 0 && (data.expectedDirectoryRevision == nil || *data.expectedDirectoryRevision != tc.revision)) {
				t.Fatalf("incorrect business line fields passed to storage: %+v", data)
			}
		})
	}
}

func TestBusinessLineCreateFormTransport(t *testing.T) {
	const path = "/open/v1/projects/project-a/record-types/item-a/create-form"
	for _, tc := range []struct {
		name, want string
		policy     *workitemmodel.RecordBusinessLineCreateForm
	}{
		{"unconfigured", "", nil},
		{"hidden", `"businessLine":{"createMode":"hidden","directoryRevision":3,"effectiveDefaultRoutingKey":"delivery","options":[]}`,
			&workitemmodel.RecordBusinessLineCreateForm{CreateMode: "hidden", DirectoryRevision: 3, EffectiveDefaultRoutingKey: "delivery", Options: []definitionmodel.BusinessLine{}}},
		{"unresolved", `"defaultIssue":"business_line_default_ambiguous"`,
			&workitemmodel.RecordBusinessLineCreateForm{CreateMode: "required", DirectoryRevision: 4, DefaultIssue: "business_line_default_ambiguous", Options: []definitionmodel.BusinessLine{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &businessLineHTTPStore{createForm: tc.policy}
			response := serveBusinessLineRequest(testServer(t, data), http.MethodGet, path, oauthTestAccessToken, "")
			if response.Code != http.StatusOK || data.resource != "project-a/item-a" || !data.actor.IsApplication() ||
				(tc.want != "" && !strings.Contains(response.Body.String(), tc.want)) ||
				(tc.want == "" && strings.Contains(response.Body.String(), `"businessLine":`)) {
				t.Fatalf("creation form returned %d: %s, store received %q / %+v", response.Code, response.Body, data.resource, data.actor)
			}
		})
	}
}

func TestBusinessLineRecordTransport(t *testing.T) {
	const records = "/open/v1/projects/project-a/records"
	for _, tc := range []struct {
		name, method, path, body, resource, line string
		status                                   int
		omitted                                  bool
	}{
		{"create", http.MethodPost, records, `{"typeId":"issue","title":"X","businessLineId":"delivery"}`, "project-a", "delivery", http.StatusCreated, false},
		{"create empty", http.MethodPost, records, `{"typeId":"issue","title":"X","businessLineId":""}`, "", "", http.StatusBadRequest, true},
		{"create null", http.MethodPost, records, `{"typeId":"issue","title":"X","businessLineId":null}`, "", "", http.StatusBadRequest, true},
		{"set", http.MethodPatch, records + "/" + httpTestRecordID, `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","businessLineId":"delivery"}`, "project-a/" + httpTestRecordID, "delivery", http.StatusOK, false},
		{"clear", http.MethodPatch, records + "/" + httpTestRecordID, `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","businessLineId":""}`, "project-a/" + httpTestRecordID, "", http.StatusOK, false},
		{"omit", http.MethodPatch, records + "/" + httpTestRecordID, `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","title":"X"}`, "project-a/" + httpTestRecordID, "", http.StatusOK, true},
		{"null", http.MethodPatch, records + "/" + httpTestRecordID, `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","businessLineId":null}`, "", "", http.StatusBadRequest, true},
		{"list", http.MethodGet, records + "?businessLineId=delivery", "", "project-a", "delivery", http.StatusOK, true},
		{"empty list filter", http.MethodGet, records + "?businessLineId=", "", "", "", http.StatusBadRequest, true},
		{"duplicate list filter", http.MethodGet, records + "?businessLineId=a&businessLineId=b", "", "", "", http.StatusBadRequest, true},
		{"query", http.MethodPost, records + ":query", `{"businessLineId":"delivery"}`, "project-a", "delivery", http.StatusOK, true},
		{"invalid query filter", http.MethodPost, records + ":query", `{"businessLineId":"invalid id"}`, "", "", http.StatusBadRequest, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &businessLineHTTPStore{}
			response := serveBusinessLineRequest(signedInTestServer(t, data), tc.method, tc.path, "", tc.body)
			if response.Code != tc.status || data.resource != tc.resource || (data.assignment == nil) != tc.omitted {
				t.Fatalf("returned %d: %s; store recorded %+v", response.Code, response.Body, data)
			}
			line := data.query
			if data.assignment != nil {
				line = *data.assignment
			}
			if line != tc.line {
				t.Errorf("store received business line %q, want %q", line, tc.line)
			}
			if tc.path != records+"/"+httpTestRecordID && tc.line != "" && !strings.Contains(response.Body.String(), `"businessLineId":"delivery"`) {
				t.Errorf("response dropped the business line: %s", response.Body)
			}
		})
	}
}
