package store_test

import (
	"testing"
	"time"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestBuiltinNotificationPresetsRunFromProjectTemplatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo, notifications := store.NewTestNotificationStore(t, openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	nodeOwner := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	retained := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	newAssignee := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	zone, err := time.LoadLocation("Asia/Shanghai")
	must(t, err)

	for _, tc := range []struct {
		template, typeID, defaultWorkflow, nodeWorkflow string
		firstNode, firstRole, nextNode, nextRole        string
	}{
		{"software", "requirement", "requirement-flow", "requirement-node-flow",
			"plan", "requirement-planner", "implement", "requirement-developer"},
		{"content", "shot", "shot-flow", "shot-node-flow", "produce", "shot-producer", "review", "shot-reviewer"},
	} {
		t.Run(tc.template, func(t *testing.T) {
			project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: tc.template, TemplateID: tc.template})
			must(t, err)
			catalog, err := store.AutomationServiceForTest(repo).ListProjectAutomationTemplates(ctx, store.AutomationActorForTest(admin), project.ID)
			must(t, err)
			rules, err := store.AutomationServiceForTest(repo).ListAutomationRules(ctx, store.AutomationActorForTest(admin), project.ID)
			must(t, err)
			if len(catalog.Items) != 3 || len(rules) != 0 {
				t.Fatalf("expected three dormant presets and no executable rules: catalog=%+v rules=%+v", catalog.Items, rules)
			}
			defaultItem, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: tc.typeID, Title: "默认流程"}, "")
			must(t, err)
			if defaultItem.WorkflowID != tc.defaultWorkflow {
				t.Fatalf("built-in default workflow changed: %s", defaultItem.WorkflowID)
			}
			for _, member := range []store.Principal{nodeOwner, retained, newAssignee} {
				_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
				must(t, err)
			}
			executor := installStatusAutomationApp(t, repo, admin, project)
			ruleByPreset := make(map[string]store.AutomationRule, len(catalog.Items))
			for _, preset := range catalog.Items {
				if preset.Rule != nil {
					t.Fatalf("project creation activated a preset without selecting an executor: %+v", preset)
				}
				rule, err := store.AutomationServiceForTest(repo).ActivateProjectAutomationTemplate(ctx, store.AutomationActorForTest(admin), project.ID, preset.ID,
					automationkit.ActivateProjectAutomationTemplateInput{
						ExpectedConfigRevision: catalog.ConfigRevision, InstallationID: executor.Installation.ID,
					})
				must(t, err)
				if !rule.Enabled || rule.InstallationID != executor.Installation.ID {
					t.Fatalf("activated preset did not use the selected executor: %+v", rule)
				}
				ruleByPreset[preset.ID] = rule
			}
			item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
				TypeID: tc.typeID, WorkflowID: tc.nodeWorkflow, Title: "通知验收",
				RoleAssignments: map[string][]string{tc.firstRole: {admin.MemberID}, tc.nextRole: {nodeOwner.MemberID}},
				AssigneeIDs:     []string{retained.MemberID},
			}, "")
			must(t, err)
			flow, err := repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, tc.firstNode,
				store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, item.ID, tc.firstNode), Attempt: 1, Action: "confirm"})
			must(t, err)
			item, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{
				Revision: flow.Revision, AssigneeIDs: []string{retained.MemberID, newAssignee.MemberID},
			})
			must(t, err)
			drainAutomation(t, ctx, repo)

			local := time.Now().In(zone).AddDate(0, 0, 2)
			remindAt := time.Date(local.Year(), local.Month(), local.Day(), 9, 0, 0, 0, zone)
			_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, item.ID, store.UpdateRecordPlanInput{
				RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, item.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, item.ID),
				RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{{
					NodeID: tc.nextNode, Schedule: store.Schedule{DueDate: remindAt.AddDate(0, 0, 1).Format(time.DateOnly)},
				}}},
			})
			must(t, err)
			for _, check := range []struct {
				at  time.Time
				ran bool
			}{{remindAt.Add(-time.Second), false}, {remindAt, true}, {remindAt, false}} {
				ran, err := store.AutomationServiceForTest(repo).RunNextDeadlineAutomation(ctx, check.at)
				must(t, err)
				if ran != check.ran {
					t.Fatalf("deadline worker at %s ran=%t, want %t", check.at, ran, check.ran)
				}
			}
			verifyInbox := func(member store.Principal, want map[string]string) {
				t.Helper()
				inbox, err := notifications.MemberNotifications(ctx, openPlatformSubject(member),
					notificationfixture.MemberNotificationQuery{ProjectID: project.ID, Kind: "automation_work_item"})
				must(t, err)
				if len(inbox.Items) != len(want) {
					t.Fatalf("unexpected notifications for %s: %+v", member.MemberID, inbox.Items)
				}
				for _, note := range inbox.Items {
					if note.SourceRule == nil || note.Content == nil || note.Content.Link == nil || note.RecordID != item.ID {
						t.Fatalf("notification did not resolve the rule and work item: %+v", note)
					}
					node, exists := want[note.SourceRule.ID]
					if !exists || note.Content.Link.NodeID != node {
						t.Fatalf("notification did not match its preset and node: %+v", note)
					}
					delete(want, note.SourceRule.ID)
				}
			}
			verifyInbox(nodeOwner, map[string]string{
				ruleByPreset["notify-node-assignees"].ID: tc.nextNode,
				ruleByPreset["remind-node-assignees"].ID: tc.nextNode,
			})
			verifyInbox(newAssignee, map[string]string{ruleByPreset["notify-added-assignees"].ID: ""})
			verifyInbox(retained, nil)
			verifyInbox(admin, nil)
		})
	}
	blank, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "空白项目", TemplateID: "blank"})
	must(t, err)
	catalog, err := store.AutomationServiceForTest(repo).ListProjectAutomationTemplates(ctx, store.AutomationActorForTest(admin), blank.ID)
	must(t, err)
	if len(catalog.Items) != 0 {
		t.Fatalf("blank project acquired notification presets: %+v", catalog.Items)
	}
}
