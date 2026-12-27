package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

func TestAutomationNotificationAuthoringJSON(t *testing.T) {
	const event = `{"eventType":"work_item.created","typeId":"task"}`
	const node = `{"eventType":"work_item.node_completed","typeId":"task","nodeId":"review","workflowId":"flow"}`
	const activated = `{"eventType":"work_item.node_activated","typeId":"task","workflowId":"flow"}`
	const assignees = `{"eventType":"work_item.assignees_changed","typeId":"task"}`
	const actorNotification = `{"kind":"send_notification","recipients":[{"kind":"trigger_actor"},{"kind":"record_assignees"}],"notificationTemplate":{"title":"  请检查 <反馈>  ","fields":[{"label":"优先级","fieldId":"priority"}]}}`
	const deadline = `{"eventType":"work_item.date_reached","typeId":"task","deadline":{"source":"planned_due_date","localTime":"09:00","timeZone":"UTC"}}`
	const dwell = `{"eventType":"work_item.dwell_elapsed","typeId":"task","statusId":"in_progress","dwell":{"source":"status","durationMinutes":60}}`
	const collection = `{"eventType":"automation.collection_scheduled","typeId":"task","collection":{"frequency":"day","every":1,"startDate":"2026-11-26","localTime":"09:00","timeZone":"UTC","filters":[{"kind":"status_category","operator":"not_in","categories":["done"]}]}}`
	const notification = `{"kind":"send_notification", "recipients":[{"kind":"record_assignees"}],"notificationTemplate":{"title":"  请检查 <反馈>  "}}`
	const newAssigneeNotification = `{"kind":"send_notification","recipients":[{"kind":"record_assignees","addedOnly":true}],"notificationTemplate":{"title":"  请检查 <反馈>  "}}`
	const nodeNotification = `{"kind":"send_notification", "recipients":[{"kind":"trigger_node_assignees"}],"notificationTemplate":{"title":"  请检查 <反馈>  "}}`
	const nodeStart = `{"eventType":"work_item.date_reached","typeId":"task","workflowId":"flow","nodeIds":["review"],"deadline":{"source":"node_planned_start","localTime":"09:00","timeZone":"UTC"}}`
	const recurringNodeDue = `{"eventType":"work_item.date_reached","typeId":"task","workflowId":"flow","nodeIds":["review","ship"],"deadline":{"source":"node_planned_due","localTime":"09:00","timeZone":"UTC","recurrence":{"everyDays":2}}}`
	const nodeDwell = `{"eventType":"work_item.dwell_elapsed","typeId":"task","workflowId":"flow","nodeIds":["review"],"dwell":{"source":"node","durationMinutes":60}}`
	makePreset := func(trigger, action string) string {
		return `{"id":"reminder","name":"提醒","trigger":` + trigger + `,"actions":[` + action + "]}"
	}
	for _, route := range []struct {
		path    string
		body    func(trigger, action string) string
		actions func(*deadlineAutomationTestStore) []automationmodel.AutomationAction
	}{
		{
			path: "/open/v1/projects/project/automation-rules/rule",
			body: func(trigger, action string) string {
				return `{"name":"提醒","installationId":"executor","enabled":true,"trigger":` + trigger + `,"actions":[` + action + "]}"
			},
			actions: func(data *deadlineAutomationTestStore) []automationmodel.AutomationAction { return data.rule.Actions },
		},
		{
			path: "/open/v1/projects/project/configuration",
			body: func(trigger, action string) string {
				return `{"revision":2,"automationTemplates":[` + makePreset(trigger, action) + "]}"
			},
			actions: func(data *deadlineAutomationTestStore) []automationmodel.AutomationAction {
				presets := data.configurationTestStore.published.AutomationTemplates
				if len(presets) == 0 {
					return nil
				}
				return presets[0].Actions
			},
		},
		{
			path: "/open/v1/templates/configured/draft",
			body: func(trigger, action string) string {
				return `{"name":"模板","draftRevision":1,"automationTemplates":[` + makePreset(trigger, action) + "]}"
			},
			actions: func(data *deadlineAutomationTestStore) []automationmodel.AutomationAction {
				presets := data.draft.AutomationTemplates
				if presets == nil || len(*presets) == 0 {
					return nil
				}
				return (*presets)[0].Actions
			},
		},
	} {
		t.Run(route.path, func(t *testing.T) {
			for _, test := range []struct {
				name, trigger, action string
				kind, message         string
			}{
				{"event", event, notification, "send_notification", "  请检查 <反馈>  "},
				{"node", node, notification, "send_notification", "  请检查 <反馈>  "},
				{"deadline", deadline, notification, "send_notification", "  请检查 <反馈>  "},
				{"dwell", dwell, notification, "send_notification", "  请检查 <反馈>  "},
				{"node completion assignees", node, nodeNotification, "send_notification", "  请检查 <反馈>  "},
				{"activated node assignees with workflow-wide selection", activated, nodeNotification, "send_notification", "  请检查 <反馈>  "},
				{"record assignee change", assignees, actorNotification, "send_notification", "  请检查 <反馈>  "},
				{"new assignees", assignees, newAssigneeNotification, "send_notification", "  请检查 <反馈>  "},
				{"new assignees with unrelated event", event, newAssigneeNotification, "", ""},
				{"new assignees with unrelated selector", assignees, strings.Replace(newAssigneeNotification, "record_assignees", "followers", 1), "", ""},
				{"creation cannot target actor", event, actorNotification, "", ""},
				{"deadline cannot target actor", deadline, actorNotification, "", ""},
				{"dwell cannot target actor", dwell, actorNotification, "", ""},
				{"collection cannot target actor", collection, actorNotification, "", ""},
				{"node start assignees", nodeStart, nodeNotification, "send_notification", "  请检查 <反馈>  "},
				{"recurring node due assignees", recurringNodeDue, nodeNotification, "send_notification", "  请检查 <反馈>  "},
				{"node dwell assignees", nodeDwell, nodeNotification, "send_notification", "  请检查 <反馈>  "},
				{"node dwell list", strings.Replace(nodeDwell, `"nodeIds":["review"]`, `"nodeIds":["review","ship"]`, 1), nodeNotification, "send_notification", "  请检查 <反馈>  "},
				{"node completion missing workflow", strings.Replace(node, `,"workflowId":"flow"`, "", 1), nodeNotification, "", ""},
				{"node completion missing selector", strings.Replace(node, `"nodeId":"review",`, "", 1), nodeNotification, "", ""},
				{"node completion list", strings.Replace(node, `"nodeId":"review"`, `"nodeIds":["review"]`, 1), nodeNotification, "", ""},
				{"node completion invalid selector", strings.Replace(node, `"nodeId":"review"`, `"nodeId":""`, 1), nodeNotification, "", ""},
				{"node date all nodes", strings.Replace(nodeStart, `"nodeIds":["review"],`, "", 1), nodeNotification, "", ""},
				{"node date rejects scalar node", strings.Replace(recurringNodeDue, `"nodeIds"`, `"nodeId":"review","nodeIds"`, 1), nodeNotification, "", ""},
				{"node date invalid list", strings.Replace(recurringNodeDue, `["review","ship"]`, `["review","review"]`, 1), nodeNotification, "", ""},
				{"record date with node selectors", strings.Replace(nodeStart, "node_planned_start", "planned_due_date", 1), nodeNotification, "", ""},
				{"node dwell all nodes", strings.Replace(nodeDwell, `"nodeIds":["review"],`, "", 1), nodeNotification, "", ""},
				{"node dwell invalid workflow", strings.Replace(nodeDwell, `"workflowId":"flow"`, `"workflowId":"bad workflow"`, 1), nodeNotification, "", ""},
				{"status dwell with node selectors", strings.Replace(nodeDwell, `"source":"node"`, `"source":"status"`, 1), nodeNotification, "", ""},
				{"creation notification with node recipient", event, nodeNotification, "", ""},
				{"collection notification with node recipient", collection, nodeNotification, "", ""},
				{"record assignee deadline can select all nodes", strings.Replace(nodeStart, `"nodeIds":["review"],`, "", 1), notification, "send_notification", "  请检查 <反馈>  "},
				{"record assignee recurrence preserves JSON numbers", strings.Replace(recurringNodeDue, `"everyDays":2`, `"everyDays":2,"stopWhen":[{"fieldId":"limit","operator":"eq","value":1e1000}]`, 1), notification, "send_notification", "  请检查 <反馈>  "},
				{"trimmed maximum", event, strings.Replace(notification, "请检查 <反馈>", strings.Repeat("改", 500), 1), "send_notification", "  " + strings.Repeat("改", 500) + "  "},
				{"collection record assignees", collection, notification, "send_notification", "  请检查 <反馈>  "},
				{"collection notification still requires filters", strings.Replace(collection, `,"filters":[{"kind":"status_category","operator":"not_in","categories":["done"]}]`, "", 1), notification, "", ""},
				{"empty message", event, strings.Replace(notification, "请检查 <反馈>", "", 1), "", ""},
				{"too long", event, strings.Replace(notification, "请检查 <反馈>", strings.Repeat("改", 501), 1), "", ""},
				{"null character", event, strings.Replace(notification, "请检查 <反馈>", `\u0000`, 1), "", ""},
				{"nonscalar title", event, strings.Replace(notification, `"  请检查 <反馈>  "`, `["text"]`, 1), "", ""},
				{"null template", event, `{"kind":"send_notification","recipients":[{"kind":"record_assignees"}],"notificationTemplate":null}`, "", ""},
				{"missing template", event, `{"kind":"send_notification","recipients":[{"kind":"record_assignees"}]}`, "", ""},
				{"missing target", event, `{"kind":"send_notification","notificationTemplate":{"title":"text"}}`, "", ""},
				{"custom target", event, strings.Replace(notification, "record_assignees", "all_project_members", 1), "", ""},
				{"duplicate selector kind", assignees, strings.Replace(actorNotification, "trigger_actor", "record_assignees", 1), "", ""},
				{"unknown recipient key", event, strings.Replace(notification, `"kind":"record_assignees"`, `"kind":"record_assignees","groupIds":["group"]`, 1), "", ""},
				{"unknown field key", assignees, strings.Replace(actorNotification, `"label":"优先级"`, `"label":"优先级","value":"ignored"`, 1), "", ""},
				{"invalid reference", event, strings.Replace(notification, "请检查 <反馈>", "{{notAReference}}", 1), "", ""},
				{"duplicate recipient property", event, strings.Replace(notification, `"recipients"`, `"recipients":[{"kind":"record_assignees"}],"Recipients"`, 1), "", ""},
				{"extra values", event, strings.TrimSuffix(notification, "}") + `,"values":{}}`, "", ""},
				{"extra selector", event, strings.TrimSuffix(notification, "}") + `,"workflowId":""}`, "", ""},
				{"other action fields", event, strings.TrimSuffix(notification, "}") + `,"title":"","typeId":""}`, "", ""},
				{"notification property on set_fields", event, `{"kind":"set_fields","values":{"notes":null},"message":""}`, "", ""},
				{"clear optional fields", event, `{"kind":"set_fields","values":{"notes":null}}`, "set_fields", ""},
				{"existing collection action", collection, `{"kind":"set_fields","values":{"notes":null}}`, "set_fields", ""},
				{"create", event, `{"kind":"create_record","typeId":"task","title":"Task"}`, "create_record", ""},
				{"transition", event, `{"kind":"transition_status","workflowId":"flow","fromStatusId":"start","toStatusId":"done"}`, "transition_status", ""},
				{"transition without workflow", event, `{"kind":"transition_status","fromStatusId":"start","toStatusId":"done"}`, "transition_status", ""},
				{"empty transition workflow", event, `{"kind":"transition_status","workflowId":"","fromStatusId":"start","toStatusId":"done"}`, "", ""},
				{"null transition workflow", event, `{"kind":"transition_status","workflowId":null,"fromStatusId":"start","toStatusId":"done"}`, "", ""},
				{"invalid transition workflow", event, `{"kind":"transition_status","workflowId":"bad flow","fromStatusId":"start","toStatusId":"done"}`, "", ""},
			} {
				t.Run(test.name, func(t *testing.T) {
					data := &deadlineAutomationTestStore{}
					server := testServer(t, data)
					req := httptest.NewRequest(http.MethodPut, route.path, strings.NewReader(route.body(test.trigger, test.action)))
					req.Header.Set("Authorization", "Bearer "+testToken)
					req.Header.Set("Content-Type", "application/json")
					res := httptest.NewRecorder()
					server.ServeHTTP(res, req)
					actions := route.actions(data)
					if test.kind == "" {
						if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_json"`) || len(actions) != 0 {
							t.Fatalf("invalid action reached Store: status=%d %s, actions=%+v", res.Code, res.Body, actions)
						}
						return
					}
					if len(actions) != 1 {
						t.Fatalf("expected one action, got %+v: %s", actions, res.Body)
					}
					got := actions[0]
					var title, recipient string
					if got.NotificationTemplate != nil {
						title = got.NotificationTemplate.Title
					}
					if len(got.Recipients) > 0 {
						recipient = got.Recipients[0].Kind
					}
					var expectedRecipient string
					if test.kind == "send_notification" {
						expectedRecipient = "record_assignees"
						switch test.action {
						case nodeNotification:
							expectedRecipient = "trigger_node_assignees"
						case actorNotification:
							expectedRecipient = "trigger_actor"
						}
					}
					addedOnly := len(got.Recipients) > 0 && got.Recipients[0].AddedOnly
					if res.Code != http.StatusOK || got.Kind != test.kind || title != test.message || recipient != expectedRecipient ||
						addedOnly != (test.action == newAssigneeNotification) {
						t.Fatalf("valid action did not reach the common Store intake: status=%d %s, actions=%+v", res.Code, res.Body, actions)
					}
				})
			}
		})
	}
}

func TestNodeAssigneeNotificationEventPreviewTransport(t *testing.T) {
	data := &deadlineAutomationTestStore{previewResult: automationmodel.AutomationPreview{
		RuleID: "rule", RuleRevision: 2, EventID: "node-event", SourceRecordID: "record",
		SourceNodeID: "review", SourceNodeAttempt: 3, ActionKind: "send_notification", Status: "would_apply",
		RecipientResolution: []automationmodel.AutomationNotificationRecipientResolution{{
			Kind: "trigger_node_assignees", MemberIDs: []string{"member"},
			Skipped: []automationmodel.AutomationNotificationRecipientSkip{{MemberID: "former-member", ReasonCode: "not_project_member"}},
		}},
	}}
	server := testServer(t, data)
	req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/project/automation-rules/rule:preview",
		strings.NewReader(`{"eventId":"node-event","expectedRevision":2}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	var result automationmodel.AutomationPreview
	if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || data.preview.EventID != "node-event" || result.EventID != "node-event" ||
		result.SourceNodeID != "review" || result.SourceNodeAttempt != 3 || result.ActionKind != "send_notification" ||
		strings.Contains(res.Body.String(), `"scheduledFor"`) || len(result.RecipientResolution) != 1 ||
		len(result.RecipientResolution[0].MemberIDs) != 1 || result.RecipientResolution[0].MemberIDs[0] != "member" ||
		len(result.RecipientResolution[0].Skipped) != 1 || result.RecipientResolution[0].Skipped[0].ReasonCode != "not_project_member" {
		t.Fatalf("node completion preview did not preserve its event and attempt projection: %+v %d %s", data.preview, res.Code, res.Body)
	}
}

type automationMultiStepTestStore struct {
	deadlineAutomationTestStore
	runs automationmodel.AutomationRunPage
}

func (s *automationMultiStepTestStore) PutAutomationRule(_ context.Context, _ authz.Subject, _ string, projectID, ruleID string, input automationmodel.AutomationRuleInput) (automationmodel.AutomationRule, error) {
	s.rule = input
	actions, err := automationmodel.NormalizeActions(input.Actions)
	if err != nil {
		return automationmodel.AutomationRule{}, err
	}
	match, err := automationmodel.NormalizeConditionMatch(input.ConditionMatch)
	if err != nil {
		return automationmodel.AutomationRule{}, err
	}
	return automationmodel.AutomationRule{
		ID: ruleID, ProjectID: projectID, Revision: input.ExpectedRevision + 1, Name: input.Name,
		InstallationID: input.InstallationID, Enabled: input.Enabled, Trigger: input.Trigger,
		ConditionMatch: match, Conditions: automationmodel.NormalizeConditions(input.Conditions), Actions: actions,
	}, nil
}

func (s *automationMultiStepTestStore) ListAutomationRuns(_ context.Context, _ authz.Subject, _ string, _, _ string, _ automationmodel.RecordPageQuery) (automationmodel.AutomationRunPage, error) {
	return s.runs, nil
}

func TestAutomationMultiStepAndConditionsHTTP(t *testing.T) {
	const trigger = `{"eventType":"work_item.created","typeId":"task"}`
	const setFields = `{"kind":"set_fields","values":{"notes":"ready"}}`
	const setDates = `{"kind":"set_dates","startDate":"2026-06-01","dueDate":"2026-06-10"}`

	t.Run("action list is required and bounded", func(t *testing.T) {
		data := &automationMultiStepTestStore{}
		server := testServer(t, data)
		prefix := `{"name":"检查动作","installationId":"executor","enabled":true,"trigger":` + trigger
		for _, fields := range []string{
			"", `,"actions":null`, `,"actions":[]`, `,"actions":` + setFields,
			`,"actions":[` + strings.Repeat(setFields+",", 10) + setFields + `]`,
		} {
			body := prefix + fields + "}"
			res := sendPanoramaMetricRequest(t, server, http.MethodPut, automationChannelRulePath, body, testToken, http.StatusBadRequest)
			if !strings.Contains(res.Body.String(), `"invalid_json"`) || data.rule.Name != "" {
				t.Fatalf("invalid action list reached storage or returned the wrong error: %s %s", body, res.Body)
			}
		}
	})

	t.Run("one action with default match and operator", func(t *testing.T) {
		data := &automationMultiStepTestStore{}
		server := testServer(t, data)
		body := `{"name":"单步","installationId":"executor","enabled":true,"trigger":` + trigger +
			`,"conditions":[{"fieldId":"priority","value":"high"}],"actions":[` + setFields + `]}`
		req := httptest.NewRequest(http.MethodPut, "/open/v1/projects/project/automation-rules/rule", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d %s", res.Code, res.Body)
		}
		var rule automationmodel.AutomationRule
		decoder := json.NewDecoder(res.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&rule); err != nil {
			t.Fatal(err)
		}
		if len(rule.Actions) != 1 || rule.ConditionMatch != "all" || rule.Actions[0].Kind != "set_fields" ||
			len(rule.Conditions) != 1 || rule.Conditions[0].Operator != "eq" || string(rule.Conditions[0].Value) != `"high"` {
			t.Fatalf("unexpected single-step rule projection: %+v", rule)
		}
	})

	t.Run("multi-step response preserves action order", func(t *testing.T) {
		data := &automationMultiStepTestStore{}
		server := testServer(t, data)
		body := `{"name":"多步","installationId":"executor","enabled":true,"trigger":` + trigger +
			`,"conditionMatch":"any","conditions":[{"property":"status","operator":"any_of","value":["open","review"]},{"fieldId":"notes","operator":"is_empty"}]` +
			`,"actions":[` + setFields + `,` + setDates + `]}`
		req := httptest.NewRequest(http.MethodPut, "/open/v1/projects/project/automation-rules/rule", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d %s", res.Code, res.Body)
		}
		var rule automationmodel.AutomationRule
		decoder := json.NewDecoder(res.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&rule); err != nil {
			t.Fatal(err)
		}
		if rule.ConditionMatch != "any" || len(rule.Actions) != 2 || rule.Actions[0].Kind != "set_fields" || rule.Actions[1].Kind != "set_dates" ||
			rule.Actions[1].StartDate == nil || *rule.Actions[1].StartDate != "2026-06-01" {
			t.Fatalf("unexpected multi-step rule projection: %+v", rule)
		}
	})

	t.Run("run list preserves step receipts", func(t *testing.T) {
		data := &automationMultiStepTestStore{runs: automationmodel.AutomationRunPage{Items: []automationmodel.AutomationRun{
			{ID: "two-steps", RuleID: "rule", RuleRevision: 2, Status: "succeeded", ResultRecordID: "rec-1", Steps: []automationmodel.AutomationRunStep{
				{Kind: "set_fields", Status: "succeeded", ResultRecordID: "rec-1"},
				{Kind: "send_channel_message", Status: "succeeded", ChannelDelivery: &notificationmodel.NotificationChannelDeliveryReceipt{ID: "del-1", ChannelID: "ch-1", Status: "pending"}},
			}},
			{ID: "one-step", RuleID: "rule", RuleRevision: 1, Status: "succeeded", ResultRecordID: "rec-0", Steps: []automationmodel.AutomationRunStep{
				{Kind: "set_fields", Status: "succeeded", ResultRecordID: "rec-0"},
			}},
		}}}
		server := testServer(t, data)
		req := httptest.NewRequest(http.MethodGet, "/open/v1/projects/project/automation-rules/rule/runs", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d %s", res.Code, res.Body)
		}
		var payload automationmodel.AutomationRunPage
		if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Items) != 2 || len(payload.Items[0].Steps) != 2 || len(payload.Items[1].Steps) != 1 ||
			payload.Items[0].Steps[0].ResultRecordID != "rec-1" || payload.Items[0].Steps[1].ChannelDelivery == nil ||
			payload.Items[0].Steps[1].ChannelDelivery.ID != "del-1" || payload.Items[1].Steps[0].ResultRecordID != "rec-0" {
			t.Fatalf("unexpected run list steps: %s", res.Body)
		}
	})

	// Reject requests exceeding condition count, any_of list length, text length, or null conditions.
	t.Run("condition validation limits", func(t *testing.T) {
		twentyOne := strings.Repeat(`{"fieldId":"priority","operator":"eq","value":"high"},`, 21)
		twentyOne = "[" + strings.TrimSuffix(twentyOne, ",") + "]"
		fiftyOne := strings.Repeat(`"a",`, 51)
		fiftyOne = "[" + strings.TrimSuffix(fiftyOne, ",") + "]"
		tooLong := strings.Repeat("x", automationmodel.MaxAutomationConditionTextRunes+1)
		for _, tc := range []struct {
			name string
			body string
		}{
			{"null conditions", `{"name":"空条件","installationId":"executor","enabled":true,"trigger":` + trigger + `,"conditions":null,"actions":[` + setFields + `]}`},
			{"too many conditions", `{"name":"超限条件","installationId":"executor","enabled":true,"trigger":` + trigger + `,"conditions":` + twentyOne + `,"actions":[` + setFields + `]}`},
			{"too many any_of items", `{"name":"超限列表","installationId":"executor","enabled":true,"trigger":` + trigger + `,"conditions":[{"fieldId":"priority","operator":"any_of","value":` + fiftyOne + `}],"actions":[` + setFields + `]}`},
			{"too long text operand", `{"name":"超长文本","installationId":"executor","enabled":true,"trigger":` + trigger + `,"conditions":[{"fieldId":"summary","operator":"contains","value":"` + tooLong + `"}],"actions":[` + setFields + `]}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				data := &automationMultiStepTestStore{}
				server := testServer(t, data)
				req := httptest.NewRequest(http.MethodPut, "/open/v1/projects/project/automation-rules/rule", strings.NewReader(tc.body))
				req.Header.Set("Authorization", "Bearer "+testToken)
				req.Header.Set("Content-Type", "application/json")
				res := httptest.NewRecorder()
				server.ServeHTTP(res, req)
				if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_json"`) {
					t.Fatalf("%s: expected invalid_json, got %d %s", tc.name, res.Code, res.Body)
				}
			})
		}
	})

	// Preview preserves top-level fields for step 1 and includes steps array.
	t.Run("multi step preview shape", func(t *testing.T) {
		data := &automationMultiStepTestStore{}
		data.previewResult = automationmodel.AutomationPreview{
			RuleID: "rule", RuleRevision: 2, EventID: "evt-1", SourceRecordID: "rec-1",
			ActionKind: "set_fields", Status: "would_apply",
			Steps: []automationmodel.AutomationPreviewStep{
				{Kind: "set_fields", Status: "would_apply"},
				{Kind: "transition_status", Status: "would_apply"},
			},
		}
		server := testServer(t, data)
		req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/project/automation-rules/rule:preview",
			strings.NewReader(`{"eventId":"evt-1","expectedRevision":2}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d %s", res.Code, res.Body)
		}
		var preview automationmodel.AutomationPreview
		if err := json.Unmarshal(res.Body.Bytes(), &preview); err != nil {
			t.Fatal(err)
		}
		if preview.ActionKind != "set_fields" || preview.Status != "would_apply" || len(preview.Steps) != 2 || preview.Steps[1].Kind != "transition_status" {
			t.Fatalf("unexpected multi-step preview: %+v", preview)
		}
	})
}
