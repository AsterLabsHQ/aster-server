package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type spaceTestStore struct {
	Store
	actor    store.Principal
	space    string
	member   string
	role     string
	name     string
	draft    store.SpaceConfiguration
	revision int64
	copy     store.CopySpaceFromReleaseInput
	copyKey  string
}

func (s *spaceTestStore) Spaces(_ context.Context, actor store.Principal) ([]store.Space, error) {
	s.actor = actor
	return nil, nil
}

func (s *spaceTestStore) CreateSpace(_ context.Context, actor store.Principal, name string) (store.Space, error) {
	s.actor, s.name = actor, name
	return store.Space{ID: "new-space", Name: name, Role: "admin"}, nil
}

func (s *spaceTestStore) CopySpaceFromRelease(_ context.Context, actor store.Principal, input store.CopySpaceFromReleaseInput, key string) (store.Space, error) {
	s.actor, s.copy, s.copyKey = actor, input, key
	return store.Space{ID: "copied-space", Name: input.Name, Role: "admin"}, nil
}

func (s *spaceTestStore) SetSpaceMember(_ context.Context, actor store.Principal, space, member, role string) (store.SpaceMember, error) {
	s.actor, s.space, s.member, s.role = actor, space, member, role
	return store.SpaceMember{}, nil
}

func (s *spaceTestStore) SaveSpaceDraft(_ context.Context, actor store.Principal, space string, draft store.SpaceConfiguration) (store.SpaceConfiguration, error) {
	s.actor, s.space, s.draft = actor, space, draft
	draft.Revision++
	return draft, nil
}

func (s *spaceTestStore) PublishSpaceDraft(_ context.Context, actor store.Principal, space string, revision int64) (store.SpaceRelease, error) {
	s.actor, s.space, s.revision = actor, space, revision
	return store.SpaceRelease{SpaceReleaseSummary: store.SpaceReleaseSummary{Revision: 1, DraftRevision: revision}}, nil
}

func (s *spaceTestStore) SpaceRelease(_ context.Context, actor store.Principal, space string, revision int64) (store.SpaceRelease, error) {
	s.actor, s.space, s.revision = actor, space, revision
	return store.SpaceRelease{SpaceReleaseSummary: store.SpaceReleaseSummary{Revision: revision}}, nil
}

func TestAggregateFieldDraftTransport(t *testing.T) {
	const config = `{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"workflows":[],` +
		`"aggregateFields":[{"id":"effort","key":"planned-hours","name":"计划工时","fieldKind":"number","mappings":[` +
		`{"typeId":"task","fieldId":"task-hours"},{"anchorTypeId":"asset","crossSpaceFieldId":"review-slot","fieldKey":"review-hours"}]}],` +
		`"forms":[{"id":"detail","key":"detail","name":"详情","typeId":"asset","context":"detail","fields":[],` +
		`"detailLayout":{"tabs":[{"id":"related","name":"关联","relatedViews":[{"id":"delivery","name":"交付","sources":[],` +
		`"columns":[{"kind":"title"},{"kind":"aggregate","aggregateFieldId":"effort"}]}]}]}}]}`
	space := &spaceTestStore{}
	template := &projectTemplateTestStore{}
	for _, test := range []struct {
		name, path string
		server     http.Handler
		body       func(string) string
		received   func() *store.SpaceConfiguration
	}{
		{"space", "/open/v1/spaces/sp/configuration/draft", signedInTestServer(t, space), func(value string) string { return value },
			func() *store.SpaceConfiguration { return &space.draft }},
		{"template", "/open/v1/templates/tpl/draft", signedInTestServer(t, template),
			func(value string) string {
				return `{"name":"制作","draftRevision":1,"spaceConfiguration":` + value + `}`
			},
			func() *store.SpaceConfiguration { return template.draft.SpaceConfiguration }},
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
	if res.Code != http.StatusUnauthorized || data.actor.TenantID != "" {
		t.Fatalf("unauthenticated spaces got %d: %s", res.Code, res.Body)
	}
	req := httptest.NewRequest(http.MethodGet, route+"?tenantId=outside", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Tenant-ID", "outside")
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` ||
		data.actor.TenantID != "tenant" || data.actor.MemberID != "member" || data.actor.RequestID != res.Header().Get("X-Request-ID") {
		t.Fatalf("space list got %d: %s, principal: %+v", res.Code, res.Body, data.actor)
	}
	req = httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"name":"业务配置"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testToken)
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusCreated || data.name != "业务配置" || !strings.Contains(res.Body.String(), `"role":"admin"`) {
		t.Fatalf("create space got %d: %s", res.Code, res.Body)
	}
}

func TestCreateSpaceCopyContract(t *testing.T) {
	data := &spaceTestStore{}
	server := testServer(t, data)
	const valid = `{"name":"制作空间","sourceSpaceId":"source","sourceReleaseRevision":3}`
	for _, tc := range []struct {
		body   string
		keys   []string
		status int
		match  string
	}{
		{`{"name":"A","sourceSpaceId":"source"}`, nil, 400, "invalid_space_copy_source"},
		{`{"name":"A","sourceReleaseRevision":1}`, nil, 400, "invalid_space_copy_source"},
		{`{"name":"A","sourceSpaceId":"source","sourceReleaseRevision":0}`, nil, 400, "invalid_space_copy_source"},
		{`{"name":"A","sourceSpaceId":"","sourceReleaseRevision":1}`, nil, 400, "invalid_space_copy_source"},
		{`{"name":"A","sourceSpaceId":"a/b","sourceReleaseRevision":1}`, nil, 400, "invalid_space_copy_source"},
		{`{"name":"A","sourceSpaceId":null,"sourceReleaseRevision":1}`, nil, 400, "invalid_json"},
		{`{"name":"A","sourceSpaceId":"source","\u017fourceSpaceId":"other","sourceReleaseRevision":1}`, nil, 400, "invalid_json"},
		{valid, []string{"key-a", "key-b"}, 400, "invalid_idempotency_key"},
		{valid, []string{"copy-key"}, 201, `"id":"copied-space"`},
	} {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/spaces", strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+testToken)
		for _, key := range tc.keys {
			request.Header.Add("Idempotency-Key", key)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.match) {
			t.Fatalf("space copy got %d: %s", response.Code, response.Body)
		}
	}
	if data.actor.TenantID != "tenant" || data.actor.MemberID != "member" || data.actor.RequestID == "" ||
		data.copy.Name != "制作空间" || data.copy.SourceSpaceID != "source" || data.copy.SourceReleaseRevision != 3 || data.copyKey != "copy-key" {
		t.Fatalf("space copy lost input or scope: %+v", data)
	}
}

func TestSpaceConfigurationAndMemberInputs(t *testing.T) {
	data := &spaceTestStore{}
	server := signedInTestServer(t, data)
	const space = "/open/v1/spaces/example"
	const config = space + "/configuration"
	const draft = `{"revision":1,"types":[{"id":"requirement","key":"requirement","name":"需求","fieldBindings":[{"fieldId":"priority","required":true,"defaultValue":"high"}],"roleIds":[],"workflowIds":[]}],
		"fields":[{"id":"priority","key":"priority","name":"优先级","kind":"select","options":[{"id":"high","label":"高"}]}],
		"roles":[],"relations":[],"workflows":[],"forms":[]}`
	for _, tc := range []struct {
		method, path, body string
		status             int
		contains           string
	}{
		{http.MethodPut, config + "/draft", `{"revision":1,"types":[]}`, 400, "invalid_space_configuration"},
		{http.MethodPut, config + "/draft", `{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"forms":[],
			"workflows":[{"transitions":[{"from":"todo","to":"done","roleIds":["qa"],"RoleIds":[]}]}]}`, 400, "invalid_json"},
		{http.MethodPut, config + "/draft", `{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"forms":[],
			"workflows":[{"statuses":[{"id":"todo","name":"待处理","category":"todo"}],"\u017ftatuses":[]}]}`, 400, "invalid_json"},
		{http.MethodPut, config + "/draft", `{"revision":1,"types":[{"fieldBindings":[{"fieldId":"priority","defaultValue":null}]}],
			"fields":[],"roles":[],"relations":[],"workflows":[],"forms":[]}`, 400, "invalid_json"},
		{http.MethodPut, config + "/draft", draft, 200, `"revision":2`},
		{http.MethodPost, config + ":publish", `{"revision":2}`, 400, "invalid_json"},
		{http.MethodPost, config + ":publish", `{"draftRevision":2}`, 200, `"draftRevision":2`},
		{http.MethodGet, config + "/releases/a", "", 400, "invalid_revision"},
		{http.MethodGet, config + "/releases/3", "", 200, `"revision":3`},
		{http.MethodPut, space + "/members/other", `{"role":"editor"}`, 400, "invalid_space_role"},
		{http.MethodPut, space + "/members/other", `{"role":"member"}`, 200, ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.contains) || res.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s %s got %d: %s", tc.method, tc.path, res.Code, res.Body)
		}
	}
	if data.space != "example" || data.member != "other" || data.role != "member" || data.revision != 3 ||
		len(data.draft.Types) != 1 || len(data.draft.Types[0].FieldBindings) != 1 ||
		string(data.draft.Types[0].FieldBindings[0].DefaultValue) != `"high"` {
		t.Fatalf("space configuration inputs lost: %+v", data)
	}
}
