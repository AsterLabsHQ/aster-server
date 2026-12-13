package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const savedViewSettingsRevisionFixture = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type viewsAndTemplatesTestStore struct {
	viewsWriteTestService
	workItemTestService
	taskTemplatesTestStore
	view             viewsmodel.ViewInput
	settingsRevision viewsmodel.ProjectViewSettingsRevision
	viewID           string
	viewRevision     viewsmodel.ProjectViewLifecycleRevision
	actor            testworld.Actor
	project          string
	parent           string
	template         string
	application      planningbiz.ApplyTaskTemplateInput
	creation         workitembiz.CreateWorkItemInput
	membership       *viewsmodel.FixedViewMembershipInput
}

func (s *viewsAndTemplatesTestStore) queryViewSettings() viewsquery.ProjectViewSettings {
	raw, _ := json.Marshal(s.viewResponse().Settings())
	var out viewsquery.ProjectViewSettings
	_ = json.Unmarshal(raw, &out)
	return out
}

func (s *viewsAndTemplatesTestStore) Views(context.Context, authz.Subject, string) ([]viewsquery.ProjectViewSettings, error) {
	if s.viewID == "" {
		return nil, nil
	}
	return []viewsquery.ProjectViewSettings{s.queryViewSettings()}, nil
}

func (s *viewsAndTemplatesTestStore) viewResponse() viewsmodel.SavedView {
	view := s.view
	view.RecordIDs = nil
	view.Access = nil
	result := viewsmodel.SavedView{ViewInput: view, ID: s.viewID, CanEdit: true, CanDelete: true,
		SettingsRevision: savedViewSettingsRevisionFixture}
	if view.Visibility == "shared" {
		result.AccessMode, result.CanManageAccess = "project", true
		if s.view.Access != nil {
			result.AccessMode = s.view.Access.Mode
		}
	}
	return result
}

func (s *viewsAndTemplatesTestStore) View(_ context.Context, subject authz.Subject, project, view string) (viewsquery.ProjectViewSettings, error) {
	s.actor = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	s.project = project
	if s.viewID != view {
		return viewsquery.ProjectViewSettings{}, errs.Concealed("view_not_found", "视图不存在或无法访问")
	}
	return s.queryViewSettings(), nil
}

func (s *viewsAndTemplatesTestStore) QueryProjectViewTree(context.Context, viewsquery.Caller, string, string, viewsquery.TreeQuery) (viewsquery.TreePage, error) {
	return viewsquery.TreePage{}, nil
}

func (s *viewsAndTemplatesTestStore) CreateView(_ context.Context, actor viewsmodel.Actor, project string, input viewsmodel.ViewInput) (viewsmodel.SavedView, error) {
	s.actor, s.project, s.viewID, s.view = viewsActorPrincipal(actor), project, "view-a", input
	return s.viewResponse(), nil
}

func (s *viewsAndTemplatesTestStore) UpdateView(_ context.Context, actor viewsmodel.Actor, project, view string, input viewsmodel.ProjectViewEditInput) (viewsmodel.SavedView, error) {
	s.actor, s.project, s.viewID, s.view = viewsActorPrincipal(actor), project, view, input.ViewInput
	s.settingsRevision = input.Revision
	return s.viewResponse(), nil
}

const fixedViewMembershipRevisionFixture = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

const updatedFixedViewMembershipRevisionFixture = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

func (s *viewsAndTemplatesTestStore) UpdateFixedViewMembership(_ context.Context, actor viewsmodel.Actor, project, view string, input viewsmodel.FixedViewMembershipInput) (viewsmodel.SavedView, error) {
	s.actor, s.project, s.viewID, s.membership = viewsActorPrincipal(actor), project, view, &input
	viewResult := s.viewResponse()
	viewResult.MembershipRevision = updatedFixedViewMembershipRevisionFixture
	return viewResult, nil
}

func TestFixedSavedViewTransport(t *testing.T) {
	const directory = "/open/v1/projects/project-a/views"
	const detail = directory + "/view-a"
	const membership = detail + "/fixed-membership"
	const base = `{"name":"Locked","mode":"list","visibility":"private","typeId":"issue"`
	data := &viewsAndTemplatesTestStore{}
	server := testServer(t, data)
	send := func(method, url, body, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != status || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s returned HTTP %d, cache %q: %s", method, url, res.Code, res.Header().Get("Cache-Control"), res.Body)
		}
		return res
	}
	for _, input := range []string{
		base + `,"recordIds":[]}`,
		base + `,"scope":"condition","recordIds":["a"]}`,
		base + `,"scope":"fixed","recordIds":["a","a"]}`,
		base + `,"scope":"fixed","recordIds":["a/b"]}`,
		base + `,"scope":"fixed","recordIds":null}`,
		base + `,"Scope":"fixed"}`,
		base + `,"scope":"dynamic"}`,
		`{"name":"Locked","mode":"list","visibility":"private","scope":"fixed"}`,
	} {
		send(http.MethodPost, directory, input, testToken, http.StatusBadRequest)
	}
	send(http.MethodPut, detail, base+`,"revision":"`+savedViewSettingsRevisionFixture+`","recordIds":[]}`, testToken, http.StatusBadRequest)
	if data.viewID != "" {
		t.Fatal("malformed view metadata reached the store")
	}

	ids := make([]string, 500)
	for i := range ids {
		ids[i] = strings.Repeat("x", 125) + strconv.Itoa(i+100)
	}
	requestIDs, err := json.Marshal(ids)
	if err != nil {
		t.Fatal(err)
	}
	created := send(http.MethodPost, directory, base+`,"scope":"fixed","recordIds":`+string(requestIDs)+`}`, testToken, http.StatusCreated)
	if created.Header().Get("Location") != detail || data.view.RecordIDs == nil || len(*data.view.RecordIDs) != 500 || data.view.Scope != "fixed" {
		t.Fatalf("fixed view request or location was dropped: %s", created.Body)
	}
	listed := send(http.MethodGet, directory, "", testToken, http.StatusOK)
	view := send(http.MethodGet, detail, "", testToken, http.StatusOK)
	for _, response := range []*httptest.ResponseRecorder{created, listed, view} {
		if !strings.Contains(response.Body.String(), `"scope":"fixed"`) || strings.Contains(response.Body.String(), `"recordIds"`) {
			t.Fatalf("unexpected fixed view metadata: %s", response.Body)
		}
	}

	for _, invalid := range []string{
		`{"addRecordIds":["a"]}`,
		`{"revision":"` + fixedViewMembershipRevisionFixture + `"}`,
		`{"revision":"` + fixedViewMembershipRevisionFixture + `","addRecordIds":[],"removeRecordIds":[]}`,
		`{"revision":"` + fixedViewMembershipRevisionFixture + `","addRecordIds":["a","a"]}`,
		`{"revision":"` + fixedViewMembershipRevisionFixture + `","addRecordIds":["a"],"removeRecordIds":["a"]}`,
		`{"revision":"` + fixedViewMembershipRevisionFixture + `","addRecordIds":null,"removeRecordIds":["a"]}`,
		`{"revision":"` + fixedViewMembershipRevisionFixture + `","addRecordIds":[null]}`,
		`{"revision":"` + fixedViewMembershipRevisionFixture + `","addRecordIds":["a"],"AddRecordIds":["b"]}`,
		`{"revision":"` + fixedViewMembershipRevisionFixture + `","recordIds":["a"]}`,
		`{"revision":"` + fixedViewMembershipRevisionFixture + `","addRecordIds":` + string(requestIDs) + `,"removeRecordIds":["over-limit"]}`,
	} {
		send(http.MethodPatch, membership, invalid, testToken, http.StatusBadRequest)
	}
	send(http.MethodPatch, membership, `{"revision":1,"removeRecordIds":["old"]}`, testToken, http.StatusBadRequest)
	const patch = `{"revision":"` + fixedViewMembershipRevisionFixture + `","addRecordIds":["new"],"removeRecordIds":["old"]}`
	send(http.MethodPatch, membership, patch, oauthTestAccessToken, http.StatusForbidden)
	send(http.MethodGet, detail, "", oauthTestAccessToken, http.StatusForbidden)
	if data.membership != nil {
		t.Fatal("invalid or application fixed membership request reached the store")
	}
	updated := send(http.MethodPatch, membership, patch, testToken, http.StatusOK)
	if data.membership == nil || data.membership.Revision != fixedViewMembershipRevisionFixture || len(data.membership.AddRecordIDs) != 1 || data.membership.AddRecordIDs[0] != "new" ||
		len(data.membership.RemoveRecordIDs) != 1 || data.membership.RemoveRecordIDs[0] != "old" || data.project != "project-a" || data.viewID != "view-a" ||
		!strings.Contains(updated.Body.String(), `"membershipRevision":"`+updatedFixedViewMembershipRevisionFixture+`"`) || strings.Contains(updated.Body.String(), `"recordIds"`) {
		t.Fatalf("fixed membership command or response was dropped: %s", updated.Body)
	}
}

const testViewLifecycleRevision = "9494949494949494949494949494949494949494949494949494949494949494"

func (s *viewsAndTemplatesTestStore) DeleteView(_ context.Context, _ viewsmodel.Actor, _, view string, revision viewsmodel.ProjectViewLifecycleRevision) error {
	s.viewID, s.viewRevision = view, revision
	return nil
}

func (s *viewsAndTemplatesTestStore) TaskTemplateCatalog(_ context.Context, actor planningmodel.Actor, project string) (planningbiz.TaskTemplateCatalog, error) {
	s.actor, s.project = planningActorPrincipal(actor), project
	return planningbiz.TaskTemplateCatalog{ConfigRevision: 7}, nil
}

func (s *viewsAndTemplatesTestStore) ApplyTaskTemplate(_ context.Context, actor planningmodel.Actor, project, parent, template string, input planningbiz.ApplyTaskTemplateInput) (planningbiz.ApplyTaskTemplateResult, error) {
	s.actor, s.project, s.parent, s.template, s.application = planningActorPrincipal(actor), project, parent, template, input
	return planningbiz.ApplyTaskTemplateResult{Items: []workitemmodel.Record{}}, nil
}

func (s *viewsAndTemplatesTestStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *viewsAndTemplatesTestStore) CreateWorkItem(_ context.Context, actor workitembiz.Actor, project string, input workitembiz.CreateWorkItemInput, _ string) (workitembiz.Record, error) {
	s.actor, s.project, s.creation = workItemActorPrincipal(actor), project, input
	return workitembiz.Record{ID: httpTestRecordID, TaskTemplateApplication: &workitemdata.CreatedTaskTemplateApplication{
		TemplateID: "pack-a", TaskIDs: []string{"child-a"},
	}}, nil
}

func TestSavedViewRequests(t *testing.T) {
	data := &viewsAndTemplatesTestStore{}
	server := signedInTestServer(t, data)
	const views = "/open/v1/projects/project-a/views"
	res := httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, views, nil))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` {
		t.Fatalf("view list got %d: %s", res.Code, res.Body)
	}
	for _, body := range []string{
		`{"name":"My view","mode":"list","visibility":"private"}`,
		`{"name":"My view","mode":"list","visibility":"private","revision":1}`,
		`{"name":"My view","mode":"list","visibility":"private","revision":"` + savedViewSettingsRevisionFixture + `","ownerId":"another-member"}`,
		`{"name":"My view","mode":"list","visibility":"private","revision":"` + savedViewSettingsRevisionFixture + `","businessLineFilter":{"lineIds":["local"],"LineIds":["other"]}}`,
		`{"name":"My view","mode":"list","visibility":"private","revision":"` + savedViewSettingsRevisionFixture + `","businessLineFilter":{"routingKeys":null}}`,
		`{"name":"My view","mode":"list","visibility":"private","revision":"` + savedViewSettingsRevisionFixture + `","busine\u017fsLineFilter":{"includeUnassigned":true}}`,
	} {
		req := httptest.NewRequest(http.MethodPut, views+"/view-a", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || data.viewID != "" {
			t.Fatalf("invalid saved view update got %d: %s", res.Code, res.Body)
		}
	}
	req := httptest.NewRequest(http.MethodPut, views+"/view-a", strings.NewReader(
		`{"name":"My view","mode":"metrics","visibility":"private","revision":"`+savedViewSettingsRevisionFixture+`","columns":[],"businessLineFilter":{"lineIds":["studio"],"includeDescendants":true,"includeUnassigned":true}}`))
	req.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || data.actor.MemberID != "member" || data.project != "project-a" ||
		data.viewID != "view-a" || data.settingsRevision != savedViewSettingsRevisionFixture || data.view.Mode != "metrics" || data.view.Columns == nil || data.view.BusinessLineFilter == nil ||
		len(data.view.BusinessLineFilter.LineIDs) != 1 || data.view.BusinessLineFilter.LineIDs[0] != "studio" ||
		!data.view.BusinessLineFilter.IncludeDescendants || !data.view.BusinessLineFilter.IncludeUnassigned {
		t.Fatalf("saved view update got %d: %s, query: %+v", res.Code, res.Body, data)
	}
	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodDelete, views+"/view-a?revision="+testViewLifecycleRevision, nil))
	if res.Code != http.StatusNoContent || data.viewRevision != testViewLifecycleRevision || res.Body.Len() != 0 {
		t.Fatalf("saved view delete got %d: %s", res.Code, res.Body)
	}
}

func TestSavedViewFormulaSettingsTransport(t *testing.T) {
	const path = "/open/v1/projects/project-a/views"
	const base = `{"name":"Review","mode":"list","visibility":"shared"`
	const formulaSort = `"formulaSort":{"fieldId":"score","direction":"desc"}`
	const filter = `"filter":{"all":[{"fieldId":"score","operator":"gte","value":9007199254740993}]}`
	data := &viewsAndTemplatesTestStore{}
	server := signedInTestServer(t, data)
	send := func(method, url, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}
	for _, invalid := range []string{
		base + `,` + filter + `}`,
		base + `,` + formulaSort + `}`,
		base + `,"typeId":"","formulaSort":{"fieldId":"score","direction":"desc"}}`,
		base + `,"typeId":"issue","filter":{"all":[{"fieldId":"score","FieldId":"other","operator":"is_set"}]}}`,
		base + `,"typeId":"issue","filter":{"unknown":true}}`,
		base + `,"typeId":"issue","filter":null}`,
		base + `,"typeId":"issue","formulaSort":null}`,
		base + `,"typeId":"issue","formulaSort":{"fieldId":"score","direction":"bad"}}`,
	} {
		res := send(http.MethodPost, path, invalid)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_json"`) || data.viewID != "" {
			t.Fatalf("malformed saved settings got HTTP %d %s", res.Code, res.Body)
		}
	}
	typedView := base + `,"typeId":"issue","descending":true,` + formulaSort + `,` + filter + `}`
	created := send(http.MethodPost, path, typedView)
	if created.Code != http.StatusCreated || data.actor.MemberID != "member" || data.project != "project-a" || !data.view.Descending ||
		data.view.FormulaSort == nil || data.view.FormulaSort.FieldID != "score" || data.view.FormulaSort.Direction != "desc" ||
		data.view.Filter == nil || len(data.view.Filter.All) != 1 || string(data.view.Filter.All[0].Value) != "9007199254740993" {
		t.Fatalf("saved view did not preserve structured settings: HTTP %d %s input=%+v", created.Code, created.Body, data.view)
	}
	listed := send(http.MethodGet, path, "")
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), `"formulaSort"`) || !strings.Contains(listed.Body.String(), `"filter"`) {
		t.Fatalf("saved view list dropped structured settings: HTTP %d %s", listed.Code, listed.Body)
	}
	updated := send(http.MethodPut, path+"/view-a", base+`,"typeId":"issue","revision":"`+savedViewSettingsRevisionFixture+`","descending":true}`)
	if updated.Code != http.StatusOK || data.view.Filter != nil || data.view.FormulaSort != nil || !data.view.Descending ||
		strings.Contains(updated.Body.String(), `"formulaSort"`) || strings.Contains(updated.Body.String(), `"filter"`) {
		t.Fatalf("replacement did not clear omitted settings: HTTP %d %s input=%+v", updated.Code, updated.Body, data.view)
	}
}

func TestApplyTaskTemplateCommandPath(t *testing.T) {
	data := &viewsAndTemplatesTestStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project-a/records/" + httpTestRecordID + "/task-templates/template-a:apply"
	for _, revision := range []string{"0", "-1", "null"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"expectedConfigRevision":`+revision+`}`))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || data.template != "" {
			t.Fatalf("invalid expected config revision %s got %d: %s", revision, res.Code, res.Body)
		}
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(
		`{"anchorDate":"2026-12-01","assigneeIds":["member"],"expectedConfigRevision":7}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` ||
		data.project != "project-a" || data.parent != httpTestRecordID || data.template != "template-a" ||
		data.application.AnchorDate != "2026-12-01" || len(data.application.AssigneeIDs) != 1 ||
		data.application.ExpectedConfigRevision == nil || *data.application.ExpectedConfigRevision != 7 ||
		data.actor.MemberID != "member" {
		t.Fatalf("template command got %d: %s, query: %+v", res.Code, res.Body, data)
	}
}

func TestTaskTemplatesListIncludesConfigRevision(t *testing.T) {
	data := &viewsAndTemplatesTestStore{}
	server := signedInTestServer(t, data)
	res := httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/project-a/task-templates", nil))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[],"configRevision":7}` ||
		data.project != "project-a" || data.actor.MemberID != "member" {
		t.Fatalf("template catalog got %d: %s, query: %+v", res.Code, res.Body, data)
	}
}

func TestTaskTemplateHTTPApplicationAndInstanceValues(t *testing.T) {
	data := &viewsAndTemplatesTestStore{}
	server := testServer(t, data)
	const project = "/open/v1/projects/project-a"
	for _, tc := range []struct {
		method string
		path   string
		body   string
		status int
		match  string
	}{
		{http.MethodGet, project + "/task-templates", "", 200, `"configRevision":7`},
		{http.MethodPost, project + "/records/" + httpTestRecordID + "/task-templates/pack-a:apply", `{"itemValues":{"proof":{"files":["upload-a"],"files":["upload-b"]}}}`, 400, `"invalid_json"`},
		{http.MethodPost, project + "/records", `{"title":"Proof","typeId":"request","taskTemplate":{"itemValues":null}}`, 400, `"invalid_json"`},
		{http.MethodPost, project + "/records/" + httpTestRecordID + "/task-templates/pack-a:apply", `{"itemValues":{"proof":{"files":["upload-a"]}}}`, 200, `"items":[]`},
		{http.MethodPost, project + "/records", `{"title":"Proof","typeId":"request","taskTemplate":{"id":"pack-a","itemValues":{"proof":{"files":["upload-b"]}}}}`, 201, `"taskTemplateApplication":{"templateId":"pack-a","taskIds":["child-a"]}`},
	} {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		if tc.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.match) || data.actor.InstallationID != "installation" {
			t.Fatalf("%s %s returned %d: %s", tc.method, tc.path, response.Code, response.Body)
		}
	}
	if string(data.application.ItemValues["proof"]["files"]) != `["upload-a"]` || data.creation.TaskTemplate == nil ||
		data.creation.TaskTemplate.ID != "pack-a" || string(data.creation.TaskTemplate.ItemValues["proof"]["files"]) != `["upload-b"]` {
		t.Fatalf("task template inputs not passed to store: %+v, %+v", data.application, data.creation)
	}
}

func TestCreateRecordTaskTemplateExpectedSelection(t *testing.T) {
	data := &viewsAndTemplatesTestStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project-a/records"
	for _, tc := range []struct {
		value  string
		status int
		want   string
	}{
		{`null`, http.StatusBadRequest, ""},
		{`"first","ExpectedTemplateId":"second"`, http.StatusBadRequest, ""},
		{`42`, http.StatusBadRequest, ""},
		{`""`, http.StatusCreated, ""},
		{`"pack-a"`, http.StatusCreated, "pack-a"},
	} {
		data.creation = workitembiz.CreateWorkItemInput{}
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(
			`{"title":"Parent","typeId":"request","taskTemplate":{"expectedTemplateId":`+tc.value+`}}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("expected selection %s returned %d: %s", tc.value, response.Code, response.Body)
		}
		selection := data.creation.TaskTemplate
		if tc.status == http.StatusBadRequest && selection != nil {
			t.Fatalf("invalid expected selection reached the store: %+v", selection)
		}
		if tc.status == http.StatusCreated && (selection == nil || selection.ExpectedTemplateID == nil ||
			*selection.ExpectedTemplateID != tc.want || selection.ID != "") {
			t.Fatalf("expected selection %s was not passed to the store: %+v", tc.value, selection)
		}
	}
}

func TestTaskTemplateBusinessLineDirectoryRevisionTransport(t *testing.T) {
	const project = "/open/v1/projects/project-a"
	const apply = project + "/records/" + httpTestRecordID + "/task-templates/template-a:apply"
	const create = project + "/records"
	for _, tc := range []struct {
		value  string
		status int
		want   int64
	}{
		{`null`, http.StatusBadRequest, -1},
		{`"2"`, http.StatusBadRequest, -1},
		{`1.5`, http.StatusBadRequest, -1},
		{`-1`, http.StatusBadRequest, -1},
		{`2,"ExpectedBusinessLineDirectoryRevision":0`, http.StatusBadRequest, -1},
		{`2,"expectedBusine\u017fsLineDirectoryRevision":0`, http.StatusBadRequest, -1},
		{`0`, http.StatusOK, 0},
		{`2`, http.StatusOK, 2},
	} {
		t.Run(tc.value, func(t *testing.T) {
			data := &viewsAndTemplatesTestStore{}
			server := signedInTestServer(t, data)
			command := `{"expectedBusinessLineDirectoryRevision":` + tc.value + `}`
			response := serveBusinessLineRequest(server, http.MethodPost, apply, "", command)
			if response.Code != tc.status {
				t.Fatalf("apply revision returned %d: %s", response.Code, response.Body)
			}
			response = serveBusinessLineRequest(server, http.MethodPost, create, "", `{"title":"Parent","typeId":"request","taskTemplate":`+command+`}`)
			if tc.status == http.StatusBadRequest {
				if response.Code != http.StatusBadRequest || data.template != "" || data.creation.TaskTemplate != nil {
					t.Fatalf("invalid revision reached storage: %d %s %+v", response.Code, response.Body, data)
				}
				return
			}
			if response.Code != http.StatusCreated || data.creation.TaskTemplate == nil {
				t.Fatalf("create revision returned %d: %s", response.Code, response.Body)
			}
			for _, revision := range []*int64{data.application.ExpectedBusinessLineDirectoryRevision, data.creation.TaskTemplate.ExpectedBusinessLineDirectoryRevision} {
				if revision == nil || *revision != tc.want {
					t.Fatalf("directory revision was lost: %+v %+v", data.application, data.creation.TaskTemplate)
				}
			}
		})
	}
}
