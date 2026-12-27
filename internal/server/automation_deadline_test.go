package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const automationCollectionScheduled = "automation.collection_scheduled"

const automationSendNotification = "send_notification"

const automationSendChannelMessage = "send_channel_message"

const automationSendMetricDigest = "send_metric_digest"

type deadlineAutomationTestStore struct {
	automationTestService
	projectTemplateTestStore
	rule          automationmodel.AutomationRuleInput
	preview       automationmodel.AutomationPreviewInput
	previewResult automationmodel.AutomationPreview
}

func (s *deadlineAutomationTestStore) PutAutomationRule(_ context.Context, _ authz.Subject, _ string, _, _ string, rule automationmodel.AutomationRuleInput) (automationmodel.AutomationRule, error) {
	s.rule = rule
	return automationmodel.AutomationRule{}, nil
}

func (s *deadlineAutomationTestStore) PreviewAutomationRule(_ context.Context, _ authz.Subject, _ string, _, _ string, input automationmodel.AutomationPreviewInput) (automationmodel.AutomationPreview, error) {
	if s.previewResult.ActionKind != automationSendMetricDigest && input.EventID == "" && input.RecordID == "" {
		return automationmodel.AutomationPreview{}, &errs.Error{Code: "invalid_automation_preview_selector", Status: http.StatusBadRequest}
	}
	s.preview = input
	return s.previewResult, nil
}

func TestAutomationPreviewSelectorJSON(t *testing.T) {
	for _, input := range []struct {
		name, body, eventID, recordID, nodeID string
		errorCode                             string
	}{
		{"event", `{"eventId":"event","expectedRevision":2}`, "event", "", "", ""},
		{"record", `{"recordId":"record","expectedRevision":2}`, "", "record", "", ""},
		{"node on record", `{"recordId":"record","nodeId":"review","expectedRevision":2}`, "", "record", "review", ""},
		{"node on event", `{"eventId":"event","nodeId":"review"}`, "", "", "", "invalid_automation_preview_selector"},
		{"node without record", `{"nodeId":"review"}`, "", "", "", "invalid_automation_preview_selector"},
		{"empty node", `{"recordId":"record","nodeId":""}`, "", "", "", "invalid_node_id"},
		{"invalid node", `{"recordId":"record","nodeId":"bad node"}`, "", "", "", "invalid_node_id"},
		{"null node", `{"recordId":"record","nodeId":null}`, "", "", "", "invalid_json"},
		{"node list", `{"recordId":"record","nodeIds":["review","ship"]}`, "", "", "", "invalid_json"},
		{"both", `{"eventId":"event","recordId":"record"}`, "", "", "", "invalid_automation_preview_selector"},
		{"both with an empty value", `{"eventId":"","recordId":"record"}`, "", "", "", "invalid_automation_preview_selector"},
		{"null event", `{"eventId":null,"recordId":"record"}`, "", "", "", "invalid_json"},
		{"null record", `{"eventId":"event","recordId":null}`, "", "", "", "invalid_json"},
		{"neither", `{}`, "", "", "", "invalid_automation_preview_selector"},
	} {
		t.Run(input.name, func(t *testing.T) {
			data := &deadlineAutomationTestStore{}
			server := signedInTestServer(t, data)
			request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/project/automation-rules/rule:preview", strings.NewReader(input.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if input.errorCode == "" {
				if p := data.preview; response.Code != http.StatusOK || p.EventID != input.eventID || p.RecordID != input.recordID ||
					p.NodeID != input.nodeID || p.ExpectedRevision == nil || *p.ExpectedRevision != 2 {
					t.Fatalf("unexpected preview selector %+v, response %d %q", p, response.Code, response.Body.String())
				}
			} else if response.Code != http.StatusBadRequest || data.preview.ExpectedRevision != nil ||
				data.preview.EventID != "" || data.preview.RecordID != "" || data.preview.NodeID != "" ||
				!strings.Contains(response.Body.String(), input.errorCode) {
				t.Fatalf("invalid preview reached storage or returned the wrong error: %+v %s", data.preview, response.Body.String())
			}
		})
	}
}

func TestAutomationScheduledTriggerJSON(t *testing.T) {
	const trigger = `{"eventType":"work_item.date_reached","typeId":"task","deadline":{"source":"planned_due_date","localTime":"09:00","timeZone":"UTC"}}`
	const statusDwell = `{"eventType":"work_item.dwell_elapsed","typeId":"task","statusId":"in_progress","dwell":{"source":"status","durationMinutes":60}}`
	const nodeDwell = `{"eventType":"work_item.dwell_elapsed","typeId":"task","workflowId":"flow","nodeIds":["review"],"dwell":{"source":"node","durationMinutes":525600}}`
	const nodeStart = `{"eventType":"work_item.date_reached","typeId":"task","workflowId":"flow","deadline":{"source":"node_planned_start","localTime":"09:00","timeZone":"UTC"}}`
	const nodeDue = `{"eventType":"work_item.date_reached","typeId":"task","workflowId":"flow","deadline":{"source":"node_planned_due","localTime":"09:00","timeZone":"UTC"}}`
	const actions = `"actions":[{"kind":"set_fields","values":{"notes":"Due"}}]`
	nodeDwellAll := strings.Replace(nodeDwell, `"nodeIds":["review"],`, "", 1)
	nodeList := func(trigger, list string) string {
		return strings.TrimSuffix(trigger, "}") + `,"nodeIds":` + list + "}"
	}
	recurring := func(trigger, recurrence string) string {
		return strings.Replace(trigger, `"deadline":{`, `"deadline":{"recurrence":`+recurrence+",", 1)
	}
	const stopCondition = `{"fieldId":"done","operator":"eq","value":true}`
	stopConditionsOverLimit := "[" + strings.Repeat(stopCondition+",", 20) + stopCondition + "]"
	dateFieldTrigger := strings.Replace(trigger, `"deadline":{"source":"planned_due_date"`, `"fieldId":"review_date","deadline":{"source":"date_field"`, 1)
	selected := []string{"review", "ship"}
	idsAtLimit, quotedIDs := make([]string, 50), make([]string, 50)
	for i := range idsAtLimit {
		idsAtLimit[i] = "node-" + strconv.Itoa(i+1)
		quotedIDs[i] = strconv.Quote(idsAtLimit[i])
	}
	listAtLimit := "[" + strings.Join(quotedIDs, ",") + "]"
	preset := func(trigger string) string {
		return `{"id":"deadline","name":"Due","trigger":` + trigger + `,` + actions + `}`
	}
	for _, endpoint := range []struct {
		path    string
		body    func(string) string
		trigger func(*deadlineAutomationTestStore) automationmodel.AutomationTrigger
	}{
		{
			"/open/v1/projects/project/automation-rules/rule",
			func(trigger string) string {
				return `{"name":"Due","installationId":"executor","enabled":true,"trigger":` + trigger + `,` + actions + `}`
			},
			func(data *deadlineAutomationTestStore) automationmodel.AutomationTrigger { return data.rule.Trigger },
		},
		{
			"/open/v1/projects/project/configuration",
			func(trigger string) string {
				return `{"revision":2,"automationTemplates":[` + preset(trigger) + `]}`
			},
			func(data *deadlineAutomationTestStore) automationmodel.AutomationTrigger {
				return data.configurationTestStore.published.AutomationTemplates[0].Trigger
			},
		},
		{
			"/open/v1/templates/configured/draft",
			func(trigger string) string {
				return `{"name":"Template","draftRevision":1,"definition":{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"workflows":[],"forms":[]},"automationTemplates":[` +
					preset(trigger) + `]}`
			},
			func(data *deadlineAutomationTestStore) automationmodel.AutomationTrigger {
				return (*data.draft.AutomationTemplates)[0].Trigger
			},
		},
	} {
		t.Run(endpoint.path, func(t *testing.T) {
			data := &deadlineAutomationTestStore{}
			server := signedInTestServer(t, data)
			for _, input := range []struct {
				name, trigger, source, workflowID, statusID, fieldID string
				status                                               int
				offsetDays                                           int
				dwell                                                *automationmodel.AutomationDwell
				recurrence                                           *automationmodel.AutomationDeadlineRecurrence
				nodeIDs                                              []string
			}{
				{name: "default offset", trigger: trigger, source: "planned_due_date", status: http.StatusOK},
				{name: "signed offset", trigger: strings.Replace(trigger, `"localTime"`, `"offsetDays":-3,"localTime"`, 1),
					source: "planned_due_date", status: http.StatusOK, offsetDays: -3},
				{name: "node start with fixed node", trigger: `{"eventType":"work_item.date_reached","typeId":"task","workflowId":"flow","nodeIds":["review"],"deadline":{"source":"node_planned_start","localTime":"09:00","timeZone":"UTC"}}`,
					source: "node_planned_start", workflowID: "flow", nodeIDs: []string{"review"}, status: http.StatusOK},
				{name: "node due across workflow", trigger: nodeDue,
					source: "node_planned_due", workflowID: "flow", status: http.StatusOK},
				{name: "node start with list", trigger: nodeList(nodeStart, `["review","ship"]`),
					source: "node_planned_start", workflowID: "flow", status: http.StatusOK, nodeIDs: selected},
				{name: "node due with list at limit", trigger: nodeList(nodeDue, listAtLimit),
					source: "node_planned_due", workflowID: "flow", status: http.StatusOK, nodeIDs: idsAtLimit},
				{name: "recurring planned due", trigger: recurring(trigger, `{"everyDays":1}`),
					source: "planned_due_date", status: http.StatusOK, recurrence: &automationmodel.AutomationDeadlineRecurrence{EveryDays: 1}},
				{name: "recurring date field", trigger: recurring(dateFieldTrigger, `{"everyDays":365}`),
					source: "date_field", fieldID: "review_date", status: http.StatusOK, recurrence: &automationmodel.AutomationDeadlineRecurrence{EveryDays: 365}},
				{name: "recurring node due with stop conditions", trigger: recurring(nodeList(nodeDue, `["review","ship"]`),
					`{"everyDays":7,"stopWhen":[{"fieldId":"done","operator":"eq","value":false},{"fieldId":"progress","operator":"eq","value":0}]}`),
					source: "node_planned_due", workflowID: "flow", status: http.StatusOK, nodeIDs: selected,
					recurrence: &automationmodel.AutomationDeadlineRecurrence{EveryDays: 7, StopWhen: []automationmodel.AutomationCondition{
						{FieldID: "done", Operator: "eq", Value: json.RawMessage(`false`)}, {FieldID: "progress", Operator: "eq", Value: json.RawMessage(`0`)},
					}}},
				{name: "recurrence null", trigger: recurring(trigger, `null`), status: http.StatusBadRequest},
				{name: "recurrence unknown property", trigger: recurring(trigger, `{"everyDays":1,"unknown":1}`), status: http.StatusBadRequest},
				{name: "recurrence duplicate property", trigger: recurring(trigger, `{"everyDays":1,"EveryDays":2}`), status: http.StatusBadRequest},
				{name: "recurrence missing interval", trigger: recurring(trigger, `{}`), status: http.StatusBadRequest},
				{name: "recurrence null interval", trigger: recurring(trigger, `{"everyDays":null}`), status: http.StatusBadRequest},
				{name: "recurrence low interval", trigger: recurring(trigger, `{"everyDays":0}`), status: http.StatusBadRequest},
				{name: "recurrence high interval", trigger: recurring(trigger, `{"everyDays":366}`), status: http.StatusBadRequest},
				{name: "recurrence fraction", trigger: recurring(trigger, `{"everyDays":1.5}`), status: http.StatusBadRequest},
				{name: "recurrence exponent", trigger: recurring(trigger, `{"everyDays":1e0}`), status: http.StatusBadRequest},
				{name: "recurrence null conditions", trigger: recurring(trigger, `{"everyDays":1,"stopWhen":null}`), status: http.StatusBadRequest},
				{name: "recurrence empty conditions", trigger: recurring(trigger, `{"everyDays":1,"stopWhen":[]}`), status: http.StatusBadRequest},
				{name: "recurrence conditions over limit", trigger: recurring(trigger, `{"everyDays":1,"stopWhen":`+stopConditionsOverLimit+"}"), status: http.StatusBadRequest},
				{name: "recurrence invalid stop condition field", trigger: recurring(trigger, `{"everyDays":1,"stopWhen":[{"fieldId":"","operator":"eq","value":true}]}`), status: http.StatusBadRequest},
				{name: "recurrence stop condition missing value", trigger: recurring(trigger, `{"everyDays":1,"stopWhen":[{"fieldId":"done"}]}`), status: http.StatusBadRequest},
				{name: "recurrence stop condition unknown property", trigger: recurring(trigger, `{"everyDays":1,"stopWhen":[{"fieldId":"done","operator":"eq","value":true,"unknown":true}]}`), status: http.StatusBadRequest},
				{name: "recurrence stop condition null value", trigger: recurring(trigger, `{"everyDays":1,"stopWhen":[{"fieldId":"done","operator":"eq","value":null}]}`), status: http.StatusBadRequest},
				{name: "recurrence stop condition nonscalar value", trigger: recurring(trigger, `{"everyDays":1,"stopWhen":[{"fieldId":"done","operator":"eq","value":[true]}]}`), status: http.StatusBadRequest},
				{name: "status dwell", trigger: statusDwell, statusID: "in_progress", status: http.StatusOK,
					dwell: &automationmodel.AutomationDwell{Source: "status", DurationMinutes: 60}},
				{name: "status dwell with workflow", trigger: strings.Replace(statusDwell, `"dwell"`, `"workflowId":"flow","dwell"`, 1),
					workflowID: "flow", statusID: "in_progress", status: http.StatusOK, dwell: &automationmodel.AutomationDwell{Source: "status", DurationMinutes: 60}},
				{name: "node dwell", trigger: nodeDwell, workflowID: "flow", nodeIDs: []string{"review"}, status: http.StatusOK,
					dwell: &automationmodel.AutomationDwell{Source: "node", DurationMinutes: 525600}},
				{name: "node dwell without node selector", trigger: nodeDwellAll,
					workflowID: "flow", status: http.StatusOK, dwell: &automationmodel.AutomationDwell{Source: "node", DurationMinutes: 525600}},
				{name: "node dwell with list", trigger: nodeList(nodeDwellAll, `["review","ship"]`),
					workflowID: "flow", status: http.StatusOK, dwell: &automationmodel.AutomationDwell{Source: "node", DurationMinutes: 525600}, nodeIDs: selected},
				{name: "reject node-completed list", trigger: nodeList(`{"eventType":"work_item.node_completed","typeId":"task","workflowId":"flow"}`, `["review"]`), status: http.StatusBadRequest},
				{name: "reject status dwell list", trigger: nodeList(statusDwell, `["review"]`), status: http.StatusBadRequest},
				{name: "reject planned due list", trigger: nodeList(trigger, `["review"]`), status: http.StatusBadRequest},
				{name: "reject date field list", trigger: nodeList(strings.Replace(trigger, `"planned_due_date"`, `"date_field"`, 1), `["review"]`), status: http.StatusBadRequest},
				{name: "reject scalar node in dwell", trigger: strings.Replace(nodeDwell, `"nodeIds":["review"]`, `"nodeId":"review"`, 1), status: http.StatusBadRequest},
				{name: "reject list with empty scalar", trigger: nodeList(strings.Replace(nodeDue, `"workflowId"`, `"nodeId":"","workflowId"`, 1), `["review"]`), status: http.StatusBadRequest},
				{name: "reject node date list with empty field", trigger: nodeList(strings.Replace(nodeDue, `"workflowId"`, `"fieldId":"","workflowId"`, 1), `["review"]`), status: http.StatusBadRequest},
				{name: "reject node date list with empty status", trigger: nodeList(strings.Replace(nodeDue, `"workflowId"`, `"statusId":"","workflowId"`, 1), `["review"]`), status: http.StatusBadRequest},
				{name: "reject node date list with dwell object", trigger: nodeList(strings.Replace(nodeDue, `"deadline"`, `"dwell":{"source":"node","durationMinutes":5},"deadline"`, 1), `["review"]`), status: http.StatusBadRequest},
				{name: "reject node date list with null dwell", trigger: nodeList(strings.Replace(nodeDue, `"deadline"`, `"dwell":null,"deadline"`, 1), `["review"]`), status: http.StatusBadRequest},
				{name: "reject node dwell list with deadline object", trigger: nodeList(strings.Replace(nodeDwellAll, `"dwell"`, `"deadline":{"source":"planned_due_date","localTime":"09:00","timeZone":"UTC"},"dwell"`, 1), `["review"]`), status: http.StatusBadRequest},
				{name: "reject node dwell list with null deadline", trigger: nodeList(strings.Replace(nodeDwellAll, `"dwell"`, `"deadline":null,"dwell"`, 1), `["review"]`), status: http.StatusBadRequest},
				{name: "reject empty selectors on node date", trigger: strings.Replace(nodeDue, `"deadline"`, `"fieldId":"","statusId":"","deadline"`, 1), status: http.StatusBadRequest},
				{name: "reject list without workflow", trigger: nodeList(strings.Replace(nodeDue, `"workflowId":"flow",`, "", 1), `["review"]`), status: http.StatusBadRequest},
				{name: "reject list with malformed workflow", trigger: nodeList(strings.Replace(nodeDue, `"flow"`, `"bad id"`, 1), `["review"]`), status: http.StatusBadRequest},
				{name: "reject null list", trigger: nodeList(nodeDue, `null`), status: http.StatusBadRequest},
				{name: "reject empty list", trigger: nodeList(nodeDue, `[]`), status: http.StatusBadRequest},
				{name: "reject too many nodes", trigger: nodeList(nodeDue, strings.TrimSuffix(listAtLimit, "]")+`,"extra"]`), status: http.StatusBadRequest},
				{name: "reject non-array list", trigger: nodeList(nodeDue, `"review"`), status: http.StatusBadRequest},
				{name: "reject null list element", trigger: nodeList(nodeDue, `["review",null]`), status: http.StatusBadRequest},
				{name: "reject invalid ID", trigger: nodeList(nodeDue, `["review","not valid"]`), status: http.StatusBadRequest},
				{name: "reject repeated node", trigger: nodeList(nodeDue, `["review","review"]`), status: http.StatusBadRequest},
				{name: "reject aliased duplicate list", trigger: nodeList(nodeDue, `["review"],"NodeIds":["ship"]`), status: http.StatusBadRequest},
				{name: "status dwell empty forbidden node", trigger: strings.Replace(statusDwell, `"dwell"`, `"nodeId":"","dwell"`, 1), status: http.StatusBadRequest},
				{name: "status dwell empty forbidden field", trigger: strings.Replace(statusDwell, `"dwell"`, `"fieldId":"","dwell"`, 1), status: http.StatusBadRequest},
				{name: "node dwell empty forbidden status", trigger: strings.Replace(nodeDwell, `"dwell"`, `"statusId":"","dwell"`, 1), status: http.StatusBadRequest},
				{name: "node dwell empty forbidden field", trigger: strings.Replace(nodeDwell, `"dwell"`, `"fieldId":"","dwell"`, 1), status: http.StatusBadRequest},
				{name: "status dwell empty optional workflow", trigger: strings.Replace(statusDwell, `"dwell"`, `"workflowId":"","dwell"`, 1), status: http.StatusBadRequest},
				{name: "node dwell empty node list", trigger: strings.Replace(nodeDwell, `"nodeIds":["review"]`, `"nodeIds":[]`, 1), status: http.StatusBadRequest},
				{name: "reject empty date field", trigger: strings.Replace(trigger, `"deadline"`, `"fieldId":"","deadline"`, 1), status: http.StatusBadRequest},
				{name: "dwell unknown property", trigger: strings.Replace(statusDwell, `"durationMinutes"`, `"days":2,"durationMinutes"`, 1), status: http.StatusBadRequest},
				{name: "dwell duplicate duration", trigger: strings.Replace(statusDwell, `"durationMinutes":60`, `"durationMinutes":60,"DurationMinutes":1`, 1), status: http.StatusBadRequest},
				{name: "dwell null duration", trigger: strings.Replace(statusDwell, `"durationMinutes":60`, `"durationMinutes":null`, 1), status: http.StatusBadRequest},
				{name: "dwell fractional duration", trigger: strings.Replace(statusDwell, `"durationMinutes":60`, `"durationMinutes":1.5`, 1), status: http.StatusBadRequest},
				{name: "unknown property", trigger: strings.Replace(trigger, `"localTime"`, `"minutes":0,"localTime"`, 1), status: http.StatusBadRequest},
				{name: "duplicate property", trigger: strings.Replace(trigger, `"timeZone":"UTC"`, `"timeZone":"UTC","TimeZone":"Asia/Shanghai"`, 1), status: http.StatusBadRequest},
				{name: "null offset", trigger: strings.Replace(trigger, `"localTime"`, `"offsetDays":null,"localTime"`, 1), status: http.StatusBadRequest},
			} {
				t.Run(input.name, func(t *testing.T) {
					request := httptest.NewRequest(http.MethodPut, endpoint.path, strings.NewReader(endpoint.body(input.trigger)))
					request.Header.Set("Content-Type", "application/json")
					response := httptest.NewRecorder()
					server.ServeHTTP(response, request)
					if response.Code != input.status {
						t.Fatalf("got %d %q, want %d", response.Code, response.Body.String(), input.status)
					}
					if input.status == http.StatusBadRequest && !strings.Contains(response.Body.String(), "invalid_json") {
						t.Fatalf("expected request validation before storage, got %s", response.Body.String())
					}
					if input.status == http.StatusOK {
						got := endpoint.trigger(data)
						if input.dwell != nil {
							if got.Dwell == nil || *got.Dwell != *input.dwell || got.Deadline != nil {
								t.Fatalf("forwarded trigger %+v, want dwell %+v", got, input.dwell)
							}
						} else {
							want := &automationmodel.AutomationDeadline{Source: input.source, LocalTime: "09:00", TimeZone: "UTC", OffsetDays: input.offsetDays, Recurrence: input.recurrence}
							if !reflect.DeepEqual(got.Deadline, want) || got.Dwell != nil {
								t.Fatalf("forwarded trigger %+v, want deadline %+v", got, want)
							}
						}
						if got.WorkflowID != input.workflowID || got.NodeID != "" || got.StatusID != input.statusID {
							t.Fatalf("forwarded workflow/node/status %q/%q/%q, want %q/%q/%q",
								got.WorkflowID, got.NodeID, got.StatusID, input.workflowID, "", input.statusID)
						}
						if got.FieldID != input.fieldID {
							t.Fatalf("forwarded fieldId %q, want %q", got.FieldID, input.fieldID)
						}
						if !slices.Equal(got.NodeIDs, input.nodeIDs) {
							t.Fatalf("forwarded nodeIds %v, want %v", got.NodeIDs, input.nodeIDs)
						}
					}
				})
			}
		})
	}
}

func TestAutomationPresetsAreNotDefinitionMembers(t *testing.T) {
	const definitions = `{"revision":1,"types":[],"fields":[],"roles":[],"relations":[],"workflows":[],"forms":[],"automationTemplates":[]}`
	server := signedInTestServer(t, &deadlineAutomationTestStore{})
	for _, input := range []struct{ path, body string }{
		{"/open/v1/templates/configured/draft", `{"name":"Template","draftRevision":1,"definition":` + definitions + `}`},
		{"/open/v1/projects/project/definition-draft", `{"revision":0,"baseProjectRevision":1,"configuration":` + definitions + `}`},
	} {
		t.Run(input.path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPut, input.path, strings.NewReader(input.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_json") {
				t.Fatalf("unexpected response %d %s", response.Code, response.Body.String())
			}
		})
	}
}
