package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestLinkedVisibilityOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := func(id string) store.Principal { return store.Principal{TenantID: admin.TenantID, MemberID: id} }
	zhou, lin, chen := member("zhou"), member("lin"), member("chen")
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "需求保密组", MemberIDs: []string{zhou.MemberID, lin.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "关联权限研发空间")
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		Name: "研发交付关联权限", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	relatedRule := func(id, relation string, roles ...string) store.WorkItemVisibilityRule {
		return store.WorkItemVisibilityRule{ID: id, Name: "仅关联项的参与角色可见", Match: "always",
			RelatedParticipants: []store.WorkItemRelatedParticipant{{RelationID: relation, Direction: "reverse", RoleIDs: roles}}}
	}
	max := 1
	definitions := store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", RoleIDs: []string{"owner"}, FieldBindings: []store.ProjectFieldBinding{{FieldID: "private"}},
				VisibilityRules: []store.WorkItemVisibilityRule{{ID: "private-request", Name: "保密需求组", Match: "all", GroupIDs: []string{group.ID},
					Conditions: []store.WorkItemVisibilityCondition{{FieldID: "private", Operator: "equals", Value: json.RawMessage(`true`)}}}}},
			{ID: "task", Key: "task", Name: "交付任务", VisibilityRules: []store.WorkItemVisibilityRule{relatedRule("request-owner", "request_tasks", "owner")}},
			{ID: "test", Key: "test", Name: "测试用例", VisibilityRules: []store.WorkItemVisibilityRule{relatedRule("task-people", "task_tests")}},
			{ID: "loop", Key: "loop", Name: "循环关系", VisibilityRules: []store.WorkItemVisibilityRule{relatedRule("recursive", "loops")}},
		},
		Fields: []store.ProjectField{{ID: "private", Key: "private", Name: "保密", Kind: "boolean"}},
		Roles:  []store.ProjectRoleDefinition{{ID: "owner", Key: "owner", Name: "需求负责人", Multiple: true}},
		Relations: []store.Relation{
			{ID: "request_tasks", Name: "交付任务", ReverseName: "所属需求", SourceTypeID: "request", TargetTypeID: "task", TargetMax: &max},
			{ID: "task_tests", Name: "测试覆盖", ReverseName: "覆盖任务", SourceTypeID: "task", TargetTypeID: "test"},
			{ID: "loops", Name: "后续", ReverseName: "前序", SourceTypeID: "loop", TargetTypeID: "loop"},
		},
		Rollups: []store.ProjectRollup{{ID: "task-count", Name: "交付任务数", SourceTypeID: "request", Operation: "count",
			Path: []store.ProjectRollupHop{{RelationID: "request_tasks", Direction: "forward"}}}},
	}
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definitions,
	})
	must(t, err)
	release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "研发权限验收", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	for _, actor := range []store.Principal{zhou, lin, chen} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	credential := installLinkTestApplication(t, repo, admin, project, "关联权限客户应用", "editor", []string{
		store.ApplicationScopeWorkItemsRead, store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage,
	})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	feed, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{"work_item.created", "work_item.linked", "work_item.unlinked"},
	})
	must(t, err)
	create := func(actor store.Principal, input store.CreateRecordInput, key string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, actor, project.ID, input, key)
		must(t, err)
		return item
	}
	first := create(admin, store.CreateRecordInput{TypeID: "request", Title: "保密需求", AssigneeIDs: []string{lin.MemberID},
		Values: map[string]json.RawMessage{"private": json.RawMessage(`true`)}, RoleAssignments: map[string][]string{"owner": {zhou.MemberID, chen.MemberID}}}, "")
	second := create(admin, store.CreateRecordInput{TypeID: "request", Title: "公开需求", AssigneeIDs: []string{lin.MemberID},
		RoleAssignments: map[string][]string{"owner": {zhou.MemberID, chen.MemberID}}}, "")
	input := store.CreateRecordInput{TypeID: "task", Title: "授权交付", AssigneeIDs: []string{chen.MemberID}}
	_, err = createRecordForTest(repo, ctx, zhou, project.ID, input, "related-create")
	requireDomainError(t, err, http.StatusForbidden, "record_visibility_rule_forbidden")
	input.InitialLinks = []store.CreateRecordInitialLink{{RelationID: "request_tasks", Direction: "reverse", RecordID: first.ID}}
	_, err = createRecordForTest(repo, ctx, lin, project.ID, input, "related-create")
	requireDomainError(t, err, http.StatusForbidden, "record_visibility_rule_forbidden")
	_, err = createRecordForTest(repo, ctx, chen, project.ID, input, "related-create")
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	task := create(zhou, input, "related-create")
	replay := create(zhou, input, "related-create")
	if replay.ID != task.ID {
		t.Fatal("idempotent linked creation created another work item")
	}
	var createdCount, linkedCount int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM records WHERE project_id=$1 AND title='授权交付'),
		(SELECT count(*) FROM record_links WHERE project_id=$1 AND target_id=$2)`, project.ID, task.ID).Scan(&createdCount, &linkedCount))
	if createdCount != 1 || linkedCount != 1 {
		t.Fatalf("failed or retried creation wrote unexpected state: %d records, %d links", createdCount, linkedCount)
	}
	caseRecord := create(zhou, store.CreateRecordInput{TypeID: "test", Title: "覆盖用例", InitialLinks: []store.CreateRecordInitialLink{
		{RelationID: "task_tests", Direction: "reverse", RecordID: task.ID},
	}}, "")
	assertRead := func(actor store.Principal, id string, allowed bool) {
		t.Helper()
		_, err := readWorkItemRecord(repo, ctx, actor, project.ID, id)
		if allowed {
			must(t, err)
		} else {
			requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		}
	}
	assertRead(zhou, caseRecord.ID, true)
	assertRead(lin, first.ID, true)
	assertRead(lin, task.ID, false)
	assertRead(chen, first.ID, false)
	assertRead(chen, task.ID, false)
	assertRead(chen, caseRecord.ID, false)
	assertRead(app, second.ID, true)
	assertRead(app, task.ID, false)
	for _, scope := range []struct {
		actor store.Principal
		count int
	}{{zhou, 1}, {lin, 0}} {
		links, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(scope.actor), project.ID, first.ID, workitemfixture.RecordLinkQueryInput{})
		must(t, err)
		rollups, err := readWorkItemRecordRollups(repo, ctx, scope.actor, project.ID, first.ID)
		must(t, err)
		var rolled int
		must(t, json.Unmarshal(rollups.Items[0].Value, &rolled))
		if len(links.Items) != scope.count || rolled != scope.count {
			t.Fatalf("linked work items leaked through relationships or rollup: %+v %+v", links, rollups)
		}
	}
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, first.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, first.ID), true)
	must(t, err)
	assertRead(zhou, task.ID, false)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, first.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, first.ID), false)
	must(t, err)
	assertRead(zhou, task.ID, true)
	configuration, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(zhou), project.ID, "request_tasks", workitemfixture.ReplaceLinkInput{
		Direction: "inbound", AnchorID: task.ID, PreviousID: first.ID, ReplacementID: second.ID,
		ExpectedConfigRevision: configuration.Revision,
	}, "switch-request")
	must(t, err)
	assertRead(zhou, task.ID, true)
	assertRead(chen, task.ID, true)
	assertRead(chen, caseRecord.ID, true)
	currentSecond, err := readWorkItemRecord(repo, ctx, admin, project.ID, second.ID)
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, second.ID, store.UpdateRecordInput{
		Revision: currentSecond.Revision, RoleAssignments: map[string][]string{"owner": {zhou.MemberID}},
	})
	must(t, err)
	assertRead(chen, task.ID, false)
	assertRead(chen, caseRecord.ID, false)
	loopOne := create(admin, store.CreateRecordInput{TypeID: "loop", Title: "循环一", AssigneeIDs: []string{zhou.MemberID}}, "")
	loopTwo := create(admin, store.CreateRecordInput{TypeID: "loop", Title: "循环二", AssigneeIDs: []string{zhou.MemberID}}, "")
	for _, edge := range []store.Link{{RelationID: "loops", SourceID: loopOne.ID, TargetID: loopTwo.ID}, {RelationID: "loops", SourceID: loopTwo.ID, TargetID: loopOne.ID}} {
		_, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, edge)
		must(t, err)
	}
	assertRead(zhou, loopOne.ID, false)
	assertRead(zhou, loopTwo.ID, false)
	page, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), feed.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Resource.ID != second.ID || slices.ContainsFunc(page.Items, func(event eventkit.SubscriptionEvent) bool {
		body, err := json.Marshal(event)
		must(t, err)
		return bytes.Contains(body, []byte(task.ID)) || bytes.Contains(body, []byte(caseRecord.ID))
	}) {
		t.Fatalf("customer outbox included members-only work items: %+v", page.Items)
	}
}
