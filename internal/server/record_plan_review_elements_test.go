package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

type recordPlanReviewElementsHTTPStore struct {
	applicationHTTPTestStore
	recordPlanTestStoreInterface
}

func (*recordPlanReviewElementsHTTPStore) RecordPlan(_ context.Context, _ planningmodel.Actor, _, recordID string) (planningbiz.RecordPlan, error) {
	one, zero := 1, 0
	return planningbiz.RecordPlan{RecordID: recordID, RecordRevision: 2, Rows: []planningbiz.RecordPlanRow{
		{ID: "review", RecordID: recordID, NodeID: "review", Kind: "node", Title: "Review",
			ElementsTotal: &one, ElementsSatisfied: &zero, ElementsBlocking: &zero,
			GeneratedDeliverables: []planningbiz.RecordPlanGeneratedDeliverable{{
				BindingID: "capacity", SourceConfigRevision: 1, RecordID: httpTestPeerRecordID, TypeID: "evidence",
				Title: "Capacity", Status: "todo", ElementKey: "capacity", RequireCompletion: true,
				ConclusionNodeID: "result", RequireConclusion: "passed", GateState: "trimmed",
			}}},
		{ID: "hidden-evidence", RecordID: recordID, NodeID: "hidden-evidence", Kind: "node", Title: "Evidence",
			ElementsTotal: &one, ElementsSatisfied: &zero, ElementsBlocking: &zero,
			GeneratedDeliverables: []planningbiz.RecordPlanGeneratedDeliverable{{
				BindingID: "private-result", SourceConfigRevision: 1, RecordID: httpTestPeerRecordID, TypeID: "evidence",
				Title: "Readable element", Status: "done", RequireCompletion: true,
			}}},
		{ID: "restricted", RecordID: recordID, NodeID: "restricted", Kind: "node", Title: "Restricted"},
	}}, nil
}

func TestRecordPlanReviewElementGateTransport(t *testing.T) {
	server := testServer(t, &recordPlanReviewElementsHTTPStore{})
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/plan"
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("Authorization", "Bearer "+testToken)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var result struct {
		Rows []map[string]json.RawMessage `json:"rows"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || len(result.Rows) != 3 {
		t.Fatalf("record plan response %d: %s", response.Code, response.Body)
	}
	visible, hidden, restricted := result.Rows[0], result.Rows[1], result.Rows[2]
	for key, expected := range map[string]string{"elementsTotal": "1", "elementsSatisfied": "0", "elementsBlocking": "0"} {
		if string(visible[key]) != expected || string(hidden[key]) != expected || restricted[key] != nil {
			t.Fatalf("%s disagrees with review element visibility: %s", key, response.Body)
		}
	}
	if hidden["elementsHidden"] != nil || visible["elementsHidden"] != nil || restricted["elementsHidden"] != nil ||
		restricted["generatedDeliverables"] != nil {
		t.Fatalf("read restrictions or indicators were lost: %s", response.Body)
	}
	firstDeliverable := func(row map[string]json.RawMessage) map[string]json.RawMessage {
		t.Helper()
		var deliverables []map[string]json.RawMessage
		if err := json.Unmarshal(row["generatedDeliverables"], &deliverables); err != nil || len(deliverables) != 1 {
			t.Fatalf("expected one projected review element: %s", response.Body)
		}
		return deliverables[0]
	}
	exposed, redacted := firstDeliverable(visible), firstDeliverable(hidden)
	for key, expected := range map[string]string{
		"elementKey": `"capacity"`, "gateState": `"trimmed"`, "conclusionNodeId": `"result"`, "requireConclusion": `"passed"`,
	} {
		if string(exposed[key]) != expected || redacted[key] != nil {
			t.Fatalf("%s projected incorrectly: %s", key, response.Body)
		}
	}
}
