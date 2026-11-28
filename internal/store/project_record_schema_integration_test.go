package store_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseProjectRecordSchema(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	foreign := bootstrapLocalTestPrincipal(t, db)
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.CreateSpace(ctx, admin, "公开工作项目录")
	must(t, err)
	draft := sampleSpaceConfiguration()
	draft.Revision = 1
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	draft.Types[0].FieldBindings[1].WriteRoleIDs = []string{"qa"}
	draft.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`"schema-secret-default"`)
	draft.Types = append(draft.Types, store.SpaceType{ID: "hidden-domain", Key: "hidden-domain", Name: "仅参与者工作项", Visibility: "participants",
		RoleIDs: []string{"qa"}})
	draft.Relations = append(draft.Relations,
		store.Relation{ID: "bug_private", Name: "关联受限事项", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "hidden-domain"},
		store.Relation{ID: "private_requirement", Name: "关联需求", ReverseName: "关联受限事项", SourceTypeID: "hidden-domain", TargetTypeID: "requirement"})
	draft.Workflows[1].Statuses[1].Name = "复核中"
	draft.Workflows[1].Statuses[1].Category = "in_progress"
	draft.Workflows[1].Statuses = append(draft.Workflows[1].Statuses, store.WorkflowStatus{ID: "verified", Name: "复核通过", Category: "done"})
	draft.Workflows[1].Transitions = append(draft.Workflows[1].Transitions, store.SpaceWorkflowTransition{From: "closed", To: "verified"})
	v1 := publishAccessPolicyRelease(t, repo, admin, space.ID, draft)
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "目录采用项目", SpaceID: space.ID, SpaceReleaseRevision: v1.Revision})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, member.MemberID, "editor")
	must(t, err)
	hidden, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "hidden-domain", Title: "schema-secret-record",
		RoleAssignments: map[string][]string{"qa": {member.MemberID}}}, "")
	must(t, err)
	_, err = repo.Record(ctx, member, project.ID, hidden.ID)
	must(t, err)
	_, err = repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "schema-secret-field-record",
		RoleAssignments: map[string][]string{"qa": {member.MemberID}}}, "")
	must(t, err)
	otherProject, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "目录授权范围外"})
	must(t, err)
	blank, err := repo.ProjectRecordSchema(ctx, admin, otherProject.ID)
	must(t, err)
	if blank.ConfigRevision != 1 || blank.Types == nil || len(blank.Types) != 0 || blank.Relations == nil || len(blank.Relations) != 0 {
		t.Fatalf("blank schema must have a published revision and empty arrays: %+v", blank)
	}
	_, err = repo.ProjectRecordSchema(ctx, foreign, project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.ProjectRecordSchema(ctx, member, otherProject.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	must(t, repo.GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeEventsRead, store.ApplicationScopeEventsManage}
	application, err := repo.CreateApplication(ctx, admin, store.CreateApplicationInput{Name: "目录订阅应用", Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := repo.InstallApplication(ctx, admin, store.InstallApplicationInput{ApplicationID: application.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.SetApplicationProjectGrant(ctx, admin, credential.Installation.ID, project.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, credential, nil)
	eventsOnly := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeEventsRead})
	_, err = repo.ProjectRecordSchema(ctx, eventsOnly, project.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = repo.ProjectRecordSchema(ctx, app, otherProject.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	assertCatalog := func(revision int64, next bool) {
		t.Helper()
		public, err := repo.ProjectRecordSchema(ctx, member, project.ID)
		must(t, err)
		byApp, err := repo.ProjectRecordSchema(ctx, app, project.ID)
		must(t, err)
		full, err := repo.ProjectRecordSchema(ctx, admin, project.ID)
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
			!slices.ContainsFunc(adminBug.Fields, func(field store.Field) bool { return field.ID == "evidence" }) ||
			slices.ContainsFunc(publicBug.Fields, func(field store.Field) bool { return field.ID == "evidence" }) ||
			slices.ContainsFunc(publicBug.Fields, func(field store.Field) bool { return field.ID == "review-window" }) != next {
			t.Fatalf("wrong type or field disclosure: member=%+v admin=%+v", publicBug, adminBug)
		}
		index := slices.IndexFunc(publicBug.Fields, func(field store.Field) bool { return field.ID == "priority" })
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
			slices.ContainsFunc(publicBug.Workflows[1].Statuses, func(status store.WorkflowStatus) bool { return status.ID == "paused" }) != next {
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
	const releaseAdopted = "project.space_release_adopted"
	for _, topic := range []struct{ eventType, key string }{{configPublished, "revision"}, {releaseAdopted, "projectRevision"}} {
		if !slices.ContainsFunc(store.EventCatalog(), func(event store.EventType) bool {
			return event.Type == topic.eventType && event.SchemaVersion == 1 && event.RequiredScope == store.ApplicationScopeEventsRead &&
				slices.Equal(event.Fields, []string{topic.key})
		}) {
			t.Fatalf("configuration event %s does not advertise exactly its revision field", topic.eventType)
		}
	}
	input := store.CreateEventSubscriptionInput{InstallationID: credential.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{configPublished, releaseAdopted}}
	pull, err := repo.CreateEventSubscription(ctx, app, input)
	must(t, err)
	input.EndpointURL = "https://events.example.test/project-schema"
	input.SigningSeed = bytes.Repeat([]byte{0x17}, 32)
	webhook, err := repo.CreateEventSubscription(ctx, app, input)
	must(t, err)
	proof, err := repo.PrepareWebhookVerification(ctx, app, webhook.ID)
	must(t, err)
	_, err = repo.ActivateVerifiedWebhook(ctx, app, proof)
	must(t, err)
	assertEmptyFeed := func() {
		t.Helper()
		page, err := repo.EventSubscriptionEvents(ctx, eventsOnly, pull.ID, store.EventFeedQuery{})
		must(t, err)
		if len(page.Items) != 0 || page.HasMore || page.NextCursor == "" {
			t.Fatalf("feed exposed a non-adopted, historical, or other project event: %+v", page)
		}
	}
	assertEmptyFeed()
	draft, err = repo.SpaceDraft(ctx, admin, space.ID)
	must(t, err)
	draft.Fields = append(draft.Fields, store.SpaceField{ID: "review-window", Key: "review-window", Name: "复核日期范围", Kind: "date_range"})
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, store.SpaceFieldBinding{FieldID: "review-window"})
	draft.Workflows[1].Statuses = append(draft.Workflows[1].Statuses, store.WorkflowStatus{ID: "paused", Name: "已暂停", Category: "in_progress"})
	draft.Workflows[1].Transitions = append(draft.Workflows[1].Transitions,
		store.SpaceWorkflowTransition{From: "closed", To: "paused"}, store.SpaceWorkflowTransition{From: "paused", To: "verified"})
	saved, err := repo.SaveSpaceDraft(ctx, admin, space.ID, draft)
	must(t, err)
	assertCatalog(1, false)
	assertEmptyFeed()
	v2, err := repo.PublishSpaceDraft(ctx, admin, space.ID, saved.Revision)
	must(t, err)
	assertCatalog(1, false)
	assertEmptyFeed()
	config, err := repo.Config(ctx, admin, project.ID)
	must(t, err)
	config.Modules = []store.Module{{ID: "bugs", TypeID: "bug", Name: "内部模块名"}}
	config, err = repo.PublishConfig(ctx, admin, project.ID, config)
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
	otherConfig, err := repo.Config(ctx, admin, otherProject.ID)
	must(t, err)
	_, err = repo.PublishConfig(ctx, admin, otherProject.ID, otherConfig)
	must(t, err)
	assertEmptyFeed()
	config.Modules[0].Name = "新的模块名"
	config, err = repo.PublishConfig(ctx, admin, project.ID, config)
	must(t, err)
	assertCatalog(config.Revision, false)
	adopted, err := repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, config.Revision, v2.Revision)
	must(t, err)
	assertCatalog(adopted.Revision, true)
	page, err := repo.EventSubscriptionEvents(ctx, eventsOnly, pull.ID, store.EventFeedQuery{})
	must(t, err)
	if len(page.Items) != 2 || page.HasMore {
		t.Fatalf("expected only new current project's configuration and adoption events: %+v", page)
	}
	for i, want := range []struct {
		eventType, key string
		revision       int64
	}{{configPublished, "revision", config.Revision}, {releaseAdopted, "projectRevision", adopted.Revision}} {
		event := page.Items[i]
		if event.Type != want.eventType || event.ID == "" || event.SchemaVersion != 1 || event.TenantID != admin.TenantID || event.ProjectID != project.ID ||
			event.Resource != (store.SubscriptionEventResource{Type: "project_config", ID: project.ID, Revision: want.revision}) ||
			len(event.Data) != 1 || string(event.Data[want.key]) != strconv.FormatInt(want.revision, 10) ||
			event.Actor == nil || event.Actor.Kind != "member" || event.Actor.ApplicationID != "" || event.Actor.InstallationID != "" {
			t.Fatalf("wrong scope or leaked configuration payload: %+v", event)
		}
		job, err := repo.LeaseWebhookDelivery(ctx)
		must(t, err)
		if job == nil || job.SubscriptionID != webhook.ID || !reflect.DeepEqual(job.Event, event) {
			t.Fatalf("webhook and pull diverged for scope-limited config event: %+v vs %+v", job, event)
		}
		ready, err := repo.CheckWebhookDelivery(ctx, *job)
		must(t, err)
		if !ready {
			t.Fatal("configuration event failed webhook pre-send authorization")
		}
		must(t, repo.FinishWebhookDelivery(ctx, *job, store.WebhookDeliveryResult{StatusCode: 204}))
	}
	job, err := repo.LeaseWebhookDelivery(ctx)
	must(t, err)
	if job != nil {
		t.Fatalf("legacy raw-only or other project event escaped into the webhook queue: %+v", job)
	}
	var rawScope, publicScope bool
	must(t, db.QueryRowContext(ctx, `SELECT (payload->'data') ? 'spaceId', (customer_payload->'data') ? 'spaceId'
		FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,$3) AND (payload #>> '{resource,revision}')::bigint=$4`,
		admin.TenantID, project.ID, releaseAdopted, adopted.Revision).Scan(&rawScope, &publicScope))
	if !rawScope || publicScope {
		t.Fatalf("internal audit and customer snapshots lost their separate provenance: raw=%v public=%v", rawScope, publicScope)
	}

	adopted.Modules[0].Name = "撤权前发布"
	_, err = repo.PublishConfig(ctx, admin, project.ID, adopted)
	must(t, err)
	job, err = repo.LeaseWebhookDelivery(ctx)
	must(t, err)
	if job == nil || job.SubscriptionID != webhook.ID {
		t.Fatalf("expected a pending config delivery before revocation: %+v", job)
	}
	must(t, repo.RemoveApplicationProjectGrant(ctx, admin, credential.Installation.ID, project.ID))
	_, err = repo.ProjectRecordSchema(ctx, app, project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.EventSubscriptionEvents(ctx, eventsOnly, pull.ID, store.EventFeedQuery{Cursor: page.NextCursor})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	ready, err := repo.CheckWebhookDelivery(ctx, *job)
	must(t, err)
	if ready {
		t.Fatal("a leased configuration event remained deliverable after grant revocation")
	}
	must(t, repo.FinishWebhookDelivery(ctx, *job, store.WebhookDeliveryResult{StatusCode: 204}))
	_, err = repo.SetApplicationProjectGrant(ctx, admin, credential.Installation.ID, project.ID, "viewer")
	must(t, err)
	_, err = repo.ProjectRecordSchema(ctx, app, project.ID)
	must(t, err)
	_, err = repo.EventSubscriptionEvents(ctx, eventsOnly, pull.ID, store.EventFeedQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")

	// Publication normally rejects this combination. Simulate a materialized legacy selector tightening to verify fail-closed projection.
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=ARRAY['developer']
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'requirement','priority')`, admin.TenantID, project.ID)
	must(t, err)
	for _, reader := range []store.Principal{member, app, admin} {
		schema, err := repo.ProjectRecordSchema(ctx, reader, project.ID)
		must(t, err)
		exposed := slices.ContainsFunc(schema.Relations, func(relation store.Relation) bool { return relation.ID == "issue_requirement" })
		if exposed != (reader == admin) {
			t.Fatalf("relation leaked its now-restricted selector for %+v: %+v", reader, schema.Relations)
		}
	}
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids='{}'::text[]
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'requirement','priority')`, admin.TenantID, project.ID)
	must(t, err)
}

func schemaTestType(t *testing.T, catalog store.ProjectRecordSchema, typeID string) store.RecordSchemaType {
	t.Helper()
	for _, kind := range catalog.Types {
		if kind.ID == typeID {
			return kind
		}
	}
	t.Fatalf("type %q missing from schema: %+v", typeID, catalog)
	return store.RecordSchemaType{}
}
