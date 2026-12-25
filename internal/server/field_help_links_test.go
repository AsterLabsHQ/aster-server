package server

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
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
		parent, child []configmodel.FieldHelpLink
	}
	template := &projectTemplateTestStore{}
	project := &projectDefinitionDraftHTTPStore{}
	spaceLinks := func(config *configmodel.ProjectDefinition) transportedLinks {
		if config == nil || len(config.Fields) != 1 || len(config.Fields[0].Children) != 1 {
			return transportedLinks{}
		}
		field := config.Fields[0]
		return transportedLinks{field.HelpLinks, field.Children[0].HelpLinks}
	}
	for _, route := range []struct {
		name, path string
		store      any
		body       func(string) string
		received   func() transportedLinks
	}{
		{"template", "/open/v1/templates/tpl/draft", template, func(fields string) string {
			return `{"draftRevision":1,"name":"制作","definition":` + definition(fields) + `}`
		}, func() transportedLinks { return spaceLinks(template.draft.Definition) }},
		{"project definition", "/open/v1/projects/allowed/definition-draft", project, func(fields string) string {
			return `{"revision":0,"baseProjectRevision":4,"configuration":` + definition(fields) + `}`
		}, func() transportedLinks { return spaceLinks(&project.save.Configuration) }},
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
			if !slices.Equal(received.parent, []configmodel.FieldHelpLink{
				{Label: "填写指南", URL: "https://docs.example.test/guide"}, {Label: "参考样例", URL: "http://docs.example.test/example"},
			}) || !slices.Equal(received.child, []configmodel.FieldHelpLink{{Label: "子字段指南", URL: "https://docs.example.test/child"}}) {
				t.Fatalf("help link values or order changed in transport: %+v", received)
			}
		})
	}
}

func TestFieldOptionsNumberFormatAndCompletionTipsTransport(t *testing.T) {
	const validDef = `{"revision":1,"types":[],"fields":[` +
		`{"id":"cat","key":"cat","name":"分类","kind":"select","options":[{"id":"root","label":"根"},{"id":"leaf","label":"叶","parentId":"root","disabled":true}]},` +
		`{"id":"amount","key":"amount","name":"金额","kind":"number","numberFormat":{"decimals":2,"grouping":true,"style":"plain","unit":"元"}},` +
		`{"id":"items","key":"items","name":"明细","kind":"compound","children":[` +
		`{"id":"sub","name":"子项","kind":"select","options":[{"id":"s1","label":"A","disabled":false},{"id":"s2","label":"B","parentId":"s1"}]},` +
		`{"id":"qty","name":"数量","kind":"number","numberFormat":{"decimals":0,"grouping":false,"style":"percent","unit":"%"}}]}],` +
		`"roles":[],"relations":[],"workflows":[{"id":"wf","key":"wf","name":"节点流","nodeFlow":{"nodes":[{"id":"n1","name":"复核","completionTips":"完成后不可撤回"}]}}],"forms":[]}`

	malformed := []string{
		strings.Replace(validDef, `"disabled":true`, `"disabled":"true"`, 1),
		strings.Replace(validDef, `"disabled":true`, `"disabled":null`, 1),
		strings.Replace(validDef, `"disabled":true`, `"Disabled":true`, 1),
		strings.Replace(validDef, `"parentId":"root"`, `"parentId":123`, 1),
		strings.Replace(validDef, `"parentId":"root"`, `"parentId":null`, 1),
		strings.Replace(validDef, `"parentId":"root"`, `"ParentId":"root"`, 1),
		strings.Replace(validDef, `"numberFormat":{"decimals":2,"grouping":true,"style":"plain","unit":"元"}`, `"numberFormat":null`, 1),
		strings.Replace(validDef, `"decimals":2`, `"decimals":"2"`, 1),
		strings.Replace(validDef, `"decimals":2`, `"decimals":1.5`, 1),
		strings.Replace(validDef, `"grouping":true`, `"grouping":"true"`, 1),
		strings.Replace(validDef, `"style":"plain"`, `"style":1`, 1),
		strings.Replace(validDef, `"unit":"元"`, `"unit":null`, 1),
		strings.Replace(validDef, `"unit":"元"`, `"unit":"元","extra":true`, 1),
		strings.Replace(validDef, `"unit":"%"`, `"Unit":"%"`, 1),
		strings.Replace(validDef, `"completionTips":"完成后不可撤回"`, `"completionTips":null`, 1),
		strings.Replace(validDef, `"completionTips":"完成后不可撤回"`, `"completionTips":123`, 1),
		strings.Replace(validDef, `"completionTips":"完成后不可撤回"`, `"CompletionTips":"x"`, 1),
	}

	template := &projectTemplateTestStore{}
	project := &projectDefinitionDraftHTTPStore{}
	for _, route := range []struct {
		name, path string
		store      any
		body       func(string) string
		received   func() *configmodel.ProjectDefinition
	}{
		{"template", "/open/v1/templates/tpl/draft", template, func(def string) string {
			return `{"draftRevision":1,"name":"制作","definition":` + def + `}`
		}, func() *configmodel.ProjectDefinition { return template.draft.Definition }},
		{"project definition", "/open/v1/projects/allowed/definition-draft", project, func(def string) string {
			return `{"revision":0,"baseProjectRevision":4,"configuration":` + def + `}`
		}, func() *configmodel.ProjectDefinition { return &project.save.Configuration }},
	} {
		t.Run(route.name, func(t *testing.T) {
			server := signedInTestServer(t, route.store)
			for _, bad := range malformed {
				response := serveBusinessLineRequest(server, http.MethodPut, route.path, "", route.body(bad))
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_json"`) {
					t.Fatalf("malformed payload reached domain: input=%s response=%d %s", bad, response.Code, response.Body)
				}
			}
			response := serveBusinessLineRequest(server, http.MethodPut, route.path, "", route.body(validDef))
			if response.Code != http.StatusOK {
				t.Fatalf("valid payload returned %d: %s", response.Code, response.Body)
			}
			got := route.received()
			if got == nil || len(got.Fields) != 3 || !got.Fields[0].Options[1].Disabled || got.Fields[0].Options[1].ParentID != "root" ||
				got.Fields[1].NumberFormat == nil || got.Fields[1].NumberFormat.Decimals == nil || *got.Fields[1].NumberFormat.Decimals != 2 ||
				!got.Fields[1].NumberFormat.Grouping || got.Fields[1].NumberFormat.Unit != "元" ||
				got.Fields[2].Children[1].NumberFormat == nil || got.Fields[2].Children[1].NumberFormat.Style != "percent" ||
				got.Workflows[0].NodeFlow.Nodes[0].CompletionTips != "完成后不可撤回" {
				t.Fatalf("transported definition mismatch: %+v", got)
			}
		})
	}
}
