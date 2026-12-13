package server_test

import (
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestBuiltinNotificationPresetsRunFromProjectTemplatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	notifications := repo.Notifications
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	nodeOwner := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	retained := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	newAssignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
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
			project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: tc.template, TemplateID: tc.template})
			must(t, err)
			catalog, err := repo.Automation.ListProjectAutomationTemplates(ctx, metricDigestAutomationActor(t, admin), project.ID)
			must(t, err)
			rules, err := repo.Automation.ListAutomationRules(ctx, metricDigestAutomationActor(t, admin), project.ID)
			must(t, err)
			if len(catalog.Items) != 3 || len(rules) != 0 {
				t.Fatalf("expected three dormant presets and no executable rules: catalog=%+v rules=%+v", catalog.Items, rules)
			}
			defaultItem, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: tc.typeID, Title: "默认流程"}, "")
			must(t, err)
			if defaultItem.WorkflowID != tc.defaultWorkflow {
				t.Fatalf("built-in default workflow changed: %s", defaultItem.WorkflowID)
			}
			for _, member := range []testworld.Actor{nodeOwner, retained, newAssignee} {
				_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
				must(t, err)
			}
			executor := installStatusAutomationApp(t, repo, admin, project)
			ruleByPreset := make(map[string]automationmodel.AutomationRule, len(catalog.Items))
			for _, preset := range catalog.Items {
				if preset.Rule != nil {
					t.Fatalf("project creation activated a preset without selecting an executor: %+v", preset)
				}
				rule, err := repo.Automation.ActivateProjectAutomationTemplate(ctx, metricDigestAutomationActor(t, admin), project.ID, preset.ID,
					automationmodel.ActivateProjectAutomationTemplateInput{
						ExpectedConfigRevision: catalog.ConfigRevision, InstallationID: executor.Installation.ID,
					})
				must(t, err)
				if !rule.Enabled || rule.InstallationID != executor.Installation.ID {
					t.Fatalf("activated preset did not use the selected executor: %+v", rule)
				}
				ruleByPreset[preset.ID] = rule
			}
			item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: tc.typeID, WorkflowID: tc.nodeWorkflow, Title: "通知验收",
				RoleAssignments: map[string][]string{tc.firstRole: {admin.MemberID}, tc.nextRole: {nodeOwner.MemberID}},
				AssigneeIDs:     []string{retained.MemberID},
			}, "")
			must(t, err)
			flow, err := repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, tc.firstNode,
				workitemmodel.RecordNodeActionInput{Revision: automationNodeActionRevision(t, repo, admin, project.ID, item.ID, tc.firstNode), Attempt: 1, Action: "confirm"})
			must(t, err)
			item, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, item.ID, workitemtx.UpdateRecordTxInput{
				Revision: flow.Revision, AssigneeIDs: []string{retained.MemberID, newAssignee.MemberID},
			})
			must(t, err)
			drainNativeNotificationAutomation(t, ctx, repo.Automation)

			local := time.Now().In(zone).AddDate(0, 0, 2)
			remindAt := time.Date(local.Year(), local.Month(), local.Day(), 9, 0, 0, 0, zone)
			_, err = repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, item.ID, planningbiz.UpdateRecordPlanInput{
				RecordRevision: viewFixturePlanRootRevision(t, repo, admin, project.ID, item.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, project.ID, item.ID),
				RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{
					NodeID: tc.nextNode, Schedule: planningmodel.Schedule{DueDate: remindAt.AddDate(0, 0, 1).Format(time.DateOnly)},
				}}},
			})
			must(t, err)
			for _, check := range []struct {
				at  time.Time
				ran bool
			}{{remindAt.Add(-time.Second), false}, {remindAt, true}, {remindAt, false}} {
				ran, err := repo.Automation.RunNextDeadlineAutomation(ctx, check.at)
				must(t, err)
				if ran != check.ran {
					t.Fatalf("deadline worker at %s ran=%t, want %t", check.at, ran, check.ran)
				}
			}
			verifyInbox := func(member testworld.Actor, want map[string]string) {
				t.Helper()
				inbox, err := notifications.MemberNotifications(ctx, notificationSubject(member),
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
	blank, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "空白项目", TemplateID: "blank"})
	must(t, err)
	catalog, err := repo.Automation.ListProjectAutomationTemplates(ctx, metricDigestAutomationActor(t, admin), blank.ID)
	must(t, err)
	if len(catalog.Items) != 0 {
		t.Fatalf("blank project acquired notification presets: %+v", catalog.Items)
	}
}
