package automation_test

import (
	"encoding/json"
	"testing"
	"time"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestDisabledAutomationCollectionTargetPreviewOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "停用周期自动化目标")
	must(t, err)
	definition := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "source", Key: "source", Name: "源事项", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "eligible"}}},
			{ID: "target", Key: "target", Name: "目标工作项"},
		},
		Fields: []configmodel.ProjectField{{ID: "eligible", Key: "eligible", Name: "需要处理", Kind: "boolean"}},
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{
		Name: "周期自动化验收", SpaceID: space.ID}, definition)
	must(t, err)
	record, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemcontract.CreateWorkItemInput{TypeID: "source", Title: "预览样本",
		Values: map[string]json.RawMessage{"eligible": json.RawMessage("true")}}, "")
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := automationcontract.ExecutorScopes()
	installed := installLinkTestApplication(t, world, admin, project, "集合执行者", "editor", scopes)

	slot := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour).Add(8 * time.Hour)
	rule, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "disabled-target", automationcontract.AutomationRuleInput{
		Name: "周期创建", InstallationID: installed.Installation.ID, Enabled: true,
		Trigger: automationcontract.AutomationTrigger{EventType: "automation.collection_scheduled", TypeID: "source", Collection: &automationcontract.AutomationCollectionSchedule{
			Frequency: "day", Every: 1, StartDate: slot.Format(time.DateOnly), LocalTime: "08:00", TimeZone: "UTC",
		}},
		Conditions: []automationcontract.AutomationCondition{{FieldID: "eligible", Equals: json.RawMessage("true")}},
		Action:     automationcontract.AutomationAction{Kind: "create_record", TypeID: "target", Title: "生成目标"},
	})
	must(t, err)
	check := func(wantIssue bool) {
		t.Helper()
		preview, err := world.Automation.PreviewAutomationCollection(ctx, automationActor(admin), project.ID, rule.ID, &rule.Revision)
		must(t, err)
		if len(preview.Samples) != 1 || preview.Samples[0].RecordID != record.ID || preview.Samples[0].Title != record.Title ||
			preview.Samples[0].ActionStatus != "" || preview.Samples[0].ReasonCode != "" || len(preview.Samples[0].RecipientResolution) != 0 ||
			preview.NextScheduledFor == nil || !preview.NextScheduledFor.Equal(slot) || preview.Truncated {
			t.Fatalf("target availability changed source matches or scheduling: %+v", preview)
		}
		if wantIssue {
			if preview.ActionIssue == nil || preview.ActionIssue.Code != "work_item_type_disabled" {
				t.Fatalf("preview should explain why creation will fail: %+v", preview)
			}
		} else if preview.ActionIssue != nil {
			t.Fatalf("preview retained the obsolete issue: %+v", preview.ActionIssue)
		}
	}
	publish := func(disabled bool) {
		t.Helper()
		draft := readAutomationProjectDefinition(t, world, admin, project.ID)
		draft.Types[1].Disabled = disabled
		publishAutomationProjectDefinition(t, world, admin, project.ID, draft)
	}
	check(false)
	publish(true)
	check(true)
	publish(false)
	check(false)
}
