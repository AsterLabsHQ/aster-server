package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/automationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSpaceSettingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "space-info-update"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "空白工作空间")
	must(t, err)
	start, err := repo.Definition.SpaceSettings(ctx, definitionActorForTest(admin), space.ID)
	must(t, err)
	if start != (definitionfixture.SpaceSettings{SpaceID: space.ID, Name: space.Name, BaseTimeZone: "UTC", Revision: 1}) {
		t.Fatalf("unexpected space defaults: %+v", start)
	}
	draft, err := saveNamedTemplateFixture(ctx, repo, admin, configmodel.CreateTemplateInput{
		SpaceID: space.ID, Name: "同空间空模板草稿",
	}, configmodel.ProjectDefinition{})
	must(t, err)
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	_, err = repo.Definition.SpaceSettings(ctx, definitionActorForTest(member), space.ID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member.MemberID, "member")
	must(t, err)
	visible, err := repo.Definition.SpaceSettings(ctx, definitionActorForTest(member), space.ID)
	must(t, err)
	if visible != start {
		t.Fatalf("space member did not see current settings: %+v", visible)
	}

	change := definitionfixture.UpdateSpaceSettingsInput{
		Name: "  研发协作空间  ", IconKey: "code", BaseTimeZone: " Asia/Shanghai ",
		ShowLateNodes: true, ExpectedRevision: start.Revision,
	}
	_, err = repo.Definition.UpdateSpaceSettings(ctx, definitionActorForTest(member), space.ID, change)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	foreign := testworld.Actor{TenantID: "another-tenant", MemberID: admin.MemberID}
	_, err = repo.Definition.SpaceSettings(ctx, definitionActorForTest(foreign), space.ID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	app := installConfigurationTestApp(t, repo, admin, "空间设置权限应用")
	_, err = repo.Definition.SpaceSettings(ctx, definitionActorForTest(app), space.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.Definition.UpdateSpaceSettings(ctx, definitionActorForTest(app), space.ID, change)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	delegated, err := authz.NewDelegatedSubject(testSubject(app), testSubject(admin))
	must(t, err)
	_, err = repo.Definition.UpdateSpaceSettings(ctx, configmodel.Actor{Subject: delegated}, space.ID, change)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	for _, zone := range []string{"Local", "+08:00", "Asia/DoesNotExist"} {
		bad := change
		bad.BaseTimeZone = zone
		_, err = repo.Definition.UpdateSpaceSettings(ctx, definitionActorForTest(admin), space.ID, bad)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_space_time_zone")
	}
	bad := change
	bad.IconKey = "unknown"
	_, err = repo.Definition.UpdateSpaceSettings(ctx, definitionActorForTest(admin), space.ID, bad)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_space_icon")
	saved, err := repo.Definition.UpdateSpaceSettings(ctx, definitionActorForTest(admin), space.ID, change)
	must(t, err)
	if saved != (definitionfixture.SpaceSettings{
		SpaceID: space.ID, Name: "研发协作空间", IconKey: "code", BaseTimeZone: "Asia/Shanghai", ShowLateNodes: true, Revision: 2,
	}) {
		t.Fatalf("unexpected updated space settings: %+v", saved)
	}
	_, err = repo.Definition.UpdateSpaceSettings(ctx, definitionActorForTest(admin), space.ID, change)
	requireDomainError(t, err, http.StatusConflict, "stale_space_settings_revision")
	change.ExpectedRevision = saved.Revision
	retried, err := repo.Definition.UpdateSpaceSettings(ctx, definitionActorForTest(admin), space.ID, change)
	must(t, err)
	if retried != saved {
		t.Fatalf("same revision and normalized settings changed the outcome: %+v", retried)
	}
	listed, err := repo.Definition.Spaces(ctx, definitionActorForTest(member))
	must(t, err)
	if !slices.Contains(listed, definitionmodel.Space{ID: space.ID, Name: saved.Name, IconKey: saved.IconKey, Role: "member", LifecycleRevision: 1}) {
		t.Fatalf("space list did not carry the current name and icon: %+v", listed)
	}
	currentDraft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(admin), draft.ID)
	must(t, err)
	if currentDraft.DraftRevision != draft.DraftRevision || len(currentDraft.Definition.Types) != 0 {
		t.Fatalf("space settings changed the empty configuration draft: %+v", currentDraft)
	}

	var actor, request string
	var auditJSON, payloadJSON []byte
	must(t, db.QueryRowContext(ctx, `SELECT a.actor_member_id, a.request_id, a.details, o.payload
		FROM space_audit_events a JOIN space_event_outbox o
		ON (o.tenant_id, o.space_id, o.event_id) = (a.tenant_id, a.space_id, a.id)
		WHERE (a.tenant_id, a.space_id, a.event_type) = ($1, $2, 'space.settings_updated')`, admin.TenantID, space.ID).
		Scan(&actor, &request, &auditJSON, &payloadJSON))
	var audit struct {
		Before, After definitionfixture.SpaceSettings
		ChangedFields []string
	}
	var event struct {
		SpaceID  string `json:"space_id"`
		Type     string
		Resource struct {
			ID, Type string
			Revision int64
		}
		Data struct {
			Revision      int64
			ChangedFields []string
		}
	}
	must(t, json.Unmarshal(auditJSON, &audit))
	must(t, json.Unmarshal(payloadJSON, &event))
	fields := []string{"name", "iconKey", "baseTimeZone", "showLateNodes"}
	if actor != admin.MemberID || request != admin.RequestID || audit.Before != start || audit.After != saved ||
		!slices.Equal(audit.ChangedFields, fields) || event.SpaceID != space.ID || event.Type != "space.settings_updated" ||
		event.Resource.ID != space.ID || event.Resource.Type != "space_settings" || event.Resource.Revision != saved.Revision ||
		event.Data.Revision != saved.Revision || !slices.Equal(event.Data.ChangedFields, fields) {
		t.Fatalf("unexpected space settings event: audit=%s event=%s", auditJSON, payloadJSON)
	}
	var audits, outbox int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM space_audit_events WHERE (tenant_id, space_id, event_type) = ($1, $2, 'space.settings_updated')),
		(SELECT count(*) FROM space_event_outbox WHERE (tenant_id, space_id, event_type) = ($1, $2, 'space.settings_updated'))`,
		admin.TenantID, space.ID).Scan(&audits, &outbox))
	if audits != 1 || outbox != 1 {
		t.Fatalf("space settings emitted events for failed or unchanged writes: audit=%d outbox=%d", audits, outbox)
	}
}

func TestProjectNodeLateMarkersOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "节点延期")
	must(t, err)
	definition := batchWorkflowMigrationConfiguration()
	definition.Workflows[0].NodeFlow.Nodes[1].ReturnToNodeIDs = []string{"intake"}
	release := publishDefinitionTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "延期流程", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	record, err := repo.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "带排期的流程", RoleAssignments: map[string][]string{
			"lead": {admin.MemberID}, "qa": {admin.MemberID},
		},
	}, "")
	must(t, err)
	cutoff := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -2)
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, record.ID, planningmodel.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, record.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, record.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{
			NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: planningmodel.Schedule{DueDate: cutoff.Format(time.DateOnly)}}},
		},
	})
	must(t, err)
	settings := definitionfixture.UpdateSpaceSettingsInput{
		Name: space.Name, BaseTimeZone: "Asia/Shanghai", ShowLateNodes: true, ExpectedRevision: 1,
	}
	save := func() {
		t.Helper()
		current, err := repo.Definition.UpdateSpaceSettings(ctx, definitionActorForTest(admin), space.ID, settings)
		must(t, err)
		settings.ExpectedRevision = current.Revision
	}
	read := func() configmodel.RecordNodeFlow {
		t.Helper()
		result, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, record.ID)
		must(t, err)
		return result
	}
	save()
	active := read()
	if requireNodeState(t, active, "intake", "active").FinishedLate {
		t.Fatal("an unfinished overdue node was marked completed late")
	}
	ready, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, record.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo.Nodes, admin, project.ID, record.ID, "intake"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	if !requireNodeState(t, ready, "intake", "completed").FinishedLate {
		t.Fatal("node action response omitted the completed-late marker")
	}
	_, err = db.ExecContext(ctx, `UPDATE record_node_attempts SET snapshot = jsonb_set(snapshot, '{closedAt}', to_jsonb($4::text))
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3) AND node_id = 'intake' AND attempt = 1`,
		admin.TenantID, project.ID, record.ID, cutoff.Add(20*time.Hour).Format(time.RFC3339))
	must(t, err)
	if !requireNodeState(t, read(), "intake", "completed").FinishedLate {
		t.Fatal("space time zone placed completion on the following local day")
	}
	settings.BaseTimeZone = "UTC"
	save()
	if requireNodeState(t, read(), "intake", "completed").FinishedLate {
		t.Fatal("completion on the due date was marked late")
	}
	settings.BaseTimeZone = "Asia/Shanghai"
	settings.ShowLateNodes = false
	save()
	if requireNodeState(t, read(), "intake", "completed").FinishedLate {
		t.Fatal("disabled space setting failed to hide the marker")
	}
	settings.ShowLateNodes = true
	save()
	returned, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, record.ID, "review", workitemmodel.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo.Nodes, admin, project.ID, record.ID, "review"), Attempt: 1, Action: "return", TargetNodeID: "intake", Reason: "重新确认",
	})
	must(t, err)
	if requireNodeState(t, returned, "intake", "active").FinishedLate || requireNodeState(t, read(), "intake", "active").FinishedLate {
		t.Fatal("an invalidated completion leaked its marker into the next attempt")
	}
	for _, legacy := range []struct {
		name, dueDate string
	}{
		{"malformed date string", `"0000-00-00"`},
		{"wrong JSON type", `20260101`},
	} {
		t.Run(legacy.name, func(t *testing.T) {
			item, err := repo.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "delivery", Title: legacy.name, RoleAssignments: map[string][]string{
					"lead": {admin.MemberID}, "qa": {admin.MemberID},
				},
			}, "")
			must(t, err)
			plan, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, item.ID, planningmodel.UpdateRecordPlanInput{
				RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, item.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, item.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{
					NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: planningmodel.Schedule{DueDate: cutoff.Format(time.DateOnly)}}},
				},
			})
			must(t, err)
			_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_node_date_projection
				CHECK (event_type <> 'work_item.plan_updated') NOT VALID`)
			must(t, err)
			if _, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, item.ID, planningmodel.UpdateRecordPlanInput{
				RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, item.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, item.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{
					NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: planningmodel.Schedule{DueDate: cutoff.AddDate(0, 0, 2).Format(time.DateOnly)}}},
				},
			}); err == nil {
				t.Fatal("node date update succeeded after its audit event was rejected")
			}
			var planRevision int64
			var projectedDate string
			must(t, db.QueryRowContext(ctx, `SELECT plan_revision,due_date::text FROM automation_record_node_dates
				WHERE (tenant_id,project_id,record_id,node_id)=($1,$2,$3,'intake')`, admin.TenantID, project.ID, item.ID).Scan(&planRevision, &projectedDate))
			if planRevision != plan.Revision || projectedDate != cutoff.Format(time.DateOnly) {
				t.Fatalf("rolled-back plan update left date %s at revision %d", projectedDate, planRevision)
			}
			_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_node_date_projection`)
			must(t, err)
			// Insert a historical shape that the latest typed date projection must exclude.
			tx, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer tx.Rollback()
			_, err = tx.ExecContext(ctx, `INSERT INTO record_plan_revisions
				(tenant_id, project_id, record_id, revision, record_revision, flow_config_revision, flow_key, node_schedules, milestones)
				SELECT tenant_id, project_id, id, $4, revision, flow_config_revision, flow_key, $5::jsonb, '[]'::jsonb
				FROM records WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
				admin.TenantID, project.ID, item.ID, plan.Revision+1,
				`[{"nodeId":"intake","schedule":{"dueDate":`+legacy.dueDate+`}}]`)
			must(t, err)
			must(t, automationfixture.RefreshPlanNodeDatesTx(ctx, tx, admin.TenantID, project.ID, item.ID, plan.Revision+1))
			must(t, tx.Commit())
			action, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
				Revision: nodeActionFixtureRevision(t, repo.Nodes, admin, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm",
			})
			must(t, err)
			current, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, item.ID)
			must(t, err)
			if requireNodeState(t, action, "intake", "completed").FinishedLate ||
				requireNodeState(t, current, "intake", "completed").FinishedLate {
				t.Fatal("an invalid latest due date produced a late marker")
			}
		})
	}
}
