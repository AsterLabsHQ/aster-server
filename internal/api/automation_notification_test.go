package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/automationcontract"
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
	const nodeStart = `{"eventType":"work_item.date_reached","typeId":"task","workflowId":"flow","nodeId":"review","deadline":{"source":"node_planned_start","localTime":"09:00","timeZone":"UTC"}}`
	const recurringNodeDue = `{"eventType":"work_item.date_reached","typeId":"task","workflowId":"flow","nodeIds":["review","ship"],"deadline":{"source":"node_planned_due","localTime":"09:00","timeZone":"UTC","recurrence":{"everyDays":2}}}`
	const nodeDwell = `{"eventType":"work_item.dwell_elapsed","typeId":"task","workflowId":"flow","nodeId":"review","dwell":{"source":"node","durationMinutes":60}}`
	makePreset := func(trigger, action string) string {
		return `{"id":"reminder","name":"提醒","trigger":` + trigger + `,"action":` + action + "}"
	}
	for _, route := range []struct {
		path   string
		body   func(trigger, action string) string
		action func(*deadlineAutomationTestStore) automationcontract.AutomationAction
	}{
		{
			path: "/open/v1/projects/project/automation-rules/rule",
			body: func(trigger, action string) string {
				return `{"name":"提醒","installationId":"executor","enabled":true,"trigger":` + trigger + `,"action":` + action + "}"
			},
			action: func(data *deadlineAutomationTestStore) automationcontract.AutomationAction { return data.rule.Action },
		},
		{
			path: "/open/v1/projects/project/configuration",
			body: func(trigger, action string) string {
				return `{"revision":2,"automationTemplates":[` + makePreset(trigger, action) + "]}"
			},
			action: func(data *deadlineAutomationTestStore) automationcontract.AutomationAction {
				presets := data.configurationTestStore.published.AutomationTemplates
				if len(presets) == 0 {
					return automationcontract.AutomationAction{}
				}
				return presets[0].Action
			},
		},
		{
			path: "/open/v1/templates/configured/draft",
			body: func(trigger, action string) string {
				return `{"name":"模板","draftRevision":1,"automationTemplates":[` + makePreset(trigger, action) + "]}"
			},
			action: func(data *deadlineAutomationTestStore) automationcontract.AutomationAction {
				presets := data.draft.AutomationTemplates
				if presets == nil || len(*presets) == 0 {
					return automationcontract.AutomationAction{}
				}
				return (*presets)[0].Action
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
				{"node dwell list", strings.Replace(nodeDwell, `"nodeId":"review"`, `"nodeIds":["review","ship"]`, 1), nodeNotification, "send_notification", "  请检查 <反馈>  "},
				{"node completion missing workflow", strings.Replace(node, `,"workflowId":"flow"`, "", 1), nodeNotification, "", ""},
				{"node completion missing selector", strings.Replace(node, `"nodeId":"review",`, "", 1), nodeNotification, "", ""},
				{"node completion list", strings.Replace(node, `"nodeId":"review"`, `"nodeIds":["review"]`, 1), nodeNotification, "", ""},
				{"node completion invalid selector", strings.Replace(node, `"nodeId":"review"`, `"nodeId":""`, 1), nodeNotification, "", ""},
				{"node date all nodes", strings.Replace(nodeStart, `"nodeId":"review",`, "", 1), nodeNotification, "", ""},
				{"node date two selector forms", strings.Replace(recurringNodeDue, `"nodeIds"`, `"nodeId":"review","nodeIds"`, 1), nodeNotification, "", ""},
				{"node date invalid list", strings.Replace(recurringNodeDue, `["review","ship"]`, `["review","review"]`, 1), nodeNotification, "", ""},
				{"record date with node selectors", strings.Replace(nodeStart, "node_planned_start", "planned_due_date", 1), nodeNotification, "", ""},
				{"node dwell all nodes", strings.Replace(nodeDwell, `"nodeId":"review",`, "", 1), nodeNotification, "", ""},
				{"node dwell invalid workflow", strings.Replace(nodeDwell, `"workflowId":"flow"`, `"workflowId":"bad workflow"`, 1), nodeNotification, "", ""},
				{"status dwell with node selectors", strings.Replace(nodeDwell, `"source":"node"`, `"source":"status"`, 1), nodeNotification, "", ""},
				{"creation notification with node recipient", event, nodeNotification, "", ""},
				{"collection notification with node recipient", collection, nodeNotification, "", ""},
				{"record assignee deadline can select all nodes", strings.Replace(nodeStart, `"nodeId":"review",`, "", 1), notification, "send_notification", "  请检查 <反馈>  "},
				{"record assignee recurrence preserves JSON numbers", strings.Replace(recurringNodeDue, `"everyDays":2`, `"everyDays":2,"stopWhen":[{"fieldId":"limit","equals":1e1000}]`, 1), notification, "send_notification", "  请检查 <反馈>  "},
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
				{"retired action shape", event, `{"kind":"send_notification","recipient":"record_assignees","message":"text"}`, "", ""},
				{"extra values", event, strings.TrimSuffix(notification, "}") + `,"values":{}}`, "", ""},
				{"extra selector", event, strings.TrimSuffix(notification, "}") + `,"workflowId":""}`, "", ""},
				{"other action fields", event, strings.TrimSuffix(notification, "}") + `,"title":"","typeId":""}`, "", ""},
				{"notification property on older action", event, `{"kind":"set_fields","values":{"notes":null},"message":""}`, "", ""},
				{"clear optional fields", event, `{"kind":"set_fields","values":{"notes":null}}`, "set_fields", ""},
				{"existing collection action", collection, `{"kind":"set_fields","values":{"notes":null}}`, "set_fields", ""},
				{"create", event, `{"kind":"create_record","typeId":"task","title":"Task"}`, "create_record", ""},
				{"transition", event, `{"kind":"transition_status","fromStatusId":"start","toStatusId":"done"}`, "transition_status", ""},
			} {
				t.Run(test.name, func(t *testing.T) {
					data := &deadlineAutomationTestStore{}
					server := testServer(t, data)
					req := httptest.NewRequest(http.MethodPut, route.path, strings.NewReader(route.body(test.trigger, test.action)))
					req.Header.Set("Authorization", "Bearer "+testToken)
					req.Header.Set("Content-Type", "application/json")
					res := httptest.NewRecorder()
					server.ServeHTTP(res, req)
					got := route.action(data)
					if test.kind == "" {
						if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_json"`) || got.Kind != "" {
							t.Fatalf("invalid action reached Store: status=%d %s, action=%+v", res.Code, res.Body, got)
						}
						return
					}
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
						t.Fatalf("valid action did not reach the common Store intake: status=%d %s, action=%+v", res.Code, res.Body, got)
					}
				})
			}
		})
	}
}

func TestNodeAssigneeNotificationEventPreviewTransport(t *testing.T) {
	data := &deadlineAutomationTestStore{previewResult: automationcontract.AutomationPreview{
		RuleID: "rule", RuleRevision: 2, EventID: "node-event", SourceRecordID: "record",
		SourceNodeID: "review", SourceNodeAttempt: 3, ActionKind: "send_notification", Status: "would_apply",
		RecipientResolution: []automationcontract.AutomationNotificationRecipientResolution{{
			Kind: "trigger_node_assignees", MemberIDs: []string{"member"},
			Skipped: []automationcontract.AutomationNotificationRecipientSkip{{MemberID: "former-member", ReasonCode: "not_project_member"}},
		}},
	}}
	server := testServer(t, data)
	req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/project/automation-rules/rule:preview",
		strings.NewReader(`{"eventId":"node-event","expectedRevision":2}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	var result automationcontract.AutomationPreview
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
