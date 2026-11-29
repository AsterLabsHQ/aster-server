package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestFieldHelpLinksConfigurationRoutes(t *testing.T) {
	const parentLinks = `"helpLinks":[{"label":"填写指南","url":"https://docs.example.test/guide"},{"label":"参考样例","url":"http://docs.example.test/example"}]`
	const childLinks = `"helpLinks":[{"label":"子字段指南","url":"https://docs.example.test/child"}]`
	const fields = `[{"id":"assets","key":"assets","name":"资产","kind":"compound",` + parentLinks +
		`,"children":[{"id":"path","name":"素材路径","kind":"text",` + childLinks + `}]}]`
	definition := func(fields string) string {
		return `{"revision":1,"types":[],"fields":` + fields + `,"roles":[],"relations":[],"workflows":[],"forms":[]}`
	}
	malformed := []string{
		strings.Replace(fields, parentLinks, `"helpLinks":null`, 1),
		strings.Replace(fields, parentLinks, `"helpLinks":[null]`, 1),
		strings.Replace(fields, parentLinks, `"helpLinks":[{"label":"Guide"}]`, 1),
		strings.Replace(fields, parentLinks, `"helpLinks":[{"label":"Guide","url":1}]`, 1),
		strings.Replace(fields, parentLinks, `"helpLinks":[{"label":"Guide","url":"https://example.test","unknown":true}]`, 1),
		strings.Replace(fields, parentLinks, `"helpLinks":[],"HelpLinks":[]`, 1),
		strings.Replace(fields, "填写指南", "\xff", 1),
		strings.Replace(fields, childLinks, `"helpLinks":[{"label":"Guide","url":null}]`, 1),
		strings.Replace(fields, childLinks, `"helpLinks":[{"label":"Guide","Label":"Other","url":"https://example.test"}]`, 1),
		strings.Replace(fields, childLinks, `"HelpLinks":[]`, 1),
	}
	type transportedLinks struct {
		parent, child []store.FieldHelpLink
	}
	space := &spaceTestStore{}
	template := &projectTemplateTestStore{}
	project := &projectDefinitionDraftHTTPStore{}
	direct := &configurationTestStore{}
	spaceLinks := func(config *store.SpaceConfiguration) transportedLinks {
		if config == nil || len(config.Fields) != 1 || len(config.Fields[0].Children) != 1 {
			return transportedLinks{}
		}
		field := config.Fields[0]
		return transportedLinks{field.HelpLinks, field.Children[0].HelpLinks}
	}
	for _, route := range []struct {
		name, path string
		store      Store
		body       func(string) string
		received   func() transportedLinks
	}{
		{"space", "/open/v1/spaces/sp/configuration/draft", space, definition,
			func() transportedLinks { return spaceLinks(&space.draft) }},
		{"template", "/open/v1/templates/tpl/draft", template, func(fields string) string {
			return `{"draftRevision":1,"name":"制作","spaceConfiguration":` + definition(fields) + `}`
		}, func() transportedLinks { return spaceLinks(template.draft.SpaceConfiguration) }},
		{"project definition", "/open/v1/projects/allowed/definition-draft", project, func(fields string) string {
			return `{"revision":0,"baseProjectRevision":4,"configuration":` + definition(fields) + `}`
		}, func() transportedLinks { return spaceLinks(&project.save.Configuration) }},
		{"direct project configuration", "/open/v1/projects/allowed/configuration", direct, func(fields string) string {
			return `{"revision":2,"relations":[],"types":[{"id":"asset","key":"asset","name":"资产","fields":` + fields + `}]}`
		}, func() transportedLinks {
			if len(direct.published.Types) != 1 || len(direct.published.Types[0].Fields) != 1 || len(direct.published.Types[0].Fields[0].Children) != 1 {
				return transportedLinks{}
			}
			field := direct.published.Types[0].Fields[0]
			return transportedLinks{field.HelpLinks, field.Children[0].HelpLinks}
		}},
	} {
		t.Run(route.name, func(t *testing.T) {
			server := signedInTestServer(t, route.store)
			for _, invalid := range malformed {
				response := serveBusinessLineRequest(server, http.MethodPut, route.path, "", route.body(invalid))
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_json"`) {
					t.Fatalf("malformed help links reached the configuration route: input=%s response=%d %s", invalid, response.Code, response.Body)
				}
			}
			response := serveBusinessLineRequest(server, http.MethodPut, route.path, "", route.body(fields))
			if response.Code != http.StatusOK {
				t.Fatalf("valid help links returned %d: %s", response.Code, response.Body)
			}
			received := route.received()
			if !slices.Equal(received.parent, []store.FieldHelpLink{
				{Label: "填写指南", URL: "https://docs.example.test/guide"}, {Label: "参考样例", URL: "http://docs.example.test/example"},
			}) || !slices.Equal(received.child, []store.FieldHelpLink{{Label: "子字段指南", URL: "https://docs.example.test/child"}}) {
				t.Fatalf("help link values or order changed in transport: %+v", received)
			}
		})
	}
}
