package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConfigurationJSONAllowsNestedFormula(t *testing.T) {
	literal := `{"op":"literal","kind":"number","value":"1.001"}`
	expression := literal
	for range 11 {
		expression = `{"op":"add","args":[` + expression + `,` + literal + `]}`
	}
	configuration := func(expression string) []byte {
		return []byte(`{"definition":{"fields":[{"id":"total","kind":"formula","formula":` +
			`{"resultKind":"number","expression":` + expression + `}}]}}`)
	}
	if err := validateConfigurationJSON(configuration(expression)); err != nil {
		t.Fatalf("valid formula nesting was rejected: %v", err)
	}
	for range 12 {
		expression = `{"op":"add","args":[` + expression + `,` + literal + `]}`
	}
	if err := validateConfigurationJSON(configuration(expression)); err == nil {
		t.Fatal("overly nested configuration passed the transport limit")
	}
}

func TestFormulaRollupLeafStrictJSON(t *testing.T) {
	fields := func(expression string) string {
		return `[{"id":"total","kind":"formula","formula":{"resultKind":"number","expression":` + expression + `}}]`
	}
	for _, writer := range []struct {
		name     string
		validate func(string) error
	}{
		{"managed configuration", func(fields string) error {
			return validateConfigurationJSON([]byte(`{"fields":` + fields + `}`))
		}},
		{"template draft", func(fields string) error {
			return (service{}).definitionHandler().ValidateTemplateDraftJSON([]byte(`{"definition":{"fields":` + fields + `}}`))
		}},
		{"project definition draft", func(fields string) error {
			return (service{}).definitionHandler().ValidateProjectDefinitionDraftJSON([]byte(`{"configuration":{"fields":` + fields + `}}`))
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			for _, expression := range []string{
				`{"op":"rollup","rollupId":"children"}`,
				`{"op":"add","args":[{"op":"rollup","rollupId":"summary","statusCategory":"in_progress"},{"op":"literal","kind":"number","value":"0.1"}]}`,
				`{"op":"field","fieldId":"rollupId"}`,
			} {
				if err := writer.validate(fields(expression)); err != nil {
					t.Fatalf("valid formula expression %s rejected: %v", expression, err)
				}
			}
			for _, expression := range []string{
				`{"op":"rollup"}`,
				`{"op":"rollup","rollupId":"invalid id"}`,
				`{"op":"rollup","rollupId":null}`,
				`{"op":"rollup","rollupId":"summary","statusCategory":""}`,
				`{"op":"rollup","rollupId":"summary","statusCategory":"inProgress"}`,
				`{"op":"rollup","rollupId":"summary","statusCategory":null}`,
				`{"op":"rollup","rollupId":"summary","rollupId":"different"}`,
				`{"op":"rollup","rollupId":"summary","fieldId":""}`,
				`{"op":"rollup","rollupId":"summary","kind":"number"}`,
				`{"op":"rollup","rollupId":"summary","value":0}`,
				`{"op":"rollup","rollupId":"summary","args":[]}`,
				`{"op":"field","fieldId":"amount","rollupId":"summary"}`,
				`{"op":"field","fieldId":"amount","statusCategory":"done"}`,
			} {
				if err := writer.validate(fields(expression)); err == nil {
					t.Fatalf("invalid formula expression %s reached typed validation", expression)
				}
			}
		})
	}
}

func TestProjectDefinitionDraftFormulaRollupTransport(t *testing.T) {
	data := &projectDefinitionDraftHTTPStore{}
	server := testServer(t, data)
	const body = `{"revision":0,"baseProjectRevision":4,"configuration":{
		"types":[],"fields":[{"id":"total","key":"total","name":"Total","kind":"formula","formula":{"resultKind":"number",
		"expression":{"op":"rollup","rollupId":"visible-status","statusCategory":"done"}}}],
		"roles":[],"relations":[],"workflows":[],"forms":[]}}`
	request := httptest.NewRequest(http.MethodPut, "/open/v1/projects/allowed/definition-draft", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || data.saves != 1 || !strings.Contains(response.Body.String(), `"rollupId":"visible-status"`) {
		t.Fatalf("rollup formula did not reach the draft writer or return its identifier: HTTP %d %s", response.Code, response.Body)
	}
	expression := data.save.Configuration.Fields[0].Formula.Expression
	if expression.Op != "rollup" || expression.RollupID != "visible-status" || expression.StatusCategory != "done" {
		t.Fatalf("rollup formula lost its typed metadata: %+v", expression)
	}
}
