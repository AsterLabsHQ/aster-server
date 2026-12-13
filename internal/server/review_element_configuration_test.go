package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProjectReviewElementLibraryDraftTransport(t *testing.T) {
	const ref = `{"id":"verify","elementKey":"checklist","overrides":{"requireCompletion":false,"conditions":[]}}`
	const inline = `{"id":"summary","targetTypeId":"review","title":"Summary"}`
	const library = `[{"key":"checklist","targetTypeId":"review","title":"Checklist","requireCompletion":true,"conditions":[{"fieldId":"urgent","equals":true}],"trimmable":true}]`
	data := &projectDefinitionDraftHTTPStore{}
	server := testServer(t, data)
	save := func(elements, binding string) *httptest.ResponseRecorder {
		t.Helper()
		body := `{"revision":0,"baseProjectRevision":4,"configuration":{"types":[],"fields":[],"roles":[],"relations":[],"forms":[],"reviewElements":` + elements +
			`,"nodeResources":[{"id":"resource","key":"resource","name":"Resource","roleIds":[],"planDeliverables":{"generate":[{"id":"shared","elementKey":"checklist"}]}}],"workflows":[{"id":"flow","nodeFlow":{"nodes":[{"id":"review","planDeliverables":{"generate":[` +
			binding + `,` + inline + `]}}]}}]}}`
		request := httptest.NewRequest(http.MethodPut, "/open/v1/projects/allowed/definition-draft", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+testToken)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	for _, test := range []struct{ name, elements, binding string }{
		{"inline properties on a reference", library, `{"id":"verify","elementKey":"checklist","requireCompletion":false}`},
		{"overrides without reference", library, `{"id":"verify","overrides":{}}`},
		{"unrecognized override", library, `{"id":"verify","elementKey":"checklist","overrides":{"workflowId":"flow"}}`},
		{"mis-cased override", library, `{"id":"verify","elementKey":"checklist","overrides":{"RequireCompletion":false}}`},
		{"null override", library, `{"id":"verify","elementKey":"checklist","overrides":{"conditions":null}}`},
		{"inline trimming", library, `{"id":"verify","targetTypeId":"review","title":"Checklist","trimmable":false}`},
		{"empty reference key", library, `{"id":"verify","elementKey":""}`},
		{"missing binding identifier", library, `{"elementKey":"checklist"}`},
		{"wrong library shape", `{}`, ref},
		{"unknown library property", `[{"key":"checklist","targetTypeId":"review","title":"Checklist","id":"obsolete"}]`, ref},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := save(test.elements, test.binding)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_json"`) {
				t.Fatalf("malformed review elements returned %d: %s", response.Code, response.Body)
			}
		})
	}
	if data.saves != 0 {
		t.Fatal("malformed review elements reached storage")
	}
	result := save(library, ref)
	if result.Code != http.StatusOK || data.saves != 1 {
		t.Fatalf("valid review elements returned %d: %s", result.Code, result.Body)
	}
	config := data.save.Configuration
	if len(config.ReviewElements) != 1 || config.ReviewElements[0].Key != "checklist" ||
		!config.ReviewElements[0].Trimmable || len(config.ReviewElements[0].Conditions) != 1 {
		t.Fatalf("review element library was lost: %+v", config.ReviewElements)
	}
	entries := config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate
	if len(entries) != 2 || entries[0].ElementKey != "checklist" || entries[0].TargetTypeID != "" || entries[1].TargetTypeID != "review" ||
		config.NodeResources[0].PlanDeliverables.Generate[0].ElementKey != "checklist" {
		t.Fatalf("inline and referenced bindings were lost: %+v / %+v", entries, config.NodeResources)
	}
	overrides := entries[0].Overrides
	if overrides == nil || overrides.RequireCompletion == nil || *overrides.RequireCompletion ||
		overrides.Conditions == nil || len(*overrides.Conditions) != 0 {
		t.Fatalf("explicit overrides were lost: %+v", overrides)
	}
	for _, value := range []string{`"requireCompletion":false`, `"conditions":[]`, `"elementKey":"checklist"`} {
		if !strings.Contains(result.Body.String(), value) {
			t.Fatalf("draft response lost %s: %s", value, result.Body)
		}
	}
}

func TestProjectReviewElementTemplateTransport(t *testing.T) {
	const path = "/open/v1/templates/configured/draft"
	data := &projectTemplateTestStore{}
	server := signedInTestServer(t, data)
	for _, test := range []struct {
		definition string
		status     int
	}{
		{`{"ReviewElements":[]}`, http.StatusBadRequest},
		{`{"types":[{"planDeliverables":{"generate":[{"id":"verify","elementKey":"checklist"}]}}]}`, http.StatusBadRequest},
		{`{"nodeResources":[{"planDeliverables":{"relations":[]}}]}`, http.StatusBadRequest},
		{`{"reviewElements":[{"key":"checklist","targetTypeId":"review","title":"Checklist"}],"nodeResources":[{"planDeliverables":{"generate":[{"id":"verify","elementKey":"checklist"}]}}]}`, http.StatusOK},
	} {
		payload := `{"name":"Configured","draftRevision":1,"definition":` + test.definition + `}`
		result := serveBusinessLineRequest(server, http.MethodPut, path, "", payload)
		if result.Code != test.status || test.status == http.StatusBadRequest && data.draft.Definition != nil {
			t.Fatalf("template definition %s returned %d: %s", test.definition, result.Code, result.Body)
		}
	}
	definition := data.draft.Definition
	if definition == nil || len(definition.ReviewElements) != 1 ||
		definition.NodeResources[0].PlanDeliverables.Generate[0].ElementKey != definition.ReviewElements[0].Key {
		t.Fatalf("review element reference was lost: %+v", definition)
	}
}

func TestReviewElementTemplateImportRenameTransport(t *testing.T) {
	const options = `{"selections":[{"kind":"reviewElement","id":"checklist"}],"renames":[`
	for _, test := range []struct {
		rename string
		valid  bool
	}{
		{`{"kind":"reviewElement","id":"checklist","targetName":"Copy"}`, false},
		{`{"kind":"reviewElement","id":"checklist","targetName":"Copy","targetKey":"copy"}`, true},
	} {
		if err := (service{}).definitionHandler().ValidateTemplateImportJSON(json.RawMessage(options+test.rename+`]}`), false); (err == nil) != test.valid {
			t.Fatalf("rename %s returned %v, want accepted=%t", test.rename, err, test.valid)
		}
	}
}
