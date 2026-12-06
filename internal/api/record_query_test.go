package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	workitemqueryapi "ones.local/backend/internal/api/workitemquery"
	queryworkitem "ones.local/backend/internal/query/workitem"
)

type recordQueryTestStore struct {
	Store
	workitemqueryapi.Reader
	input   queryworkitem.RecordQueryInput
	project string
}

func (s *recordQueryTestStore) QueryRecords(_ context.Context, _ queryworkitem.Caller, project string, input queryworkitem.RecordQueryInput) (queryworkitem.RecordQueryPage, error) {
	s.project, s.input = project, input
	return queryworkitem.RecordQueryPage{ConfigRevision: 1, Items: []queryworkitem.RecordQueryItem{}}, nil
}

func TestRecordQueryTransport(t *testing.T) {
	for _, test := range []struct {
		name, method, path, body string
		status                   int
	}{
		{"simple list", http.MethodGet, "records?typeId=task&typeId=bug&statusId=open&limit=2", "", http.StatusOK},
		{"duplicated scalar", http.MethodGet, "records?limit=2&limit=3", "", http.StatusBadRequest},
		{"zero page size", http.MethodPost, "records:query", `{"limit":0}`, http.StatusBadRequest},
		{"noncanonical Unicode key", http.MethodPost, "records:query", `{"sort":"created_asc","\u017fort":"created_desc"}`, http.StatusBadRequest},
		{"valid group", http.MethodPost, "records:query", `{"fieldIds":[],"filter":{"all":[{"fieldId":"priority","operator":"eq","value":"urgent"}]}}`, http.StatusOK},
		{"valid formula query", http.MethodPost, "records:query", `{"viewId":"portfolio","formulaSort":{"fieldId":"score","direction":"desc"},"filter":{"fieldId":"score","operator":"gte","value":9007199254740993}}`, http.StatusOK},
		{"two explicit sorts", http.MethodPost, "records:query", `{"sort":"","formulaSort":{"fieldId":"score","direction":"asc"}}`, http.StatusBadRequest},
		{"null formula sort", http.MethodPost, "records:query", `{"formulaSort":null}`, http.StatusBadRequest},
		{"missing formula direction", http.MethodPost, "records:query", `{"formulaSort":{"fieldId":"score"}}`, http.StatusBadRequest},
		{"invalid formula direction", http.MethodPost, "records:query", `{"formulaSort":{"fieldId":"score","direction":"ASC"}}`, http.StatusBadRequest},
		{"invalid formula field", http.MethodPost, "records:query", `{"formulaSort":{"fieldId":"bad identifier","direction":"asc"}}`, http.StatusBadRequest},
		{"duplicated formula field", http.MethodPost, "records:query", `{"formulaSort":{"fieldId":"score","FieldId":"other","direction":"asc"}}`, http.StatusBadRequest},
		{"unknown formula property", http.MethodPost, "records:query", `{"formulaSort":{"fieldId":"score","direction":"asc","nulls":"first"}}`, http.StatusBadRequest},
		{"duplicated nested key", http.MethodPost, "records:query", `{"filter":{"all":[{"fieldId":"priority","FieldId":"assignee","operator":"eq","value":"urgent"}]}}`, http.StatusBadRequest},
		{"group with leaf keys", http.MethodPost, "records:query", `{"filter":{"any":[{"fieldId":"priority","operator":"is_set"}],"fieldId":""}}`, http.StatusBadRequest},
		{"null nested value", http.MethodPost, "records:query", `{"filter":{"any":[{"fieldId":"priority","operator":"is_set","value":null}]}}`, http.StatusBadRequest},
		{"valid line filter", http.MethodPost, "records:query", `{"businessLineId":"local","businessLineFilter":{"routingKeys":["studio"],"includeUnassigned":true}}`, http.StatusOK},
		{"null line selector", http.MethodPost, "records:query", `{"businessLineFilter":{"lineIds":[null]}}`, http.StatusBadRequest},
		{"unknown line selector", http.MethodPost, "records:query", `{"businessLineFilter":{"includeInactive":true}}`, http.StatusBadRequest},
		{"nonboolean line option", http.MethodPost, "records:query", `{"businessLineFilter":{"includeUnassigned":"true"}}`, http.StatusBadRequest},
		{"old workflows only", http.MethodGet, "records?hasNewWorkflowVersion=true", "", http.StatusOK},
		{"current workflows only", http.MethodPost, "records:query", `{"hasNewWorkflowVersion":false}`, http.StatusOK},
		{"invalid workflow selection", http.MethodGet, "records?hasNewWorkflowVersion=1", "", http.StatusBadRequest},
		{"repeated workflow selection", http.MethodGet, "records?hasNewWorkflowVersion=true&hasNewWorkflowVersion=false", "", http.StatusBadRequest},
		{"null workflow selection", http.MethodPost, "records:query", `{"hasNewWorkflowVersion":null}`, http.StatusBadRequest},
		{"string workflow selection", http.MethodPost, "records:query", `{"hasNewWorkflowVersion":"true"}`, http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := &recordQueryTestStore{}
			server := signedInTestServer(t, data)
			request := httptest.NewRequest(test.method, "/open/v1/projects/p/"+test.path, strings.NewReader(test.body))
			if test.method == http.MethodPost {
				request.Header.Set("Content-Type", "application/json")
			}
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != test.status || (data.project == "p") != (test.status == http.StatusOK) {
				t.Fatalf("unexpected transport result: %d %s", response.Code, response.Body)
			}
			if test.name == "simple list" && (!slices.Equal(data.input.TypeIDs, []string{"task", "bug"}) || data.input.Limit != 2) {
				t.Fatalf("repeated query parameters were dropped: %+v", data.input)
			}
			if test.name == "valid group" && (data.input.Filter == nil || data.input.FieldIDs == nil || len(*data.input.FieldIDs) != 0) {
				t.Fatalf("structured filter or empty field projection was dropped: %+v", data.input)
			}
			if test.name == "valid formula query" && (data.input.ViewID != "portfolio" || data.input.FormulaSort == nil ||
				data.input.FormulaSort.FieldID != "score" || data.input.FormulaSort.Direction != "desc" || data.input.Filter == nil ||
				data.input.Filter.FieldID != "score" || string(data.input.Filter.Value) != "9007199254740993") {
				t.Fatalf("formula sort or exact numeric filter was dropped: %+v", data.input)
			}
			if test.name == "valid line filter" && (data.input.BusinessLineFilter == nil || data.input.BusinessLineID != "local" ||
				!slices.Equal(data.input.BusinessLineFilter.RoutingKeys, []string{"studio"}) || !data.input.BusinessLineFilter.IncludeUnassigned) {
				t.Fatalf("structured business line filter was dropped: %+v", data.input)
			}
			if test.name == "old workflows only" || test.name == "current workflows only" {
				if want := test.name == "old workflows only"; data.input.HasNewWorkflowVersion == nil || *data.input.HasNewWorkflowVersion != want {
					t.Fatalf("workflow version filter was dropped: %+v", data.input)
				}
			}
		})
	}
}
