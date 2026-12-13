package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestConditionalVisibilityOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := openViewIntegrationDB(t, ctx)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "conditional-visibility-integration"}
	exerciseConditionalVisibility(t, db, projectfixture.New(db), actor)
}

func exerciseConditionalVisibility(t *testing.T, db *sql.DB, repo *projectfixture.World, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	makeGroup := func(name string, members ...string) identitybiz.TenantPermissionGroup {
		t.Helper()
		group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{Name: name, MemberIDs: members})
		must(t, err)
		return group
	}
	finance := makeGroup("条件可见财务组", "zhou", "lin")
	review := makeGroup("条件可见评审组", "zhou", "chen")
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "镜头资产可见性验收")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{
		Name: "镜头与资产访问模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definitions := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "shot", Key: "shot", Name: "镜头"},
			{ID: "asset", Key: "asset", Name: "资产", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "audience"}, {FieldID: "review"}, {FieldID: "department"}},
				VisibilityRules: []configmodel.WorkItemVisibilityRule{
					{ID: "private", Name: "内部资产给参与者和财务组", Match: "all", Participants: true, GroupIDs: []string{finance.ID},
						Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "audience", Operator: "equals", Value: json.RawMessage(`"internal"`)}}},
					{ID: "in-review", Name: "评审标记或部门需要评审组", Match: "any", GroupIDs: []string{review.ID},
						Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "review", Operator: "equals", Value: json.RawMessage(`true`)},
							{FieldID: "department", Operator: "not_equals", Value: json.RawMessage(`"美术"`)}}},
					{ID: "unclassified", Name: "未分级只供参与人员", Match: "all", Participants: true,
						Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "audience", Operator: "is_empty"}}},
				}},
		},
		Fields: []configmodel.ProjectField{
			{ID: "audience", Key: "audience", Name: "保密等级", Kind: "select", Options: []configmodel.Option{{ID: "shared", Label: "共享"}, {ID: "internal", Label: "内部"}}},
			{ID: "review", Key: "review", Name: "送审", Kind: "boolean"}, {ID: "department", Key: "department", Name: "部门", Kind: "text"},
		},
		Relations: []configmodel.Relation{{ID: "uses", Name: "使用资产", ReverseName: "使用镜头", SourceTypeID: "shot", TargetTypeID: "asset"}},
		Rollups: []configmodel.ProjectRollup{{ID: "asset-count", Name: "可见资产数量", SourceTypeID: "shot", Operation: "count",
			Path: []configmodel.ProjectRollupHop{{RelationID: "uses", Direction: "forward"}}}},
	}
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definitions,
	})
	must(t, err)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	definitions.Types[1].VisibilityRules[0].Conditions[0].Value = json.RawMessage(`"retired-option"`)
	invalidDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, Definition: &definitions,
	})
	must(t, err)
	validation, err := repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForAPITest(t, admin), template.ID, invalidDraft.DraftRevision)
	must(t, err)
	if validation.CanPublish || !slices.ContainsFunc(validation.Issues, func(issue configmodel.TemplatePublicationIssue) bool {
		return issue.Code == "invalid_work_item_visibility_rule"
	}) {
		t.Fatalf("publication preview did not block an invalid condition operand: %+v", validation)
	}
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: invalidDraft.DraftRevision})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_item_visibility_rule")
	input := configmodel.CreateProjectInput{Name: "镜头与资产授权测试", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision}
	preview, err := repo.Definition.PreviewProjectCreation(ctx, definitionActorForAPITest(t, admin), input)
	must(t, err)
	if !preview.CanCreate || len(preview.Dependencies.PermissionGroups) != 2 {
		t.Fatalf("conditional groups missing from template dependencies: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	project, err := viewFixtureProject(t, repo, ctx, admin, input)
	must(t, err)
	member := func(id string) testworld.Actor { return testworld.Actor{TenantID: admin.TenantID, MemberID: id} }
	zhou, lin, chen := member("zhou"), member("lin"), member("chen")
	for _, actor := range []testworld.Actor{zhou, lin, chen} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	credential := installViewFixtureApp(t, repo, admin, project, "条件访问客户应用", "editor", []string{
		openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite, openplatformbiz.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage,
	})
	app := issueViewFixtureApp(t, repo, credential, nil)
	events := openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{"work_item.created", "work_item.updated", "work_item.linked"},
	}
	feed, err := repo.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), events)
	must(t, err)
	events.EndpointURL, events.SigningSeed = "https://events.example.test/conditional-visibility", bytes.Repeat([]byte{0x53}, 32)
	webhook, err := repo.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), events)
	must(t, err)
	prepared, err := repo.OpenPlatform.PrepareWebhookVerification(ctx, testSubscriptionActor(t, app), webhook.ID)
	must(t, err)
	_, err = repo.OpenPlatform.ActivateVerifiedWebhook(ctx, testSubscriptionActor(t, app), prepared)
	must(t, err)
	defer func() {
		must(t, repo.OpenPlatform.DeleteEventSubscription(ctx, testSubscriptionActor(t, app), webhook.ID))
	}()
	create := func(typ, title string, values map[string]json.RawMessage, assignees ...string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: typ, Title: title, Values: values, AssigneeIDs: assignees}, "")
		must(t, err)
		return record
	}
	sharedValues := map[string]json.RawMessage{"audience": json.RawMessage(`"shared"`), "review": json.RawMessage(`false`), "department": json.RawMessage(`"美术"`)}
	privateValues := map[string]json.RawMessage{"audience": json.RawMessage(`"internal"`), "review": json.RawMessage(`true`), "department": json.RawMessage(`"美术"`)}
	public := create("asset", "公开灯具", sharedValues)
	leased, err := repo.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if leased == nil || leased.SubscriptionID != webhook.ID || leased.Event.Resource.ID != public.ID {
		t.Fatalf("expected a currently public delivery: %+v", leased)
	}
	private := create("asset", "受限角色", privateValues, "zhou", "lin", "chen")
	unclassified := create("asset", "待分级道具", map[string]json.RawMessage{"review": json.RawMessage(`false`)}, "zhou")
	shot := create("shot", "SH010", nil)
	for _, record := range []workitemmodel.Record{public, private, unclassified} {
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{RelationID: "uses", SourceID: shot.ID, TargetID: record.ID})
		must(t, err)
	}
	checkVisibility := func(actor testworld.Actor, expected int, hidden ...string) {
		t.Helper()
		for _, id := range hidden {
			found, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, actor), project.ID, id)
			if err == nil {
				t.Fatalf("conditionally denied record %q was visible to %s (application %v)", found.Title, actor.MemberID, actor.IsApplication())
			}
			requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		}
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, workitemquery.RecordQueryInput{TypeIDs: []string{"asset"}, Limit: 30})
		must(t, err)
		links, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, actor), project.ID, shot.ID, workitemfixture.RecordLinkQueryInput{})
		must(t, err)
		rollups, err := repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, actor), project.ID, shot.ID)
		must(t, err)
		var count int
		if len(rollups.Items) != 1 {
			t.Fatalf("missing visibility rollup: %+v", rollups)
		}
		must(t, json.Unmarshal(rollups.Items[0].Value, &count))
		if len(page.Items) != expected || len(links.Items) != expected || count != expected {
			t.Fatalf("read paths disagree for %s: list=%d links=%d count=%d want=%d", actor.MemberID, len(page.Items), len(links.Items), count, expected)
		}
	}
	checkVisibility(zhou, 3)
	checkVisibility(lin, 1, private.ID, unclassified.ID)
	checkVisibility(chen, 1, private.ID, unclassified.ID)
	checkVisibility(app, 1, private.ID, unclassified.ID)
	visibility, err := repo.Definition.PreviewProjectPermissions(ctx, definitionActorForAPITest(t, admin), project.ID, definitionfixture.ProjectPermissionPreviewInput{MemberID: lin.MemberID, TypeID: "asset", RecordID: private.ID})
	must(t, err)
	if visibility.Record == nil || visibility.Record.Read.Reason != "record_visibility_rule_forbidden" {
		t.Fatalf("permission preview did not diagnose the conditional denial: %+v", visibility.Record)
	}

	memberWorkspace, err := repo.WorkItems.Workspace(ctx, workItemActorForAPITest(t, zhou), project.ID)
	must(t, err)
	if slices.ContainsFunc(memberWorkspace.Types, func(kind configmodel.Type) bool { return len(kind.VisibilityRules) > 0 }) {
		t.Fatal("member workspace exposed visibility rule expressions")
	}
	page, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), feed.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(page.Items) != 3 || slices.ContainsFunc(page.Items, func(event eventmodel.SubscriptionEvent) bool {
		encoded, err := json.Marshal(event)
		must(t, err)
		return bytes.Contains(encoded, []byte(private.ID)) || bytes.Contains(encoded, []byte(unclassified.ID))
	}) {
		t.Fatalf("unexpected event projection for restricted records: %+v", page.Items)
	}
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, app, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "asset", Title: "被条件拒绝的创建", Values: privateValues}, "conditional-create")
	requireDomainError(t, err, http.StatusForbidden, "record_visibility_rule_forbidden")
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, app, project.ID, public.ID, workitemtx.UpdateRecordTxInput{Revision: public.Revision, Values: privateValues})
	requireDomainError(t, err, http.StatusForbidden, "record_visibility_rule_forbidden")
	var forbiddenRows int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE project_id = $1 AND title = '被条件拒绝的创建'`, project.ID).Scan(&forbiddenRows))
	reloaded, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, app), project.ID, public.ID)
	must(t, err)
	if forbiddenRows != 0 || reloaded.Revision != public.Revision {
		t.Fatal("failed conditional write left a persisted change")
	}
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, public.ID, workitemtx.UpdateRecordTxInput{Revision: public.Revision, Values: privateValues})
	must(t, err)
	ready, err := repo.OpenPlatform.CheckWebhookDelivery(ctx, *leased)
	must(t, err)
	if ready {
		t.Fatal("customer webhook can still send a previously public record after reclassification")
	}
	current, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), feed.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(current.Items) != 1 || current.Items[0].Resource.ID != shot.ID {
		t.Fatalf("customer feed did not recheck current audience: %+v", current.Items)
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, review.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: review.Name, Revision: review.Revision, Active: true, MemberIDs: []string{"chen"},
	})
	must(t, err)
	checkVisibility(zhou, 1, private.ID, public.ID)
}
