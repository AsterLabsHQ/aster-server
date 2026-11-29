package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRelatedViewNameTemplateConfigurationRoutes(t *testing.T) {
	const mixedTemplate = `"nameTemplate":[{"recordTitle":true},{"text":" · "},{"fieldId":"episode"},{"text":" 　"}]`
	const unset = ""
	definition := func(template string) string {
		if template != unset {
			template = "," + template
		}
		return `{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"workflows":[],"forms":[` +
			`{"id":"asset-detail","key":"asset-detail","name":"资产详情","typeId":"asset","context":"detail","fields":[],"detailLayout":{"tabs":[` +
			`{"id":"deliveries","name":"交付","groups":[],"relatedViews":[{"id":"delivery","name":"交付清单","sources":[` +
			`{"id":"tasks","name":"制作任务","typeId":"task"}],"columns":[{"kind":"title"}]` + template + `}]}]}}]}`
	}
	malformed := []string{
		`"nameTemplate":null`,
		`"nameTemplate":[]`,
		`"nameTemplate":[{"text":"说明"}]`,
		`"nameTemplate":[{"recordTitle":false}]`,
		`"nameTemplate":[{"recordTitle":"true"}]`,
		`"nameTemplate":[{"recordTitle":true},{"title":true}]`,
		`"nameTemplate":[{"recordTitle":true},{"text":4}]`,
		`"nameTemplate":[{"recordTitle":true},{"text":"说明","fieldId":"episode"}]`,
		`"nameTemplate":[{"recordTitle":true},{"text":"说明","Text":"其他"}]`,
		`"nameTemplate":[{"recordTitle":true},{"text":null}]`,
		`"nameTemplate":[{"fieldId":"invalid field"}]`,
		`"NameTemplate":[{"recordTitle":true}]`,
		`"nameTemplate":[{"recordTitle":true}]` + `,"NameTemplate":[{"fieldId":"episode"}]`,
		`"nameTemplate":[` + strings.Repeat(`{"recordTitle":true},`, 12) + `{"recordTitle":true}]`,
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
		{"space", "/open/v1/spaces/sp/configuration/draft", space, definition,
			func() *store.SpaceConfiguration { return &space.draft }},
		{"template", "/open/v1/templates/tpl/draft", template, func(parts string) string {
			return `{"name":"制作","draftRevision":1,"spaceConfiguration":` + definition(parts) + `}`
		}, func() *store.SpaceConfiguration { return template.draft.SpaceConfiguration }},
		{"project definition", "/open/v1/projects/allowed/definition-draft", project, func(parts string) string {
			return `{"revision":0,"baseProjectRevision":4,"configuration":` + definition(parts) + `}`
		}, func() *store.SpaceConfiguration { return &project.save.Configuration }},
	} {
		t.Run(route.name, func(t *testing.T) {
			server := signedInTestServer(t, route.data)
			for _, bad := range malformed {
				response := serveBusinessLineRequest(server, http.MethodPut, route.path, "", route.body(bad))
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_json"`) {
					t.Fatalf("malformed name template %s returned %d: %s", bad, response.Code, response.Body)
				}
			}
			want := []store.SpaceRelatedViewNamePart{{RecordTitle: true}, {Text: " · "}, {FieldID: "episode"}, {Text: " 　"}}
			for _, scenario := range []struct {
				parts string
				want  []store.SpaceRelatedViewNamePart
			}{{mixedTemplate, want}, {unset, nil}} {
				response := serveBusinessLineRequest(server, http.MethodPut, route.path, "", route.body(scenario.parts))
				if response.Code != http.StatusOK {
					t.Fatalf("valid name template %s returned %d: %s", scenario.parts, response.Code, response.Body)
				}
				config := route.saved()
				if config == nil || len(config.Forms) != 1 {
					t.Fatalf("related view definition did not reach storage: %+v", config)
				}
				view := config.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
				if view.Name != "交付清单" || !slices.Equal(view.NameTemplate, scenario.want) {
					t.Fatalf("name fallback, name parts or literal spacing changed in transport: %+v", view)
				}
			}
		})
	}
}
