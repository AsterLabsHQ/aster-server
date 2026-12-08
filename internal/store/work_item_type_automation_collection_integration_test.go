package store_test

import (
	"encoding/json"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestDisabledAutomationCollectionTargetPreviewOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.NewTestAutomationStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "停用周期自动化目标")
	must(t, err)
	definition := store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "source", Key: "source", Name: "源事项", FieldBindings: []store.ProjectFieldBinding{{FieldID: "eligible"}}},
			{ID: "target", Key: "target", Name: "目标工作项"},
		},
		Fields: []store.ProjectField{{ID: "eligible", Key: "eligible", Name: "需要处理", Kind: "boolean"}},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "周期自动化验收", SpaceID: space.ID}, release.Revision)
	must(t, err)
	record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "source", Title: "预览样本",
		Values: map[string]json.RawMessage{"eligible": json.RawMessage("true")}}, "")
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	installed := installLinkTestApplication(t, repo, admin, project, "集合执行者", "editor", scopes)

	slot := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour).Add(8 * time.Hour)
	rule, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "disabled-target", store.AutomationRuleInput{
		Name: "周期创建", InstallationID: installed.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "automation.collection_scheduled", TypeID: "source", Collection: &store.AutomationCollectionSchedule{
			Frequency: "day", Every: 1, StartDate: slot.Format(time.DateOnly), LocalTime: "08:00", TimeZone: "UTC",
		}},
		Conditions: []store.AutomationCondition{{FieldID: "eligible", Equals: json.RawMessage("true")}},
		Action:     store.AutomationAction{Kind: "create_record", TypeID: "target", Title: "生成目标"},
	})
	must(t, err)
	check := func(wantIssue bool) {
		t.Helper()
		preview, err := store.AutomationServiceForTest(repo).PreviewAutomationCollection(ctx, store.AutomationActorForTest(admin), project.ID, rule.ID, &rule.Revision)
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
		draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
		must(t, err)
		draft.Types[1].Disabled = disabled
		next := publishDefinitionFixture(t, repo, admin, space.ID, draft)
		config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
		must(t, err)
		_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, next.Revision)
		must(t, err)
	}
	check(false)
	publish(true)
	check(true)
	publish(false)
	check(false)
}
