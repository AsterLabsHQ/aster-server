package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	webhookclient "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectRecordSchemaOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	foreign := otherTenantAdmin(t, db)
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "公开工作项目录")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	draft.Types[0].FieldBindings[1].WriteRoleIDs = []string{"qa"}
	draft.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`"schema-secret-default"`)
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{ID: "hidden-domain", Key: "hidden-domain", Name: "仅参与者工作项", Visibility: "participants",
		RoleIDs: []string{"qa"}})
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: "bug_private", Name: "关联受限事项", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "hidden-domain"},
		configmodel.Relation{ID: "private_requirement", Name: "关联需求", ReverseName: "关联受限事项", SourceTypeID: "hidden-domain", TargetTypeID: "requirement"})
	draft.Workflows[1].Statuses[1].Name = "复核中"
	draft.Workflows[1].Statuses[1].Category = "in_progress"
	draft.Workflows[1].Statuses = append(draft.Workflows[1].Statuses, configmodel.WorkflowStatus{ID: "verified", Name: "复核通过", Category: "done"})
	draft.Workflows[1].Transitions = append(draft.Workflows[1].Transitions, configmodel.ProjectWorkflowTransition{From: "closed", To: "verified"})
	v1 := publishAPITestTemplate(t, world, admin, space.ID, draft)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "目录采用项目", SpaceID: space.ID}, v1)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
	must(t, err)
	hidden, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "hidden-domain", Title: "schema-secret-record",
		RoleAssignments: map[string][]string{"qa": {member.MemberID}}}, "")
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, member), project.ID, hidden.ID)
	must(t, err)
	_, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "schema-secret-field-record",
		RoleAssignments: map[string][]string{"qa": {member.MemberID}}}, "")
	must(t, err)
	otherProject, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: "目录授权范围外"})
	must(t, err)
	blank, err := world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, admin), otherProject.ID)
	must(t, err)
	if blank.ConfigRevision != 1 || blank.Types == nil || len(blank.Types) != 0 || blank.Relations == nil || len(blank.Relations) != 0 {
		t.Fatalf("blank schema must have a published revision and empty arrays: %+v", blank)
	}
	_, err = world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, foreign), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, member), otherProject.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeEventsRead, openplatformbiz.ApplicationScopeEventsManage}
	application, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformbiz.CreateApplicationInput{Name: "目录订阅应用", Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: application.ID, Scopes: scopes})
	must(t, err)
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, world, credential, nil)
	eventsOnly := issueEventTestPrincipal(t, world, credential, []string{openplatformbiz.ApplicationScopeEventsRead})
	_, err = world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, eventsOnly), project.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, app), otherProject.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	assertCatalog := func(revision int64, next bool) {
		t.Helper()
		public, err := world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, member), project.ID)
		must(t, err)
		byApp, err := world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, app), project.ID)
		must(t, err)
		full, err := world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, admin), project.ID)
		must(t, err)
		if public.ConfigRevision != revision || full.ConfigRevision != revision || !reflect.DeepEqual(public, byApp) ||
			len(public.Types) != 2 || len(full.Types) != 3 || len(public.Relations) != 1 || public.Relations[0].ID != "issue_requirement" ||
			public.Relations[0].TargetFieldID != "priority" || public.Relations[0].TargetOptionID != "urgent" || len(full.Relations) != 3 {
			t.Fatalf("wrong schema scope/revision: member=%+v app=%+v admin=%+v", public, byApp, full)
		}
		publicBug := schemaTestType(t, public, "bug")
		private := schemaTestType(t, full, "hidden-domain")
		adminBug := schemaTestType(t, full, "bug")
		if private.Visibility != "participants" || publicBug.Visibility != "project" ||
			!slices.ContainsFunc(adminBug.Fields, func(field configmodel.Field) bool { return field.ID == "evidence" }) ||
			slices.ContainsFunc(publicBug.Fields, func(field configmodel.Field) bool { return field.ID == "evidence" }) ||
			slices.ContainsFunc(publicBug.Fields, func(field configmodel.Field) bool { return field.ID == "review-window" }) != next {
			t.Fatalf("wrong type or field disclosure: member=%+v admin=%+v", publicBug, adminBug)
		}
		index := slices.IndexFunc(publicBug.Fields, func(field configmodel.Field) bool { return field.ID == "priority" })
		if index < 0 {
			t.Fatalf("required choice field missing from schema: %+v", publicBug.Fields)
		}
		priority := publicBug.Fields[index]
		if priority.Kind != "select" || !priority.Required || len(priority.Options) != 2 || priority.Options[0].ID != "urgent" {
			t.Fatalf("schema lost required choice definition: %+v", priority)
		}
		if publicBug.DefaultWorkflowID != "regular" || len(publicBug.Workflows) != 2 || publicBug.Workflows[0].ID != "regular" || publicBug.Workflows[1].ID != "hotfix" ||
			publicBug.Workflows[0].InitialStatusID != "open" || len(publicBug.Workflows[0].Statuses) < 2 || len(publicBug.Workflows[1].Statuses) < 2 ||
			publicBug.Workflows[0].Statuses[1].ID != "closed" || publicBug.Workflows[0].Statuses[1].Category != "done" ||
			publicBug.Workflows[1].Statuses[1].ID != "closed" || publicBug.Workflows[1].Statuses[1].Category != "in_progress" ||
			slices.ContainsFunc(publicBug.Workflows[1].Statuses, func(status configmodel.WorkflowStatus) bool { return status.ID == "paused" }) != next {
			t.Fatalf("workflow status catalog flattened or omitted alternate states: %+v", publicBug.Workflows)
		}
		fallback := schemaTestType(t, public, "requirement")
		if fallback.DefaultWorkflowID != "" || len(fallback.Workflows) != 1 || fallback.Workflows[0].ID != "" || fallback.Workflows[0].InitialStatusID != "todo" {
			t.Fatalf("type without a named workflow lost its fallback: %+v", fallback)
		}
		encoded, err := json.Marshal(full)
		must(t, err)
		for _, internal := range []string{"schema-secret", `"readRoleIds"`, `"writeRoleIds"`, `"defaultValue"`, `"roles"`, `"forms"`, `"records"`} {
			if bytes.Contains(encoded, []byte(internal)) {
				t.Fatalf("schema (even for admin) returned editor/runtime state %q: %s", internal, encoded)
			}
		}
	}
	assertCatalog(1, false)

	const configPublished = "project.config_published"
	for _, topic := range []struct{ eventType, key string }{{configPublished, "revision"}} {
		if !slices.ContainsFunc(eventmodel.EventCatalog(), func(event eventmodel.EventType) bool {
			return event.Type == topic.eventType && event.SchemaVersion == 1 && event.RequiredScope == openplatformbiz.ApplicationScopeEventsRead &&
				slices.Equal(event.Fields, []string{topic.key})
		}) {
			t.Fatalf("configuration event %s does not advertise exactly its revision field", topic.eventType)
		}
	}
	input := openplatformbiz.CreateEventSubscriptionInput{InstallationID: credential.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{configPublished}}
	pull, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), input)
	must(t, err)
	input.EndpointURL = "https://events.example.test/project-schema"
	input.SigningSeed = bytes.Repeat([]byte{0x17}, 32)
	webhook, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), input)
	must(t, err)
	proof, err := world.OpenPlatform.PrepareWebhookVerification(ctx, testSubscriptionActor(t, app), webhook.ID)
	must(t, err)
	_, err = world.OpenPlatform.ActivateVerifiedWebhook(ctx, testSubscriptionActor(t, app), proof)
	must(t, err)
	assertEmptyFeed := func() {
		t.Helper()
		page, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, eventsOnly), pull.ID, openplatformbiz.EventFeedQuery{})
		must(t, err)
		if len(page.Items) != 0 || page.HasMore || page.NextCursor == "" {
			t.Fatalf("feed exposed a non-adopted, historical, or other project event: %+v", page)
		}
	}
	assertEmptyFeed()
	draft.Fields = append(draft.Fields, configmodel.ProjectField{ID: "review-window", Key: "review-window", Name: "复核日期范围", Kind: "date_range"})
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "review-window"})
	draft.Workflows[1].Statuses = append(draft.Workflows[1].Statuses, configmodel.WorkflowStatus{ID: "paused", Name: "已暂停", Category: "in_progress"})
	draft.Workflows[1].Transitions = append(draft.Workflows[1].Transitions,
		configmodel.ProjectWorkflowTransition{From: "closed", To: "paused"}, configmodel.ProjectWorkflowTransition{From: "paused", To: "verified"})
	templateDraft, err := world.Definition.TemplateDraft(ctx, definitionActorForAPITest(t, admin), v1.ID)
	must(t, err)
	saved, err := world.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, admin), v1.ID, configmodel.SaveProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision, Name: templateDraft.Name, Definition: &draft})
	must(t, err)
	assertCatalog(1, false)
	assertEmptyFeed()
	v2, err := world.Definition.PublishTemplateDraft(ctx, definitionActorForAPITest(t, admin), v1.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: saved.DraftRevision})
	must(t, err)
	assertCatalog(1, false)
	assertEmptyFeed()
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	config.Modules = []configmodel.Module{{ID: "bugs", TypeID: "bug", Name: "内部模块名"}}
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	// Reproduce a legacy raw-only row inside this subscription's retained interval.
	changed, err := db.ExecContext(ctx, `UPDATE event_outbox SET customer_visible=true, customer_payload=NULL
		WHERE (tenant_id,project_id,event_type)=($1,$2,$3) AND (payload #>> '{resource,revision}')::bigint=$4`,
		admin.TenantID, project.ID, configPublished, config.Revision)
	must(t, err)
	count, err := changed.RowsAffected()
	must(t, err)
	if count != 1 {
		t.Fatalf("expected one raw-only fixture row, got %d", count)
	}
	otherConfig, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), otherProject.ID)
	must(t, err)
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), otherProject.ID, projectContent(otherConfig))
	must(t, err)
	assertEmptyFeed()
	config.Modules[0].Name = "新的模块名"
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	assertCatalog(config.Revision, false)
	adopted, err := publishViewFixtureTemplateToProject(t, ctx, world, admin, project.ID, v2.Template)
	must(t, err)
	assertCatalog(adopted.Revision, true)
	page, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, eventsOnly), pull.ID, openplatformbiz.EventFeedQuery{})
	must(t, err)
	if len(page.Items) != 2 || page.HasMore {
		t.Fatalf("expected only the current project's content and definition publications: %+v", page)
	}
	for i, want := range []struct {
		eventType, key string
		revision       int64
	}{{configPublished, "revision", config.Revision}, {configPublished, "revision", adopted.Revision}} {
		event := page.Items[i]
		if event.Type != want.eventType || event.ID == "" || event.SchemaVersion != 1 || event.TenantID != admin.TenantID || event.ProjectID != project.ID ||
			event.Resource != (eventmodel.SubscriptionEventResource{Type: "project_config", ID: project.ID, Revision: want.revision}) ||
			len(event.Data) != 1 || string(event.Data[want.key]) != strconv.FormatInt(want.revision, 10) ||
			event.Actor == nil || event.Actor.Kind != "member" || event.Actor.ApplicationID != "" || event.Actor.InstallationID != "" {
			t.Fatalf("wrong scope or leaked configuration payload: %+v", event)
		}
		job, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
		must(t, err)
		if job == nil || job.SubscriptionID != webhook.ID || !reflect.DeepEqual(job.Event, event) {
			t.Fatalf("webhook and pull diverged for scope-limited config event: %+v vs %+v", job, event)
		}
		ready, err := world.OpenPlatform.CheckWebhookDelivery(ctx, *job)
		must(t, err)
		if !ready {
			t.Fatal("configuration event failed webhook pre-send authorization")
		}
		must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *job, webhookclient.DeliveryResult{StatusCode: 204}))
	}
	job, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if job != nil {
		t.Fatalf("legacy raw-only or other project event escaped into the webhook queue: %+v", job)
	}

	adopted.Modules[0].Name = "撤权前发布"
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(adopted))
	must(t, err)
	job, err = world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if job == nil || job.SubscriptionID != webhook.ID {
		t.Fatalf("expected a pending config delivery before revocation: %+v", job)
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, app), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, eventsOnly), pull.ID, openplatformbiz.EventFeedQuery{Cursor: page.NextCursor})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	ready, err := world.OpenPlatform.CheckWebhookDelivery(ctx, *job)
	must(t, err)
	if ready {
		t.Fatal("a leased configuration event remained deliverable after grant revocation")
	}
	must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *job, webhookclient.DeliveryResult{StatusCode: 204}))
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, "viewer")
	must(t, err)
	_, err = world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, app), project.ID)
	must(t, err)
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, eventsOnly), pull.ID, openplatformbiz.EventFeedQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")

	// Publication normally rejects this combination. Simulate a materialized legacy selector tightening to verify fail-closed projection.
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=ARRAY['developer']
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'requirement','priority')`, admin.TenantID, project.ID)
	must(t, err)
	for _, reader := range []testworld.Actor{member, app, admin} {
		schema, err := world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, reader), project.ID)
		must(t, err)
		exposed := slices.ContainsFunc(schema.Relations, func(relation configmodel.Relation) bool { return relation.ID == "issue_requirement" })
		if exposed != (reader == admin) {
			t.Fatalf("relation leaked its now-restricted selector for %+v: %+v", reader, schema.Relations)
		}
	}
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids='{}'::text[]
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'requirement','priority')`, admin.TenantID, project.ID)
	must(t, err)
}

func schemaTestType(t *testing.T, catalog workitemmodel.ProjectRecordSchema, typeID string) workitemmodel.RecordSchemaType {
	t.Helper()
	for _, kind := range catalog.Types {
		if kind.ID == typeID {
			return kind
		}
	}
	t.Fatalf("type %q missing from schema: %+v", typeID, catalog)
	return workitemmodel.RecordSchemaType{}
}
