package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestDeadlineAndRecurringAutomationDoNotSelfTriggerOnCreatedItemsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "定时防自触发空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields, configmodel.ProjectField{ID: "launch", Key: "launch", Name: "上线日期", Kind: "date"})
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "launch"})
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name:    "定时防自触发项目",
		SpaceID: space.ID,
	}, draft)
	must(t, err)

	scopes := automationmodel.ExecutorScopes()
	app, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "定时防自触发应用", Scopes: scopes})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	installationID := credential.Installation.ID
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)

	server := memberTestHandler(t, world, admin, api.Config{})
	createRule := func(route string, input automationmodel.AutomationRuleInput) {
		t.Helper()
		body, err := json.Marshal(input)
		must(t, err)
		req := httptest.NewRequest(http.MethodPut, "/open/v1/projects/"+project.ID+"/automation-rules/"+route, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != http.StatusOK && response.Code != http.StatusCreated {
			t.Fatalf("PUT %s: status %d: %s", route, response.Code, response.Body)
		}
	}

	targetDate := time.Now().UTC().AddDate(0, 0, 2)
	dateStr := targetDate.Format(time.DateOnly)
	dueAt := time.Date(targetDate.Year(), targetDate.Month(), targetDate.Day(), 9, 0, 0, 0, time.UTC)

	// 1. One-shot deadline rule creating the same work item type with the same due date.
	createRule("oneshot-self-create", automationmodel.AutomationRuleInput{
		Name:           "到期创建同类型项",
		InstallationID: installationID,
		Enabled:        true,
		Trigger: automationmodel.AutomationTrigger{
			EventType: "work_item.date_reached",
			TypeID:    draft.Types[0].ID,
			FieldID:   "launch",
			Deadline:  &automationmodel.AutomationDeadline{Source: "date_field", OffsetDays: 0, LocalTime: "09:00", TimeZone: "UTC"},
		},
		Actions: []automationmodel.AutomationAction{{
			Kind:   "create_record",
			TypeID: draft.Types[0].ID,
			Title:  "规则生成项",
			Values: map[string]json.RawMessage{"launch": json.RawMessage(`"` + dateStr + `"`)},
		}},
	})

	// 2. Recurring deadline rule creating the same work item type with the same due date.
	createRule("recurring-self-create", automationmodel.AutomationRuleInput{
		Name:           "周期到期创建同类型项",
		InstallationID: installationID,
		Enabled:        true,
		Trigger: automationmodel.AutomationTrigger{
			EventType: "work_item.date_reached",
			TypeID:    draft.Types[0].ID,
			FieldID:   "launch",
			Deadline: &automationmodel.AutomationDeadline{
				Source: "date_field", OffsetDays: 0, LocalTime: "09:00", TimeZone: "UTC",
				Recurrence: &automationmodel.AutomationDeadlineRecurrence{EveryDays: 1},
			},
		},
		Actions: []automationmodel.AutomationAction{{
			Kind:   "create_record",
			TypeID: draft.Types[0].ID,
			Title:  "周期生成项",
			Values: map[string]json.RawMessage{"launch": json.RawMessage(`"` + dateStr + `"`)},
		}},
	})

	// Seed one human-created work item with the due date.
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: draft.Types[0].ID,
		Title:  "人工创建源项",
		Values: map[string]json.RawMessage{"launch": json.RawMessage(`"` + dateStr + `"`)},
	}, "")
	must(t, err)

	autoSvc := world.Automation

	// One-shot deadline rule runs once for the human record, then stops (does not self-trigger on its created item).
	worked, err := autoSvc.RunNextDeadlineAutomation(ctx, dueAt)
	must(t, err)
	if !worked {
		t.Fatal("expected one-shot deadline rule to run once on human-created record")
	}
	worked, err = autoSvc.RunNextDeadlineAutomation(ctx, dueAt)
	must(t, err)
	if worked {
		t.Fatal("one-shot deadline rule self-triggered on its own created record")
	}

	// Recurring deadline rule runs on the human record (and at most once on the item created by the distinct one-shot rule),
	// and never self-triggers on items it created itself.
	worked, err = autoSvc.RunNextRecurringDeadlineAutomation(ctx, dueAt)
	must(t, err)
	if !worked {
		t.Fatal("expected recurring deadline rule to run once on human-created record")
	}
	steps := 0
	for range 5 {
		w, runErr := autoSvc.RunNextRecurringDeadlineAutomation(ctx, dueAt)
		must(t, runErr)
		if !w {
			break
		}
		steps++
	}
	if steps >= 5 {
		t.Fatal("recurring deadline rule entered an unbounded self-trigger loop")
	}
	var totalRecords int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE tenant_id=$1 AND project_id=$2`, admin.TenantID, project.ID).Scan(&totalRecords))
	if totalRecords > 4 {
		t.Fatalf("unexpected unbounded record creation: got %d records", totalRecords)
	}
}

func TestScheduledAutomationCreatesDifferentWorkItemTypesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "跨类型定时规则")
	must(t, err)

	const sourceType, targetType = "bug", "requirement"
	config := projectfixture.SampleDefinition()
	config.Fields = append(config.Fields, configmodel.ProjectField{ID: "launch", Key: "launch", Name: "上线日期", Kind: "date"})
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "launch"})
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "跨类型定时建项", SpaceID: space.ID,
	}, config)
	must(t, err)
	installation := installAutomationApp(t, world, admin, project, "定时建项执行者", "editor", automationmodel.ExecutorScopes())
	publisher := automationmodel.Actor{TenantID: admin.TenantID, MemberID: admin.MemberID, RequestID: admin.RequestID}

	day := time.Now().UTC().AddDate(0, 0, 2)
	dueAt := time.Date(day.Year(), day.Month(), day.Day(), 9, 0, 0, 0, time.UTC)
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: sourceType, Title: "上线待跟进",
		Values: map[string]json.RawMessage{"launch": json.RawMessage(`"` + day.Format(time.DateOnly) + `"`)},
	}, "")
	must(t, err)

	for _, tc := range []struct {
		ruleID     string
		title      string
		recurrence *automationmodel.AutomationDeadlineRecurrence
		run        func(context.Context, time.Time) (bool, error)
	}{
		{ruleID: "one-shot-follow-up", title: "上线跟进需求", run: world.Automation.RunNextDeadlineAutomation},
		{ruleID: "recurring-follow-up", title: "周期跟进需求", recurrence: &automationmodel.AutomationDeadlineRecurrence{EveryDays: 1}, run: world.Automation.RunNextRecurringDeadlineAutomation},
	} {
		t.Run(tc.ruleID, func(t *testing.T) {
			ctx := t.Context()
			_, err := world.Automation.PutAutomationRule(ctx, publisher, project.ID, tc.ruleID, automationmodel.AutomationRuleInput{
				Name: tc.title, InstallationID: installation.Installation.ID, Enabled: true,
				Trigger: automationmodel.AutomationTrigger{EventType: "work_item.date_reached", TypeID: sourceType, FieldID: "launch",
					Deadline: &automationmodel.AutomationDeadline{Source: "date_field", LocalTime: "09:00", TimeZone: "UTC", Recurrence: tc.recurrence}},
				Actions: []automationmodel.AutomationAction{{Kind: "create_record", TypeID: targetType, Title: tc.title}},
			})
			must(t, err)

			worked, err := tc.run(ctx, dueAt)
			must(t, err)
			if !worked {
				t.Fatal("expected the scheduled rule to consume the due work item")
			}
			var created int
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records
				WHERE (tenant_id, project_id, type_id, title) = ($1, $2, $3, $4)`, admin.TenantID, project.ID, targetType, tc.title).Scan(&created))
			if created != 1 {
				t.Fatalf("created %d work items of type %s with title %q, want 1", created, targetType, tc.title)
			}
		})
	}
}
