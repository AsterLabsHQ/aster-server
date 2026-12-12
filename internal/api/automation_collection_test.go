package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

func TestAutomationCollectionAuthoringJSON(t *testing.T) {
	const daily = `{"frequency":"day","every":1,"startDate":"2026-11-26","localTime":"08:30","timeZone":"UTC"}`
	const weekly = `{"frequency":"week","every":365,"startDate":"2026-11-26","endDate":"2026-11-26","localTime":"08:30","timeZone":"UTC","weekday":7}`
	const monthly = `{"frequency":"month","every":2,"startDate":"2026-11-26","localTime":"08:30","timeZone":"UTC","monthDay":-1}`
	const conditions = `,"conditions":[{"fieldId":"match","equals":false}]`
	const action = `,"action":{"kind":"set_fields","values":{"notes":"Matched"}}`
	makeTrigger := func(schedule string) string {
		return `{"eventType":"automation.collection_scheduled","typeId":"task","collection":` + schedule + "}"
	}
	structuredTrigger := func(filters string) string {
		return makeTrigger(strings.TrimSuffix(daily, "}") + `,"filters":` + filters + "}")
	}
	const categoryFilter = `{"kind":"status_category","operator":"not_in","categories":["done"]}`
	manyFilters := func(count int) string {
		return "[" + strings.Repeat(categoryFilter+",", count-1) + categoryFilter + "]"
	}
	makePreset := func(body string) string {
		return `{"id":"collect","name":"Collect", "trigger":` + body + action + "}"
	}
	for _, route := range []struct {
		path     string
		body     func(string) string
		settings func(*deadlineAutomationTestStore) (automationcontract.AutomationTrigger, []automationcontract.AutomationCondition)
	}{
		{
			path: "/open/v1/projects/project/automation-rules/rule",
			body: func(body string) string {
				return `{"name":"Collect","installationId":"executor","enabled":true,"trigger":` + body + action + "}"
			},
			settings: func(data *deadlineAutomationTestStore) (automationcontract.AutomationTrigger, []automationcontract.AutomationCondition) {
				return data.rule.Trigger, data.rule.Conditions
			},
		},
		{
			path: "/open/v1/projects/project/configuration",
			body: func(body string) string {
				return `{"revision":2,"automationTemplates":[` + makePreset(body) + "]}"
			},
			settings: func(data *deadlineAutomationTestStore) (automationcontract.AutomationTrigger, []automationcontract.AutomationCondition) {
				preset := data.configurationTestStore.published.AutomationTemplates[0]
				return preset.Trigger, preset.Conditions
			},
		},
		{
			path: "/open/v1/templates/configured/draft",
			body: func(body string) string {
				return `{"name":"Template","draftRevision":1,"definition":{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"workflows":[],"forms":[]},"automationTemplates":[` + makePreset(body) + "]}"
			},
			settings: func(data *deadlineAutomationTestStore) (automationcontract.AutomationTrigger, []automationcontract.AutomationCondition) {
				preset := (*data.draft.AutomationTemplates)[0]
				return preset.Trigger, preset.Conditions
			},
		},
	} {
		t.Run(route.path, func(t *testing.T) {
			send := func(body string) (*deadlineAutomationTestStore, *httptest.ResponseRecorder) {
				data := &deadlineAutomationTestStore{}
				server := signedInTestServer(t, data)
				request := httptest.NewRequest(http.MethodPut, route.path, strings.NewReader(route.body(body)))
				request.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				server.ServeHTTP(response, request)
				return data, response
			}
			for _, test := range []struct {
				name, body string
				want       *automationcontract.AutomationCollectionSchedule
			}{
				{"daily", makeTrigger(daily) + conditions, &automationcontract.AutomationCollectionSchedule{
					Frequency: "day", Every: 1, StartDate: "2026-11-26", LocalTime: "08:30", TimeZone: "UTC"}},
				{"weekly inclusive end", makeTrigger(weekly) + conditions, &automationcontract.AutomationCollectionSchedule{
					Frequency: "week", Every: 365, StartDate: "2026-11-26", EndDate: "2026-11-26", LocalTime: "08:30", TimeZone: "UTC", Weekday: 7}},
				{"monthly last day", makeTrigger(monthly) + conditions, &automationcontract.AutomationCollectionSchedule{
					Frequency: "month", Every: 2, StartDate: "2026-11-26", LocalTime: "08:30", TimeZone: "UTC", MonthDay: -1}},
				{"missing schedule", `{"eventType":"automation.collection_scheduled","typeId":"task"}` + conditions, nil},
				{"null schedule", makeTrigger(`null`) + conditions, nil},
				{"other trigger", strings.Replace(makeTrigger(daily), automationCollectionScheduled, "work_item.created", 1) + conditions, nil},
				{"empty forbidden selector", strings.Replace(makeTrigger(daily), `"collection"`, `"nodeId":"","collection"`, 1) + conditions, nil},
				{"null forbidden selector", strings.Replace(makeTrigger(daily), `"collection"`, `"statusId":null,"collection"`, 1) + conditions, nil},
				{"out of range interval", makeTrigger(strings.Replace(daily, `"every":1`, `"every":366`, 1)) + conditions, nil},
				{"fractional interval", makeTrigger(strings.Replace(daily, `"every":1`, `"every":1.5`, 1)) + conditions, nil},
				{"duplicate interval", makeTrigger(strings.Replace(daily, `"every":1`, `"every":1,"Every":2`, 1)) + conditions, nil},
				{"unknown member", makeTrigger(strings.Replace(daily, `"every":1`, `"every":1,"repeat":2`, 1)) + conditions, nil},
				{"missing weekday", makeTrigger(strings.Replace(weekly, `,"weekday":7`, "", 1)) + conditions, nil},
				{"zero daily weekday", makeTrigger(strings.Replace(daily, `"every":1`, `"every":1,"weekday":0`, 1)) + conditions, nil},
				{"monthly day out of range", makeTrigger(strings.Replace(monthly, `"monthDay":-1`, `"monthDay":32`, 1)) + conditions, nil},
				{"null end date", makeTrigger(strings.Replace(weekly, `"endDate":"2026-11-26"`, `"endDate":null`, 1)) + conditions, nil},
				{"invalid start date", makeTrigger(strings.Replace(daily, "2026-11-26", "2026-02-29", 1)) + conditions, nil},
				{"end before start", makeTrigger(strings.Replace(weekly, `"endDate":"2026-11-26"`, `"endDate":"2026-11-25"`, 1)) + conditions, nil},
				{"invalid clock", makeTrigger(strings.Replace(daily, "08:30", "8:30", 1)) + conditions, nil},
				{"missing conditions", makeTrigger(daily), nil},
				{"empty conditions", makeTrigger(daily) + `,"conditions":[]`, nil},
				{"non-scalar conditions", makeTrigger(daily) + `,"conditions":[{"fieldId":"match","equals":[false]}]`, nil},
				{"missing condition value", makeTrigger(daily) + `,"conditions":[{"fieldId":"match"}]`, nil},
				{"aliased condition property", makeTrigger(daily) + `,"conditions":[{"fieldId":"match","equals":false,"Equals":true}]`, nil},
			} {
				t.Run(test.name, func(t *testing.T) {
					data, response := send(test.body)
					if test.want == nil {
						if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_json") {
							t.Fatalf("expected invalid_json before storage, got %d %s", response.Code, response.Body.String())
						}
						return
					}
					if response.Code != http.StatusOK {
						t.Fatalf("unexpected response %d %s", response.Code, response.Body.String())
					}
					trigger, match := route.settings(data)
					if trigger.EventType != automationCollectionScheduled || trigger.TypeID != "task" || trigger.Collection == nil ||
						!reflect.DeepEqual(trigger.Collection, test.want) || len(match) != 1 || match[0].FieldID != "match" || string(match[0].Equals) != "false" {
						t.Fatalf("forwarded settings %+v, conditions %+v, wanted schedule %+v", trigger, match, test.want)
					}
				})
			}
			for _, test := range []struct {
				name, filters, equalities string
				ok                        bool
			}{
				{"structured-only status category", "[" + categoryFilter + "]", "", true},
				{"mixed with all structured kinds", `[
					{"kind":"status","operator":"in","workflowId":"flow","statusIds":["todo","doing"]},
					{"kind":"active_node","workflowId":"flow","nodeIds":["review"]},
					{"kind":"workflow_node","workflowId":"flow","nodeIds":["ship"]},
					{"kind":"date_window","source":"planned_start_date","fromDays":-365,"toDays":0},
					{"kind":"date_window","source":"planned_due_date","fromDays":0,"toDays":365},
					{"kind":"date_window","source":"date_field","fieldId":"due","fromDays":-2,"toDays":3},
					{"kind":"date_window","source":"node_planned_start_date","workflowId":"flow","nodeId":"review","fromDays":0,"toDays":0},
					{"kind":"date_window","source":"node_planned_due_date","workflowId":"flow","nodeId":"review","fromDays":-30,"toDays":0},
					{"kind":"date_window","source":"node_completed_date","workflowId":"flow","nodeId":"review","fromDays":0,"toDays":0}
				]`, conditions, true},
				{"legacy status without workflow", `[{"kind":"status","operator":"not_in","statusIds":["done"]}]`, "", true},
				{"explicit empty filter array with equalities", "[]", conditions, true},
				{"both match forms empty", "[]", `,"conditions":[]`, false},
				{"combined limit", manyFilters(19), conditions, true},
				{"combined beyond limit", manyFilters(20), conditions, false},
				{"null filters", "null", conditions, false},
				{"null filter", "[null]", conditions, false},
				{"duplicate category", `[{"kind":"status_category","operator":"in","categories":["done","done"]}]`, "", false},
				{"unknown category", `[{"kind":"status_category","operator":"in","categories":["closed"]}]`, "", false},
				{"empty category workflow", `[{"kind":"status_category","operator":"in","categories":["done"],"workflowId":""}]`, "", false},
				{"empty optional status workflow", `[{"kind":"status","operator":"in","statusIds":["done"],"workflowId":""}]`, "", false},
				{"unknown operator", `[{"kind":"status","operator":"eq","statusIds":["done"]}]`, "", false},
				{"forbidden node operator", `[{"kind":"active_node","operator":"","workflowId":"flow","nodeIds":["review"]}]`, "", false},
				{"aliased node IDs", `[{"kind":"workflow_node","workflowId":"flow","NodeIds":["review"]}]`, "", false},
				{"duplicate node IDs", `[{"kind":"workflow_node","workflowId":"flow","nodeIds":["review","review"]}]`, "", false},
				{"missing date start", `[{"kind":"date_window","source":"planned_due_date","toDays":0}]`, "", false},
				{"null date start", `[{"kind":"date_window","source":"planned_due_date","fromDays":null,"toDays":0}]`, "", false},
				{"fractional date start", `[{"kind":"date_window","source":"planned_due_date","fromDays":-1.5,"toDays":0}]`, "", false},
				{"reversed date bounds", `[{"kind":"date_window","source":"planned_due_date","fromDays":1,"toDays":0}]`, "", false},
				{"date out of range", `[{"kind":"date_window","source":"planned_due_date","fromDays":-366,"toDays":0}]`, "", false},
				{"forbidden empty date field", `[{"kind":"date_window","source":"planned_due_date","fieldId":"","fromDays":0,"toDays":0}]`, "", false},
				{"missing date field", `[{"kind":"date_window","source":"date_field","fromDays":0,"toDays":0}]`, "", false},
				{"missing completion node", `[{"kind":"date_window","source":"node_completed_date","workflowId":"flow","fromDays":0,"toDays":0}]`, "", false},
				{"missing planned start workflow", `[{"kind":"date_window","source":"node_planned_start_date","nodeId":"review","fromDays":0,"toDays":0}]`, "", false},
				{"forbidden planned due field", `[{"kind":"date_window","source":"node_planned_due_date","workflowId":"flow","nodeId":"review","fieldId":"","fromDays":0,"toDays":0}]`, "", false},
			} {
				t.Run(test.name, func(t *testing.T) {
					data, response := send(structuredTrigger(test.filters) + test.equalities)
					if !test.ok {
						if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_json") {
							t.Fatalf("expected invalid_json before storage, got %d %s", response.Code, response.Body.String())
						}
						return
					}
					if response.Code != http.StatusOK {
						t.Fatalf("unexpected response %d %s", response.Code, response.Body.String())
					}
					trigger, match := route.settings(data)
					if trigger.Collection == nil {
						t.Fatal("expected a collection schedule")
					}
					encoded, err := json.Marshal(trigger.Collection.Filters)
					var got, want []map[string]any
					if err != nil || json.Unmarshal(encoded, &got) != nil || json.Unmarshal([]byte(test.filters), &want) != nil || !reflect.DeepEqual(got, want) {
						t.Fatalf("forwarded filters %s, wanted %s", encoded, test.filters)
					}
					if (test.equalities == "" && len(match) != 0) ||
						(test.equalities == conditions && (len(match) != 1 || match[0].FieldID != "match" || string(match[0].Equals) != "false")) {
						t.Fatalf("unexpected equality conditions %+v", match)
					}
				})
			}
		})
	}
}

type collectionReadTestStore struct {
	automationTestService
	actor            authz.Subject
	projectID        string
	ruleID           string
	input            automationcontract.RecordPageQuery
	expectedRevision *int64
	samples          []automationcontract.AutomationCollectionSample
	previewed        bool
	listed           bool
}

func (s *collectionReadTestStore) PreviewAutomationCollection(_ context.Context, actor authz.Subject, _ string, projectID, ruleID string,
	expectedRevision *int64) (automationcontract.AutomationCollectionPreview, error) {
	s.actor, s.projectID, s.ruleID, s.previewed = actor, projectID, ruleID, true
	s.expectedRevision = expectedRevision
	if expectedRevision != nil && *expectedRevision != 3 {
		return automationcontract.AutomationCollectionPreview{}, &errs.Error{Status: http.StatusConflict, Code: "stale_revision", Message: "Rule changed"}
	}
	when := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	samples := s.samples
	if samples == nil {
		samples = []automationcontract.AutomationCollectionSample{{RecordID: "visible", Title: "Visible work item"}}
	}
	return automationcontract.AutomationCollectionPreview{NextScheduledFor: &when, FilterDate: "2026-11-26", Samples: samples}, nil
}

func (s *collectionReadTestStore) ListAutomationCollectionBatches(_ context.Context, actor authz.Subject, _ string, projectID, ruleID string, input automationcontract.RecordPageQuery) (automationcontract.AutomationCollectionBatchPage, error) {
	s.actor, s.projectID, s.ruleID, s.input, s.listed = actor, projectID, ruleID, input, true
	return automationcontract.AutomationCollectionBatchPage{Items: []automationcontract.AutomationCollectionBatch{}, NextCursor: "a994b1c8-0645-4c9b-ac99-446870213ccc"}, nil
}

func TestAutomationCollectionReadRoutes(t *testing.T) {
	const route = "/open/v1/projects/project/automation-rules/rule"
	data := &collectionReadTestStore{}
	server := signedInTestServer(t, data)
	request := func(suffix string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, route+suffix, nil))
		return response
	}
	response := request("/collection-preview")
	var preview automationcontract.AutomationCollectionPreview
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil || response.Code != http.StatusOK ||
		!data.previewed || data.expectedRevision != nil || preview.NextScheduledFor == nil || preview.FilterDate != "2026-11-26" ||
		len(preview.Samples) != 1 || preview.Samples[0].RecordID != "visible" ||
		strings.Contains(response.Body.String(), `"actionStatus"`) || strings.Contains(response.Body.String(), `"reasonCode"`) {
		t.Fatalf("collection preview: %d %s (%v)", response.Code, response.Body.String(), err)
	}
	if data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.projectID != "project" || data.ruleID != "rule" {
		t.Fatalf("unexpected collection preview scope %+v %s %s", data.actor, data.projectID, data.ruleID)
	}
	data.previewed = false
	for _, query := range []string{"?expectedRevision=0", "?expectedRevision=", "?expectedRevision=3.5", "?expectedRevision=3&expectedRevision=4"} {
		response := request("/collection-preview" + query)
		if response.Code != http.StatusBadRequest || data.previewed || !strings.Contains(response.Body.String(), "invalid_revision") {
			t.Fatalf("invalid preview revision reached storage: %d %s", response.Code, response.Body.String())
		}
	}
	response = request("/collection-preview?expectedRevision=3")
	if response.Code != http.StatusOK || !data.previewed || data.expectedRevision == nil || *data.expectedRevision != 3 {
		t.Fatalf("expected preview revision was not forwarded: %d %s", response.Code, response.Body.String())
	}
	response = request("/collection-preview?expectedRevision=2")
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "stale_revision") {
		t.Fatalf("stale preview should conflict: %d %s", response.Code, response.Body.String())
	}
	data.samples = []automationcontract.AutomationCollectionSample{
		{RecordID: "assigned", Title: "Assigned work item", ActionStatus: "would_apply"},
		{RecordID: "unassigned", Title: "Unassigned work item", ActionStatus: "skipped", ReasonCode: "automation_notification_no_recipients"},
	}
	response = request("/collection-preview?expectedRevision=3")
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil || response.Code != http.StatusOK ||
		!reflect.DeepEqual(preview.Samples, data.samples) || strings.Count(response.Body.String(), `"reasonCode"`) != 1 ||
		strings.Contains(response.Body.String(), `"recipients"`) {
		t.Fatalf("collection samples lost action status or included recipient information: %d %s (%v)", response.Code, response.Body, err)
	}
	for _, query := range []string{"?limit=0", "?limit=2&limit=3", "?cursor=one&cursor=two"} {
		if response := request("/collection-batches" + query); response.Code != http.StatusBadRequest || data.listed {
			t.Fatalf("invalid batch page reached storage: %d %s", response.Code, response.Body.String())
		}
	}
	const cursor = "442a6a57-6ca4-4e76-9d1d-8f610767a305"
	data.projectID, data.ruleID = "", ""
	response = request("/collection-batches?limit=12&cursor=" + cursor)
	var page automationcontract.AutomationCollectionBatchPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || response.Code != http.StatusOK ||
		!data.listed || data.input != (automationcontract.RecordPageQuery{Limit: 12, Cursor: cursor}) || page.Items == nil || page.NextCursor == "" {
		t.Fatalf("collection batches: %+v, %d %s (%v)", data.input, response.Code, response.Body.String(), err)
	}
	if data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.projectID != "project" || data.ruleID != "rule" {
		t.Fatalf("unexpected collection batch scope %+v %s %s", data.actor, data.projectID, data.ruleID)
	}
}
