package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	workitemqueryapi "ones.local/backend/internal/api/workitemquery"
	queryworkitem "ones.local/backend/internal/query/workitem"
)

type crossProjectRecordQueryTestStore struct {
	Store
	workitemqueryapi.Reader
	caller queryworkitem.Caller
	input  queryworkitem.CrossProjectRecordQueryInput
}

func (s *crossProjectRecordQueryTestStore) QueryRecordsAcrossProjects(_ context.Context, caller queryworkitem.Caller, input queryworkitem.CrossProjectRecordQueryInput) (queryworkitem.CrossProjectRecordQueryPage, error) {
	s.caller, s.input = caller, input
	return queryworkitem.CrossProjectRecordQueryPage{Items: []queryworkitem.CrossProjectRecordQueryItem{}, ProjectRevisions: []queryworkitem.CrossRecordProjectRevision{}}, nil
}

func TestCrossProjectRecordSharedCriteriaTransport(t *testing.T) {
	const route = "/open/v1/records:query"
	const projects = `{"projects":[{"projectId":"project-one","query":{"typeIds":["local-type"]}},{"projectId":"project-two"}],"shared":`
	const leaf = `{"fieldKey":"cost","fieldKind":"number","operator":"gte","value":9007199254740993}`
	const selectLeaf = `{"fieldKey":"release-state","fieldKind":"select","operator":"eq","value":"已完成"}`
	const dateLeaf = `{"fieldKey":"range","fieldKind":"date_range","operator":"eq","value":{"startDate":"2026-01-01","endDate":"2026-01-02"}}`
	const nested = `{"typeKeys":["delivery","project.issue"],"search":"  交付  ","filter":{"all":[` + leaf + `,{"any":[` + selectLeaf + `,` + dateLeaf + `]}]}}`
	data := &crossProjectRecordQueryTestStore{}
	server := signedInTestServer(t, data)
	post := func(shared string) *httptest.ResponseRecorder {
		t.Helper()
		data.caller, data.input = queryworkitem.Caller{}, queryworkitem.CrossProjectRecordQueryInput{}
		request := httptest.NewRequest(http.MethodPost, route, strings.NewReader(projects+shared+`}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	if response := post(nested); response.Code != http.StatusOK {
		t.Fatalf("valid shared criteria rejected: %d %s", response.Code, response.Body)
	}
	input := data.input
	shared := input.Shared
	if data.caller.Subject.MemberID() != "member" || len(input.Projects) != 2 || !slices.Equal(input.Projects[0].Query.TypeIDs, []string{"local-type"}) ||
		shared == nil || !slices.Equal(shared.TypeKeys, []string{"delivery", "project.issue"}) || shared.Search != "  交付  " ||
		shared.Filter == nil || len(shared.Filter.All) != 2 || string(shared.Filter.All[0].Value) != "9007199254740993" ||
		len(shared.Filter.All[1].Any) != 2 || string(shared.Filter.All[1].Any[0].Value) != `"已完成"` ||
		string(shared.Filter.All[1].Any[1].Value) != `{"startDate":"2026-01-01","endDate":"2026-01-02"}` {
		t.Fatalf("shared or local criteria lost during decoding: %+v, shared %+v", input, shared)
	}
	keys := make([]string, 81)
	for i := range keys {
		keys[i] = fmt.Sprintf(`"type-%d"`, i)
	}
	group := func(count int) string {
		return `{"filter":{"all":[` + strings.Repeat(leaf+",", count-1) + leaf + `]}}`
	}
	for _, valid := range []string{
		`{"typeKeys":[` + strings.Join(keys[:80], ",") + `]}`,
		`{"search":"` + strings.Repeat("测", 200) + `"}`,
		group(31),
		`{"filter":{"all":[{"any":[{"all":[` + leaf + `]}]}]}}`,
		`{"filter":{"fieldKey":"optional","fieldKind":"text","operator":"is_set"}}`,
		`{"filter":{"fieldKey":"labels","fieldKind":"multi_select","operator":"eq","value":[]}}`,
	} {
		if response := post(valid); response.Code != http.StatusOK || data.input.Shared == nil {
			t.Fatalf("valid shared criterion rejected: %s: %d %s", valid, response.Code, response.Body)
		}
	}

	for _, rejected := range []struct {
		name, shared string
	}{
		{"null object", `null`},
		{"empty object", `{}`},
		{"array instead of object", `[]`},
		{"unknown root property", `{"unknown":true}`},
		{"repeated shared property", `{"search":"one","search":"two"}`},
		{"case variant shared property", `{"search":"one","Search":"two"}`},
		{"empty type key list", `{"typeKeys":[],"search":"yes"}`},
		{"duplicate type key", `{"typeKeys":["same","same"]}`},
		{"invalid type key", `{"typeKeys":["two words"]}`},
		{"null type key", `{"typeKeys":[null]}`},
		{"wrong type keys type", `{"typeKeys":"delivery"}`},
		{"explicit null type keys", `{"typeKeys":null}`},
		{"type key limit", `{"typeKeys":[` + strings.Join(keys, ",") + `]}`},
		{"blank search", `{"typeKeys":["delivery"],"search":" \t "}`},
		{"nonstring search", `{"search":42}`},
		{"invalid UTF-8 search", "{\"search\":\"\xff\"}"},
		{"explicit null search", `{"search":null}`},
		{"NUL in search", `{"search":"a\u0000b"}`},
		{"search limit", `{"search":"` + strings.Repeat("测", 201) + `"}`},
		{"empty filter", `{"filter":{}}`},
		{"null filter", `{"filter":null}`},
		{"filter group null", `{"filter":{"all":null}}`},
		{"filter group null element", `{"filter":{"any":[null]}}`},
		{"filter group empty", `{"filter":{"all":[]}}`},
		{"filter group wrong type", `{"filter":{"any":true}}`},
		{"filter group mixed", `{"filter":{"fieldKey":"cost","all":[` + leaf + `]}}`},
		{"filter both groups", `{"filter":{"all":[` + leaf + `],"any":[` + leaf + `]}}`},
		{"too many filter nodes", group(32)},
		{"filter too deep", `{"filter":{"all":[{"any":[{"all":[{"any":[` + leaf + `]}]}]}]}}`},
		{"duplicate nested field", `{"filter":{"all":[{"fieldKey":"cost","fieldKey":"score","fieldKind":"number","operator":"is_set"}]}}`},
		{"wrong case nested field", `{"filter":{"FieldKey":"cost","fieldKind":"number","operator":"is_set"}}`},
		{"null nested field", `{"filter":{"fieldKey":"cost","fieldKind":null,"operator":"is_set"}}`},
		{"nonstring operator", `{"filter":{"fieldKey":"cost","fieldKind":"number","operator":false}}`},
		{"missing leaf value", `{"filter":{"fieldKey":"cost","fieldKind":"number","operator":"gte"}}`},
		{"unexpected leaf value", `{"filter":{"fieldKey":"cost","fieldKind":"number","operator":"is_set","value":0}}`},
		{"explicit null leaf value", `{"filter":{"fieldKey":"cost","fieldKind":"number","operator":"gte","value":null}}`},
		{"null in leaf array", `{"filter":{"fieldKey":"choices","fieldKind":"multi_select","operator":"eq","value":[null]}}`},
		{"nonstring in leaf array", `{"filter":{"fieldKey":"choices","fieldKind":"multi_select","operator":"eq","value":[1]}}`},
		{"duplicate range member", `{"filter":{"fieldKey":"range","fieldKind":"date_range","operator":"eq","value":{"startDate":"2025-01-01","startDate":"2025-01-02","endDate":"2025-01-03"}}}`},
		{"unknown range member", `{"filter":{"fieldKey":"range","fieldKind":"date_range","operator":"eq","value":{"startDate":"2025-01-01","endDate":"2025-01-03","timezone":"UTC"}}}`},
		{"null range member", `{"filter":{"fieldKey":"range","fieldKind":"date_range","operator":"eq","value":{"startDate":"2025-01-01","endDate":null}}}`},
	} {
		t.Run(rejected.name, func(t *testing.T) {
			response := post(rejected.shared)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_json"`) || len(data.input.Projects) != 0 {
				t.Fatalf("invalid shared criterion was not rejected at the boundary: %d %s", response.Code, response.Body)
			}
		})
	}
}

func TestCrossProjectRecordQueryTransport(t *testing.T) {
	for _, example := range []struct {
		name, body string
		status     int
	}{
		{"valid", `{"projects":[{"projectId":"project-one","query":{"typeIds":["issue"],"fieldIds":[],"filter":{"fieldId":"effort","operator":"gte","value":9007199254740993}}},{"projectId":"project-two"}],"limit":2,"cursor":"opaque"}`, http.StatusOK},
		{"missing scope", `{}`, http.StatusBadRequest},
		{"empty scope", `{"projects":[]}`, http.StatusBadRequest},
		{"missing project ID", `{"projects":[{"query":{}}]}`, http.StatusBadRequest},
		{"null criteria", `{"projects":[{"projectId":"project-one","query":null}]}`, http.StatusBadRequest},
		{"local sorting", `{"projects":[{"projectId":"project-one","query":{"sort":"title_asc"}}]}`, http.StatusBadRequest},
		{"local paging", `{"projects":[{"projectId":"project-one","query":{"limit":2}}]}`, http.StatusBadRequest},
		{"duplicated nested property", `{"projects":[{"projectId":"project-one","query":{"fieldIds":[],"fieldIds":["other"]}}]}`, http.StatusBadRequest},
	} {
		t.Run(example.name, func(t *testing.T) {
			data := &crossProjectRecordQueryTestStore{}
			server := signedInTestServer(t, data)
			request := httptest.NewRequest(http.MethodPost, "/open/v1/records:query", strings.NewReader(example.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != example.status || (len(data.input.Projects) != 0) != (example.status == http.StatusOK) {
				t.Fatalf("unexpected transport result: %d %s", response.Code, response.Body)
			}
			if example.status == http.StatusOK {
				first := data.input.Projects[0]
				if data.caller.Subject.MemberID() != "member" || data.input.Limit != 2 || data.input.Cursor != "opaque" ||
					first.ProjectID != "project-one" || first.Query.FieldIDs == nil || len(*first.Query.FieldIDs) != 0 ||
					first.Query.Filter == nil || string(first.Query.Filter.Value) != "9007199254740993" ||
					data.input.Projects[1].ProjectID != "project-two" {
					t.Fatalf("scope, identity or filter lost in transport: %+v %+v", data.caller, data.input)
				}
			}
		})
	}
}

func TestCrossProjectRecordSortTransport(t *testing.T) {
	valid := queryworkitem.CrossProjectRecordSort{FieldKey: "target-date", FieldKind: "date", Direction: "asc"}
	for _, example := range []struct {
		name, sort string
		status     int
	}{
		{"valid", `{"fieldKey":"target-date","fieldKind":"date","direction":"asc"}`, http.StatusOK},
		{"null", `null`, http.StatusBadRequest},
		{"missing direction", `{"fieldKey":"target-date","fieldKind":"date"}`, http.StatusBadRequest},
		{"unsupported direction", `{"fieldKey":"target-date","fieldKind":"date","direction":"DESC"}`, http.StatusBadRequest},
		{"unsupported field kind", `{"fieldKey":"target-date","fieldKind":"formula","direction":"asc"}`, http.StatusBadRequest},
		{"invalid key", `{"fieldKey":" target-date","fieldKind":"date","direction":"asc"}`, http.StatusBadRequest},
		{"unknown property", `{"fieldKey":"target-date","fieldKind":"date","direction":"asc","fieldId":"local"}`, http.StatusBadRequest},
		{"duplicated property", `{"fieldKey":"target-date","fieldKind":"date","direction":"asc","direction":"desc"}`, http.StatusBadRequest},
	} {
		t.Run(example.name, func(t *testing.T) {
			data := &crossProjectRecordQueryTestStore{}
			server := signedInTestServer(t, data)
			body := `{"projects":[{"projectId":"one","fieldMappings":[{"fieldKey":"target-date","projectFieldKey":"go-live"}]}],"sort":` + example.sort + `}`
			request := httptest.NewRequest(http.MethodPost, "/open/v1/records:query", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != example.status || (len(data.input.Projects) != 0) != (example.status == http.StatusOK) {
				t.Fatalf("unexpected sorting response: %d %s", response.Code, response.Body)
			}
			if example.status == http.StatusOK && (data.input.Sort == nil || *data.input.Sort != valid) {
				t.Fatalf("sorting criteria lost in transport: %+v", data.input.Sort)
			}
		})
	}
}

func TestCrossProjectRecordTypeQueriesTransport(t *testing.T) {
	data := &crossProjectRecordQueryTestStore{}
	server := signedInTestServer(t, data)
	post := func(project string) *httptest.ResponseRecorder {
		t.Helper()
		data.input = queryworkitem.CrossProjectRecordQueryInput{}
		request := httptest.NewRequest(http.MethodPost, "/open/v1/records:query", strings.NewReader(`{"projects":[`+project+`]}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	noFields := []string{}
	valid := queryworkitem.CrossRecordProjectQuery{ProjectID: "one", TypeQueries: []queryworkitem.CrossProjectRecordTypeQuery{
		{TypeID: "issue", Query: queryworkitem.RecordQueryInput{StatusIDs: []string{"verified"}, FieldIDs: &noFields}},
		{TypeID: "release"},
	}}
	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	response := post(string(raw))
	if response.Code != http.StatusOK || len(data.input.Projects) != 1 || !reflect.DeepEqual(valid, data.input.Projects[0]) {
		t.Fatalf("valid type query criteria did not round trip: %d %s %+v", response.Code, response.Body, data.input)
	}

	for _, example := range []struct{ name, criteria string }{
		{"null type queries", `"typeQueries":null`},
		{"empty type queries", `"typeQueries":[]`},
		{"missing type ID", `"typeQueries":[{"query":{}}]`},
		{"duplicate type ID", `"typeQueries":[{"typeId":"issue"},{"typeId":"issue","query":{"search":"a"}}]`},
		{"project query and type queries", `"query":{},"typeQueries":[{"typeId":"issue"}]`},
		{"nested null query", `"typeQueries":[{"typeId":"issue","query":null}]`},
		{"nested type override", `"typeQueries":[{"typeId":"issue","query":{"typeIds":["release"]}}]`},
		{"nested sort", `"typeQueries":[{"typeId":"issue","query":{"sort":"title_asc"}}]`},
		{"nested cursor", `"typeQueries":[{"typeId":"issue","query":{"cursor":"opaque"}}]`},
		{"nested limit", `"typeQueries":[{"typeId":"issue","query":{"limit":1}}]`},
		{"nested saved view", `"typeQueries":[{"typeId":"issue","query":{"viewId":"view"}}]`},
		{"unknown type source property", `"typeQueries":[{"typeId":"issue","projectId":"two"}]`},
		{"duplicate source property", `"typeQueries":[{"typeId":"issue","typeId":"release"}]`},
		{"too many sources", `"typeQueries":[` + strings.Repeat(`{},`, queryworkitem.MaxCrossProjectRecordSources) + `{}]`},
	} {
		t.Run(example.name, func(t *testing.T) {
			response := post(`{"projectId":"one",` + example.criteria + `}`)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_json"`) || len(data.input.Projects) != 0 {
				t.Fatalf("unexpected response: %d %s", response.Code, response.Body)
			}
		})
	}
}

func TestCrossProjectRecordTypeMappingTransport(t *testing.T) {
	const valid = `[{"typeKey":"delivery","projectTypeKey":"release-check"},{"typeKey":"acceptance","projectTypeKey":"release-check"}]`
	for _, example := range []struct {
		name, mappings string
		status         int
	}{
		{"valid aliases", valid, http.StatusOK},
		{"null mappings", `null`, http.StatusBadRequest},
		{"empty mappings", `[]`, http.StatusBadRequest},
		{"missing target", `[{"typeKey":"delivery"}]`, http.StatusBadRequest},
		{"missing source", `[{"projectTypeKey":"release-check"}]`, http.StatusBadRequest},
		{"invalid key", `[{"typeKey":"delivery ","projectTypeKey":"release-check"}]`, http.StatusBadRequest},
		{"unknown property", `[{"typeKey":"delivery","projectTypeKey":"release-check","projectId":"other"}]`, http.StatusBadRequest},
		{"duplicate property", `[{"typeKey":"delivery","typeKey":"acceptance","projectTypeKey":"release-check"}]`, http.StatusBadRequest},
		{"duplicate source", `[{"typeKey":"delivery","projectTypeKey":"release-check"},{"typeKey":"delivery","projectTypeKey":"ticket"}]`, http.StatusBadRequest},
		{"too many mappings", `[` + strings.Repeat(`{},`, queryworkitem.MaxCrossProjectRecordTypeMappings) + `{}]`, http.StatusBadRequest},
	} {
		t.Run(example.name, func(t *testing.T) {
			data := &crossProjectRecordQueryTestStore{}
			server := signedInTestServer(t, data)
			body := `{"shared":{"typeKeys":["delivery","acceptance"]},"projects":[{"projectId":"one","typeMappings":` + example.mappings + `},{"projectId":"two"}]}`
			request := httptest.NewRequest(http.MethodPost, "/open/v1/records:query", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != example.status || (len(data.input.Projects) != 0) != (example.status == http.StatusOK) {
				t.Fatalf("unexpected mapping result: %d %s", response.Code, response.Body)
			}
			if example.status == http.StatusOK {
				want := []queryworkitem.CrossProjectRecordTypeMapping{{TypeKey: "delivery", ProjectTypeKey: "release-check"}, {TypeKey: "acceptance", ProjectTypeKey: "release-check"}}
				if !slices.Equal(data.input.Projects[0].TypeMappings, want) || len(data.input.Projects[1].TypeMappings) != 0 {
					t.Fatalf("type mappings were not scoped to their declared project: %+v", data.input.Projects)
				}
			}
		})
	}
}

func TestCrossProjectRecordFieldMappingTransport(t *testing.T) {
	const plain = `{"fieldKey":"delivery-state","projectFieldKey":"stage"}`
	const specific = `{"fieldKey":"delivery-state","projectFieldKey":"bug-stage","typeKey":"bug"}`
	const alternative = `{"fieldKey":"delivery-state","projectFieldKey":"delivery-stage","typeKey":"bug"}`
	const base = `{"shared":{"filter":{"fieldKey":"delivery-state","fieldKind":"select","operator":"eq","value":"发布就绪"}},"projects":[{"projectId":"project-one",`
	const tail = `},{"projectId":"project-two","fieldMappings":[` + alternative + `]}]}`
	data := &crossProjectRecordQueryTestStore{}
	server := signedInTestServer(t, data)
	post := func(projectJSON string) *httptest.ResponseRecorder {
		t.Helper()
		data.input = queryworkitem.CrossProjectRecordQueryInput{}
		request := httptest.NewRequest(http.MethodPost, "/open/v1/records:query", strings.NewReader(base+projectJSON+tail))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	response := post(`"fieldMappings":[` + plain + `,` + specific + `],"query":{"search":"发布"}`)
	if response.Code != http.StatusOK || len(data.input.Projects) != 2 {
		t.Fatalf("valid project field mappings rejected: %d %s", response.Code, response.Body)
	}
	want := []queryworkitem.CrossProjectRecordFieldMapping{
		{FieldKey: "delivery-state", ProjectFieldKey: "stage"},
		{FieldKey: "delivery-state", ProjectFieldKey: "bug-stage", TypeKey: "bug"},
	}
	if first, other := data.input.Projects[0], data.input.Projects[1]; !reflect.DeepEqual(first.FieldMappings, want) || first.Query.Search != "发布" ||
		!reflect.DeepEqual(other.FieldMappings, []queryworkitem.CrossProjectRecordFieldMapping{{FieldKey: "delivery-state", ProjectFieldKey: "delivery-stage", TypeKey: "bug"}}) ||
		data.input.Shared == nil || data.input.Shared.Filter == nil || data.input.Shared.Filter.FieldKey != "delivery-state" {
		t.Fatalf("field mappings or criteria lost their scope: %+v", data.input)
	}

	entries := make([]string, 33)
	for i := range entries {
		entries[i] = fmt.Sprintf(`{"fieldKey":"delivery-state","projectFieldKey":"stage","typeKey":"type-%d"}`, i)
	}
	if response := post(`"fieldMappings":[` + strings.Join(entries[:32], ",") + `]`); response.Code != http.StatusOK {
		t.Fatalf("thirty-two field mappings rejected: %d %s", response.Code, response.Body)
	}

	for _, example := range []struct{ name, body string }{
		{"null mapping array", `"fieldMappings":null`},
		{"empty mapping array", `"fieldMappings":[]`},
		{"not an array", `"fieldMappings":` + plain},
		{"not an object", `"fieldMappings":["mapping"]`},
		{"null entry", `"fieldMappings":[null]`},
		{"missing logical field", `"fieldMappings":[{"projectFieldKey":"stage"}]`},
		{"missing project field", `"fieldMappings":[{"fieldKey":"delivery-state","typeKey":"bug"}]`},
		{"unknown property", `"fieldMappings":[{"fieldKey":"delivery-state","projectFieldKey":"stage","fieldId":"id"}]`},
		{"duplicate property", `"fieldMappings":[{"fieldKey":"delivery-state","projectFieldKey":"stage","projectFieldKey":"modified"}]`},
		{"noncanonical property", `"fieldMappings":[{"fieldKey":"delivery-state","projectFieldKey":"stage","TypeKey":"bug"}]`},
		{"null project field", `"fieldMappings":[{"fieldKey":"delivery-state","projectFieldKey":null}]`},
		{"null type key", `"fieldMappings":[{"fieldKey":"delivery-state","projectFieldKey":"stage","typeKey":null}]`},
		{"empty supplied type key", `"fieldMappings":[{"fieldKey":"delivery-state","projectFieldKey":"stage","typeKey":""}]`},
		{"wrong value type", `"fieldMappings":[{"fieldKey":17,"projectFieldKey":"stage"}]`},
		{"invalid key", `"fieldMappings":[{"fieldKey":"delivery-state","projectFieldKey":"with spaces"}]`},
		{"duplicate fallback pair", `"fieldMappings":[` + plain + `,{"fieldKey":"delivery-state","projectFieldKey":"another"}]`},
		{"duplicate type pair", `"fieldMappings":[` + specific + `,` + alternative + `]`},
		{"repeat mapping array", `"fieldMappings":[` + plain + `],"fieldMappings":[` + specific + `]`},
		{"mapping array bound", `"fieldMappings":[` + strings.Join(entries, ",") + `]`},
	} {
		t.Run(example.name, func(t *testing.T) {
			response := post(example.body)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_json"`) || len(data.input.Projects) != 0 {
				t.Fatalf("malformed project field mapping reached the store: %d %s", response.Code, response.Body)
			}
		})
	}
}

func TestCrossProjectRecordOptionMappingTransport(t *testing.T) {
	const base = `{"shared":{"filter":{"fieldKey":"delivery-state","fieldKind":"select","operator":"eq","value":"发布就绪"}},"projects":[{"projectId":"project-one","fieldMappings":[{"fieldKey":"delivery-state","projectFieldKey":"release-stage","typeKey":"release"`
	const tail = `}]}]}`
	const labels = `[{"label":"发布就绪","projectLabel":"待上线"},{"label":"稍后发布","projectLabel":"已延后"}]`
	data := &crossProjectRecordQueryTestStore{}
	server := signedInTestServer(t, data)
	post := func(properties string) *httptest.ResponseRecorder {
		t.Helper()
		data.input = queryworkitem.CrossProjectRecordQueryInput{}
		request := httptest.NewRequest(http.MethodPost, "/open/v1/records:query", strings.NewReader(base+properties+tail))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	response := post(`,"optionMappings":` + labels)
	want := []queryworkitem.CrossProjectRecordFieldMapping{{FieldKey: "delivery-state", ProjectFieldKey: "release-stage", TypeKey: "release",
		OptionMappings: []queryworkitem.CrossProjectRecordOptionMapping{{Label: "发布就绪", ProjectLabel: "待上线"}, {Label: "稍后发布", ProjectLabel: "已延后"}},
	}}
	if response.Code != http.StatusOK || len(data.input.Projects) != 1 || !reflect.DeepEqual(data.input.Projects[0].FieldMappings, want) {
		t.Fatalf("valid project option mappings lost during decoding: %d %s %+v", response.Code, response.Body, data.input)
	}
	options := make([]string, 81)
	for i := range options {
		options[i] = fmt.Sprintf(`{"label":"label-%d","projectLabel":"project-%d"}`, i, i)
	}
	for _, valid := range []string{
		`[{"label":"` + strings.Repeat("标", 120) + `","projectLabel":"` + strings.Repeat("签", 120) + `"}]`,
		`[` + strings.Join(options[:80], ",") + `]`,
	} {
		if response := post(`,"optionMappings":` + valid); response.Code != http.StatusOK {
			t.Fatalf("valid option mapping limit rejected: %d %s", response.Code, response.Body)
		}
	}
	for _, invalid := range []struct{ name, properties string }{
		{"null list", `,"optionMappings":null`},
		{"empty list", `,"optionMappings":[]`},
		{"nonarray", `,"optionMappings":{}`},
		{"null option", `,"optionMappings":[null]`},
		{"nonobject option", `,"optionMappings":[false]`},
		{"missing logical label", `,"optionMappings":[{"projectLabel":"local"}]`},
		{"missing project label", `,"optionMappings":[{"label":"shared"}]`},
		{"unknown key", `,"optionMappings":[{"label":"shared","projectLabel":"local","optionId":"id"}]`},
		{"wrong case key", `,"optionMappings":[{"Label":"shared","projectLabel":"local"}]`},
		{"duplicate label property", `,"optionMappings":[{"label":"shared","label":"other","projectLabel":"local"}]`},
		{"duplicate mapping property", `,"optionMappings":` + labels + `,"optionMappings":` + labels},
		{"nonstring label", `,"optionMappings":[{"label":17,"projectLabel":"local"}]`},
		{"null project label", `,"optionMappings":[{"label":"shared","projectLabel":null}]`},
		{"blank shared label", `,"optionMappings":[{"label":"","projectLabel":"local"}]`},
		{"blank project label", `,"optionMappings":[{"label":"shared","projectLabel":"\u3000\t"}]`},
		{"padded shared label", `,"optionMappings":[{"label":" shared","projectLabel":"local"}]`},
		{"padded project label", `,"optionMappings":[{"label":"shared","projectLabel":"local\u3000"}]`},
		{"invalid UTF-8", ",\"optionMappings\":[{\"label\":\"\xff\",\"projectLabel\":\"local\"}]"},
		{"label NUL", `,"optionMappings":[{"label":"shared\u0000","projectLabel":"local"}]`},
		{"long label", `,"optionMappings":[{"label":"` + strings.Repeat("标", 121) + `","projectLabel":"local"}]`},
		{"too many options", `,"optionMappings":[` + strings.Join(options, ",") + `]`},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			response := post(invalid.properties)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_json"`) || len(data.input.Projects) != 0 {
				t.Fatalf("malformed option mapping reached the store: %d %s", response.Code, response.Body)
			}
		})
	}
}
