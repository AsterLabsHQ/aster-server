package automation_test

import (
	"encoding/json"
	"net/http"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationSnapshotAndCurrentFieldsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "Event audience")
	must(t, err)
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin),
		configmodel.CreateProjectInput{Name: "Event audience", SpaceID: space.ID}, configmodel.ProjectDefinition{
			Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "Delivery",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "note"}}}},
			Fields: []configmodel.ProjectField{{ID: "note", Key: "note", Kind: "text", Name: "Note"}},
		})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, "zhou", "viewer")
	must(t, err)
	installation := installStatusAutomationApp(t, world, admin, project)
	const kind = "work_item.updated"
	rule, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "changes", automationmodel.AutomationRuleInput{
		Name: "Changes", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{TypeID: "delivery", EventType: kind},
		Actions: []automationmodel.AutomationAction{{Kind: "send_notification", Recipients: []automationmodel.AutomationNotificationRecipient{{Kind: "record_assignees"}},
			NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "Review the change"}}},
	})
	must(t, err)
	item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "Draft", AssigneeIDs: []string{"zhou"},
	}, "")
	must(t, err)
	update := func(in workitemtx.UpdateRecordTxInput) string {
		t.Helper()
		in.Revision = item.Revision
		item, err = world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, in)
		must(t, err)
		return statusAutomationEventID(t, db, admin, project, item, kind)
	}
	title := "New title"
	missing := update(workitemtx.UpdateRecordTxInput{Title: &title})
	hidden := update(workitemtx.UpdateRecordTxInput{Values: map[string]json.RawMessage{"note": json.RawMessage(`"red"`)}})
	title = "Final title"
	public := update(workitemtx.UpdateRecordTxInput{Title: &title})
	_, err = db.ExecContext(ctx, `UPDATE event_outbox SET customer_payload=NULL WHERE event_id=$1`, missing)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_group_ids=ARRAY['private']
        WHERE (tenant_id,project_id,type_id,id)=($1,$2,'delivery','note')`, admin.TenantID, project.ID)
	must(t, err)
	for _, id := range []string{missing, hidden} {
		_, err = world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, rule.ID, automationmodel.AutomationPreviewInput{EventID: id})
		requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")
	}
	drainAutomation(t, ctx, world)
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, rule.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].EventID != public || runs.Items[0].Status != "succeeded" {
		t.Fatal("worker failed to skip missing and newly restricted snapshots before the visible event")
	}
}
