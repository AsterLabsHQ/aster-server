package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

type spaceTestStore struct {
	definitionTestService
	actor          definitionbiz.Actor
	space          string
	member         string
	role           string
	name           string
	idempotencyKey string
}

func (s *spaceTestStore) Spaces(_ context.Context, actor definitionbiz.Actor) ([]definitionbiz.Space, error) {
	s.actor = actor
	return nil, nil
}

func (s *spaceTestStore) CreateSpace(_ context.Context, actor definitionbiz.Actor, name string, idempotencyKey ...string) (definitionbiz.Space, error) {
	s.actor, s.name, s.idempotencyKey = actor, name, ""
	if len(idempotencyKey) > 0 {
		s.idempotencyKey = idempotencyKey[0]
	}
	return definitionbiz.Space{ID: "new-space", Name: name, Role: "admin"}, nil
}

func (s *spaceTestStore) SetSpaceMember(_ context.Context, actor definitionbiz.Actor, space, member, role string) (definitionbiz.SpaceMember, error) {
	s.actor, s.space, s.member, s.role = actor, space, member, role
	return definitionbiz.SpaceMember{}, nil
}

func TestAggregateFieldDraftTransport(t *testing.T) {
	const config = `{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"workflows":[],` +
		`"aggregateFields":[{"id":"effort","key":"planned-hours","name":"计划工时","fieldKind":"number","mappings":[` +
		`{"typeId":"task","fieldId":"task-hours"},{"anchorTypeId":"asset","crossSpaceFieldId":"review-slot","fieldKey":"review-hours"}]}],` +
		`"forms":[{"id":"detail","key":"detail","name":"详情","typeId":"asset","context":"detail","fields":[],` +
		`"detailLayout":{"tabs":[{"id":"related","name":"关联","relatedViews":[{"id":"delivery","name":"交付","sources":[],` +
		`"columns":[{"kind":"title"},{"kind":"aggregate","aggregateFieldId":"effort"}]}]}]}}]}`
	definition := &projectDefinitionDraftHTTPStore{}
	template := &projectTemplateTestStore{}
	for _, test := range []struct {
		name, path string
		server     http.Handler
		body       func(string) string
		received   func() *configmodel.ProjectDefinition
	}{
		{"project", "/open/v1/projects/project/definition-draft", signedInTestServer(t, definition),
			func(value string) string {
				return `{"revision":0,"baseProjectRevision":1,"configuration":` + value + `}`
			},
			func() *configmodel.ProjectDefinition { return &definition.save.Configuration }},
		{"template", "/open/v1/templates/tpl/draft", signedInTestServer(t, template),
			func(value string) string {
				return `{"name":"制作","draftRevision":1,"definition":` + value + `}`
			},
			func() *configmodel.ProjectDefinition { return template.draft.Definition }},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, malformed := range []string{
				strings.Replace(config, `"fieldKey":"review-hours"`, `"fieldKey":null`, 1),
				strings.Replace(config, `"aggregateFieldId":"effort"`, `"aggregateFieldId":"effort","AggregateFieldId":"other"`, 1),
				strings.Replace(config, `"typeId":"task","fieldId"`, `"unknown":true,"typeId":"task","fieldId"`, 1),
			} {
				response := serveBusinessLineRequest(test.server, http.MethodPut, test.path, "", test.body(malformed))
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_json") {
					t.Fatalf("invalid aggregate draft returned %d: %s", response.Code, response.Body)
				}
			}
			response := serveBusinessLineRequest(test.server, http.MethodPut, test.path, "", test.body(config))
			if response.Code != http.StatusOK {
				t.Fatalf("valid aggregate draft returned %d: %s", response.Code, response.Body)
			}
			draft := test.received()
			if draft == nil || len(draft.AggregateFields) != 1 || len(draft.Forms) != 1 {
				t.Fatalf("aggregate definitions were not transported: %+v", draft)
			}
			definition := draft.AggregateFields[0]
			columns := draft.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].Columns
			if definition.ID != "effort" || definition.Key != "planned-hours" || definition.FieldKind != "number" ||
				len(definition.Mappings) != 2 || definition.Mappings[0].FieldID != "task-hours" || definition.Mappings[1].FieldKey != "review-hours" ||
				len(columns) != 2 || columns[1].Kind != "aggregate" || columns[1].AggregateFieldID != definition.ID {
				t.Fatalf("aggregate definitions or typed references changed in transport: %+v %+v", definition, columns)
			}
		})
	}
}

func TestSpaceRoutesUseCredentialAndScope(t *testing.T) {
	data := &spaceTestStore{}
	server := testServer(t, data)
	const route = "/open/v1/spaces"
	res := httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, route, nil))
	if res.Code != http.StatusUnauthorized || data.actor.TenantID() != "" {
		t.Fatalf("unauthenticated spaces got %d: %s", res.Code, res.Body)
	}
	req := httptest.NewRequest(http.MethodGet, route+"?tenantId=outside", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Tenant-ID", "outside")
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` ||
		data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.actor.RequestID != res.Header().Get("X-Request-ID") {
		t.Fatalf("space list got %d: %s, principal: %+v", res.Code, res.Body, data.actor)
	}
	req = httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"name":"业务配置"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testToken)
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusCreated || data.name != "业务配置" || data.idempotencyKey != "" || !strings.Contains(res.Body.String(), `"role":"admin"`) {
		t.Fatalf("create space got %d: %s", res.Code, res.Body)
	}
	req = httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"name":"幂等空间"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Idempotency-Key", "space-create.1")
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusCreated || data.name != "幂等空间" || data.idempotencyKey != "space-create.1" {
		t.Fatalf("create space with idempotency key got %d: %s (key=%q)", res.Code, res.Body, data.idempotencyKey)
	}
	for _, keys := range [][]string{{"not a token"}, {"k1", "k2"}} {
		req = httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"name":"非法幂等键"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+testToken)
		for _, key := range keys {
			req.Header.Add("Idempotency-Key", key)
		}
		res = httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_idempotency_key"`) {
			t.Fatalf("create space with invalid key %v got %d: %s", keys, res.Code, res.Body)
		}
	}
}

func TestProjectDefinitionDraftDecoding(t *testing.T) {
	data := &projectDefinitionDraftHTTPStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project/definition-draft"
	wrap := func(configuration string) string {
		return `{"revision":1,"baseProjectRevision":1,"configuration":` + configuration + `}`
	}
	const draft = `{"revision":1,"types":[{"id":"requirement","key":"requirement","name":"需求","fieldBindings":[{"fieldId":"priority","required":true,"defaultValue":"high"}],"roleIds":[],"workflowIds":[]}],
		"fields":[{"id":"priority","key":"priority","name":"优先级","kind":"select","options":[{"id":"high","label":"高"}]}],
		"roles":[],"relations":[],"workflows":[],"forms":[]}`
	for _, tc := range []struct {
		body     string
		status   int
		contains string
	}{
		{wrap(`{"revision":1,"types":[]}`), 400, "invalid_project_definition"},
		{wrap(`{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"forms":[],
			"workflows":[{"transitions":[{"from":"todo","to":"done","roleIds":["qa"],"RoleIds":[]}]}]}`), 400, "invalid_json"},
		{wrap(`{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"forms":[],
			"workflows":[{"statuses":[{"id":"todo","name":"待处理","category":"todo"}],"ſtatuses":[]}]}`), 400, "invalid_json"},
		{wrap(`{"revision":1,"types":[{"fieldBindings":[{"fieldId":"priority","defaultValue":null}]}],
			"fields":[],"roles":[],"relations":[],"workflows":[],"forms":[]}`), 400, "invalid_json"},
		{wrap(draft), 200, `"revision":2`},
	} {
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.contains) || res.Header().Get("X-Request-ID") == "" {
			t.Fatalf("PUT %s got %d: %s", path, res.Code, res.Body)
		}
	}
	configuration := data.save.Configuration
	if data.projectID != "project" || len(configuration.Types) != 1 || len(configuration.Types[0].FieldBindings) != 1 ||
		string(configuration.Types[0].FieldBindings[0].DefaultValue) != `"high"` {
		t.Fatalf("definition draft inputs lost: %+v", data.save)
	}
}

func TestSpaceMemberInputs(t *testing.T) {
	data := &spaceTestStore{}
	server := signedInTestServer(t, data)
	const space = "/open/v1/spaces/example"
	for _, tc := range []struct {
		body     string
		status   int
		contains string
	}{
		{`{"role":"editor"}`, 400, "invalid_project_role_definition"},
		{`{"role":"member"}`, 200, ""},
	} {
		req := httptest.NewRequest(http.MethodPut, space+"/members/other", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.contains) || res.Header().Get("X-Request-ID") == "" {
			t.Fatalf("PUT member got %d: %s", res.Code, res.Body)
		}
	}
	if data.space != "example" || data.member != "other" || data.role != "member" {
		t.Fatalf("space member inputs lost: %+v", data)
	}
}
