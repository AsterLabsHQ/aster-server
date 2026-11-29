package api

import (
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRelatedViewSourceAnchorFilterConfigurationRoutes(t *testing.T) {
	const localLeaf = `{"fieldId":"task-episode","operator":"eq","anchorFieldId":"asset-episode"}`
	const peerLeaf = `{"fieldKey":"delivery-episode","fieldKind":"number","operator":"eq","anchorFieldId":"asset-episode"}`
	definition := func(local, peer string, defaultOperations string) string {
		if defaultOperations != "" {
			defaultOperations = `,"defaultOperations":` + defaultOperations
		}
		return `{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"workflows":[],"forms":[` +
			`{"id":"asset-detail","key":"asset-detail","name":"资产详情","typeId":"asset","context":"detail","fields":[],"detailLayout":{"tabs":[` +
			`{"id":"deliveries","name":"交付物","groups":[],"relatedViews":[{"id":"deliveries","name":"交付物","columns":[{"kind":"title"}],"sources":[` +
			`{"id":"local","name":"本地任务","relationId":"asset-tasks","direction":"outbound","filter":` + local + `},` +
			`{"id":"peer","name":"对端交付","crossSpaceFieldId":"delivery-slot","crossSpaceFilter":` + peer + `}` +
			`]` + defaultOperations + `}]}]}}]}`
	}
	valid := definition(
		`{"all":[`+localLeaf+`,{"fieldId":"reviewed","operator":"is_set"}]}`,
		`{"any":[`+peerLeaf+`,{"fieldKey":"priority","fieldKind":"select","operator":"eq","value":"优先"}]}`, "")
	malformed := []string{
		definition(strings.Replace(localLeaf, `"anchorFieldId"`, `"value":1,"anchorFieldId"`, 1), peerLeaf, ""),
		definition(strings.Replace(localLeaf, `"eq"`, `"ne"`, 1), peerLeaf, ""),
		definition(strings.Replace(localLeaf, `"anchorFieldId"`, `"AnchorFieldId"`, 1), peerLeaf, ""),
		definition(`{"all":[`+localLeaf+`],"anchorFieldId":"asset-episode"}`, peerLeaf, ""),
		definition(localLeaf, strings.Replace(peerLeaf, `"number"`, `"select"`, 1), ""),
		definition(localLeaf, strings.Replace(peerLeaf, `"asset-episode"`, `null`, 1), ""),
		definition(localLeaf, strings.Replace(peerLeaf, `"anchorFieldId"`, `"anchorFieldId":"other","AnchorFieldId"`, 1), ""),
		definition(localLeaf, peerLeaf, `{"filter":`+localLeaf+`}`),
	}
	space := &spaceTestStore{}
	template := &projectTemplateTestStore{}
	project := &projectDefinitionDraftHTTPStore{}
	for _, route := range []struct {
		name, path string
		data       Store
		body       func(string) string
		saved      func() *store.SpaceConfiguration
	}{
		{"space", "/open/v1/spaces/sp/configuration/draft", space, func(value string) string { return value },
			func() *store.SpaceConfiguration { return &space.draft }},
		{"template", "/open/v1/templates/tpl/draft", template, func(value string) string {
			return `{"draftRevision":1,"name":"制作","spaceConfiguration":` + value + `}`
		}, func() *store.SpaceConfiguration { return template.draft.SpaceConfiguration }},
		{"project definition", "/open/v1/projects/allowed/definition-draft", project, func(value string) string {
			return `{"revision":0,"baseProjectRevision":4,"configuration":` + value + `}`
		}, func() *store.SpaceConfiguration { return &project.save.Configuration }},
	} {
		t.Run(route.name, func(t *testing.T) {
			server := signedInTestServer(t, route.data)
			for _, invalid := range malformed {
				response := serveBusinessLineRequest(server, http.MethodPut, route.path, "", route.body(invalid))
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_json"`) {
					t.Fatalf("invalid source operand returned %d: %s", response.Code, response.Body)
				}
			}
			response := serveBusinessLineRequest(server, http.MethodPut, route.path, "", route.body(valid))
			if response.Code != http.StatusOK {
				t.Fatalf("valid source operand returned %d: %s", response.Code, response.Body)
			}
			definition := route.saved()
			if definition == nil || len(definition.Forms) != 1 {
				t.Fatalf("missing authored source definition: %+v", definition)
			}
			sources := definition.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].Sources
			if sources[0].Filter.All[0].AnchorFieldID != "asset-episode" || sources[0].Filter.All[0].Value != nil ||
				sources[1].CrossSpaceFilter.Any[0].AnchorFieldID != "asset-episode" || sources[1].CrossSpaceFilter.Any[0].Value != nil ||
				string(sources[1].CrossSpaceFilter.Any[1].Value) != `"优先"` {
				t.Fatalf("authoring transport changed dynamic or literal operands: %+v", sources)
			}
		})
	}
}

func TestAnchorFilterRejectedOutsideRelatedViewSource(t *testing.T) {
	const local = `{"any":[{"fieldId":"episode","operator":"eq","anchorFieldId":"asset-episode"}]}`
	const peer = `{"all":[{"fieldKey":"episode","fieldKind":"number","operator":"eq","anchorFieldId":"asset-episode"}]}`
	const relatedView = "/open/v1/projects/project-a/records/" + httpTestRecordID + "/related-views/deliveries"
	server := signedInTestServer(t, &configurationTestStore{})
	for _, route := range []struct{ method, path, body string }{
		{http.MethodPost, "/open/v1/projects/project-a/records:query", `{"filter":` + local + `}`},
		{http.MethodPost, "/open/v1/records:query", `{"projects":[{"projectId":"project-a"}],"shared":{"filter":` + peer + `}}`},
		{http.MethodPost, "/open/v1/panorama-views/panorama-a/records:query", `{"filter":` + local + `}`},
		{http.MethodPost, relatedView + ":query", `{"filter":` + local + `}`},
		{http.MethodPut, relatedView + "/settings",
			`{"expectedConfigRevision":1,"expectedFormId":"asset-detail","expectedRevision":0,"operations":{"filter":` + local + `}}`},
	} {
		response := serveBusinessLineRequest(server, route.method, route.path, "", route.body)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_json"`) {
			t.Fatalf("%s %s accepted an operand outside authored source filters: %d %s", route.method, route.path, response.Code, response.Body)
		}
	}
}
