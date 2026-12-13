package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestLinkedVisibilityOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := func(id string) testworld.Actor { return testworld.Actor{TenantID: admin.TenantID, MemberID: id} }
	zhou, lin, chen := member("zhou"), member("lin"), member("chen")
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "需求保密组", MemberIDs: []string{zhou.MemberID, lin.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "关联权限研发空间")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{
		Name: "研发交付关联权限", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	relatedRule := func(id, relation string, roles ...string) configmodel.WorkItemVisibilityRule {
		return configmodel.WorkItemVisibilityRule{ID: id, Name: "仅关联项的参与角色可见", Match: "always",
			RelatedParticipants: []configmodel.WorkItemRelatedParticipant{{RelationID: relation, Direction: "reverse", RoleIDs: roles}}}
	}
	max := 1
	definitions := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", RoleIDs: []string{"owner"}, FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "private"}},
				VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "private-request", Name: "保密需求组", Match: "all", GroupIDs: []string{group.ID},
					Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "private", Operator: "equals", Value: json.RawMessage(`true`)}}}}},
			{ID: "task", Key: "task", Name: "交付任务", VisibilityRules: []configmodel.WorkItemVisibilityRule{relatedRule("request-owner", "request_tasks", "owner")}},
			{ID: "test", Key: "test", Name: "测试用例", VisibilityRules: []configmodel.WorkItemVisibilityRule{relatedRule("task-people", "task_tests")}},
			{ID: "loop", Key: "loop", Name: "循环关系", VisibilityRules: []configmodel.WorkItemVisibilityRule{relatedRule("recursive", "loops")}},
		},
		Fields: []configmodel.ProjectField{{ID: "private", Key: "private", Name: "保密", Kind: "boolean"}},
		Roles:  []configmodel.ProjectRoleDefinition{{ID: "owner", Key: "owner", Name: "需求负责人", Multiple: true}},
		Relations: []configmodel.Relation{
			{ID: "request_tasks", Name: "交付任务", ReverseName: "所属需求", SourceTypeID: "request", TargetTypeID: "task", TargetMax: &max},
			{ID: "task_tests", Name: "测试覆盖", ReverseName: "覆盖任务", SourceTypeID: "task", TargetTypeID: "test"},
			{ID: "loops", Name: "后续", ReverseName: "前序", SourceTypeID: "loop", TargetTypeID: "loop"},
		},
		Rollups: []configmodel.ProjectRollup{{ID: "task-count", Name: "交付任务数", SourceTypeID: "request", Operation: "count",
			Path: []configmodel.ProjectRollupHop{{RelationID: "request_tasks", Direction: "forward"}}}},
	}
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definitions,
	})
	must(t, err)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "研发权限验收", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	for _, actor := range []testworld.Actor{zhou, lin, chen} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	credential := installViewFixtureApp(t, repo, admin, project, "关联权限客户应用", "editor", []string{
		openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage,
	})
	app := issueViewFixtureApp(t, repo, credential, nil)
	feed, err := repo.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{"work_item.created", "work_item.linked", "work_item.unlinked"},
	})
	must(t, err)
	create := func(actor testworld.Actor, input workitemmodel.CreateWorkItemInput, key string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, input, key)
		must(t, err)
		return item
	}
	first := create(admin, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "保密需求", AssigneeIDs: []string{lin.MemberID},
		Values: map[string]json.RawMessage{"private": json.RawMessage(`true`)}, RoleAssignments: map[string][]string{"owner": {zhou.MemberID, chen.MemberID}}}, "")
	second := create(admin, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "公开需求", AssigneeIDs: []string{lin.MemberID},
		RoleAssignments: map[string][]string{"owner": {zhou.MemberID, chen.MemberID}}}, "")
	input := workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "授权交付", AssigneeIDs: []string{chen.MemberID}}
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, zhou, project.ID, input, "related-create")
	requireDomainError(t, err, http.StatusForbidden, "record_visibility_rule_forbidden")
	input.InitialLinks = []workitemmodel.CreateRecordInitialLink{{RelationID: "request_tasks", Direction: "reverse", RecordID: first.ID}}
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, lin, project.ID, input, "related-create")
	requireDomainError(t, err, http.StatusForbidden, "record_visibility_rule_forbidden")
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, chen, project.ID, input, "related-create")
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
	caseRecord := create(zhou, workitemmodel.CreateWorkItemInput{TypeID: "test", Title: "覆盖用例", InitialLinks: []workitemmodel.CreateRecordInitialLink{
		{RelationID: "task_tests", Direction: "reverse", RecordID: task.ID},
	}}, "")
	assertRead := func(actor testworld.Actor, id string, allowed bool) {
		t.Helper()
		_, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, actor), project.ID, id)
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
		actor testworld.Actor
		count int
	}{{zhou, 1}, {lin, 0}} {
		links, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, scope.actor), project.ID, first.ID, workitemfixture.RecordLinkQueryInput{})
		must(t, err)
		rollups, err := repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, scope.actor), project.ID, first.ID)
		must(t, err)
		var rolled int
		must(t, json.Unmarshal(rollups.Items[0].Value, &rolled))
		if len(links.Items) != scope.count || rolled != scope.count {
			t.Fatalf("linked work items leaked through relationships or rollup: %+v %+v", links, rollups)
		}
	}
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, first.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, first.ID), true)
	must(t, err)
	assertRead(zhou, task.ID, false)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, first.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, first.ID), false)
	must(t, err)
	assertRead(zhou, task.ID, true)
	configuration, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	_, err = repo.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, zhou), project.ID, "request_tasks", workitemfixture.ReplaceLinkInput{
		Direction: "inbound", AnchorID: task.ID, PreviousID: first.ID, ReplacementID: second.ID,
		ExpectedConfigRevision: configuration.Revision,
	}, "switch-request")
	must(t, err)
	assertRead(zhou, task.ID, true)
	assertRead(chen, task.ID, true)
	assertRead(chen, caseRecord.ID, true)
	currentSecond, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, second.ID)
	must(t, err)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, second.ID, workitemtx.UpdateRecordTxInput{
		Revision: currentSecond.Revision, RoleAssignments: map[string][]string{"owner": {zhou.MemberID}},
	})
	must(t, err)
	assertRead(chen, task.ID, false)
	assertRead(chen, caseRecord.ID, false)
	loopOne := create(admin, workitemmodel.CreateWorkItemInput{TypeID: "loop", Title: "循环一", AssigneeIDs: []string{zhou.MemberID}}, "")
	loopTwo := create(admin, workitemmodel.CreateWorkItemInput{TypeID: "loop", Title: "循环二", AssigneeIDs: []string{zhou.MemberID}}, "")
	for _, edge := range []workitemmodel.Link{{RelationID: "loops", SourceID: loopOne.ID, TargetID: loopTwo.ID}, {RelationID: "loops", SourceID: loopTwo.ID, TargetID: loopOne.ID}} {
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, edge)
		must(t, err)
	}
	assertRead(zhou, loopOne.ID, false)
	assertRead(zhou, loopTwo.ID, false)
	page, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), feed.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Resource.ID != second.ID || slices.ContainsFunc(page.Items, func(event eventmodel.SubscriptionEvent) bool {
		body, err := json.Marshal(event)
		must(t, err)
		return bytes.Contains(body, []byte(task.ID)) || bytes.Contains(body, []byte(caseRecord.ID))
	}) {
		t.Fatalf("customer outbox included members-only work items: %+v", page.Items)
	}
}
