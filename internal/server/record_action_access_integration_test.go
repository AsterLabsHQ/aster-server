package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordActionAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	lead := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	qa := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	outsider := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	secondAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "fang"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "工作项和字段权限")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types[0].Visibility = "participants"
	protected := configmodel.ProjectFieldBinding{FieldID: "evidence", ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"},
		DefaultValue: json.RawMessage(`"project-configured-default"`)}
	config.Types[0].FieldBindings[1] = protected
	config.Forms[0].Fields = append(config.Forms[0].Fields, configmodel.ProjectFormField{FieldID: "evidence"})
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "visible", Key: "visible", Name: "公开工作项"},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "私有子任务", IsTask: true, Visibility: "participants",
			FieldBindings: []configmodel.ProjectFieldBinding{protected}, RoleIDs: []string{"qa"}},
	)
	config.Relations = []configmodel.Relation{{ID: "visible-delivery", Name: "关联受理", ReverseName: "受理关联", SourceTypeID: "visible", TargetTypeID: "delivery"}}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{
		Name: "工作项权限验证", SpaceID: space.ID,
	}, config)
	must(t, err)
	for _, actor := range []testworld.Actor{lead, qa, outsider} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, secondAdmin.MemberID, "admin")
	must(t, err)
	projectConfig, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	projectConfig.TaskTemplates = []configmodel.TaskTemplate{{ID: "protected-template", Name: "私有交付清单", ParentTypeID: "delivery",
		Items: []configmodel.TaskTemplateItem{{ID: "proof", Title: "交付确认", TypeID: "private-task",
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"template-protected-value"`)}}},
	}}
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, owner), project.ID, projectContent(projectConfig))
	must(t, err)

	create := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "受限工作项",
		RoleAssignments: map[string][]string{"lead": {lead.MemberID}, "qa": {qa.MemberID}},
		Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"protected-evidence"`)},
	}
	const key = "record-access-replay"
	item, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, create, key)
	must(t, err)
	visible, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "visible", Title: "公开工作项"}, "")
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, outsider), project.ID, item.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, outsider), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Title: &create.Title})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, outsider), project.ID, item.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	firstNodeAction := workitemmodel.RecordNodeActionInput{Revision: unmatchedReviewNodeRevision, Attempt: 1, Action: "confirm"}
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, outsider), project.ID, item.ID, "intake", firstNodeAction)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	link := workitemmodel.Link{RelationID: "visible-delivery", SourceID: visible.ID, TargetID: item.ID}
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, outsider), project.ID, link)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, owner), project.ID, link)
	must(t, err)
	requireDomainError(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, outsider), project.ID, link), http.StatusNotFound, "record_not_found")
	must(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, lead), project.ID, link))

	projected, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, lead), project.ID, item.ID)
	must(t, err)
	if _, present := projected.Values["evidence"]; present {
		t.Fatal("record read exposed a protected field")
	}
	flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, lead), project.ID, item.ID)
	must(t, err)
	form := flow.Forms["routing-form"]
	if form == nil || !slices.ContainsFunc(form.Fields, func(field configmodel.Field) bool { return field.ID == "extended" }) ||
		slices.ContainsFunc(form.Fields, func(field configmodel.Field) bool { return field.ID == "evidence" }) {
		t.Fatal("node form exposed protected metadata or hid the usable field")
	}
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, lead), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Values: create.Values})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	firstNodeAction.Values = map[string]json.RawMessage{"extended": json.RawMessage("true"), "evidence": json.RawMessage(`"new-private-value"`)}
	firstNodeAction.Revision = requireNodeState(t, flow, "intake", "active").ActionRevision
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, lead), project.ID, item.ID, "intake", firstNodeAction)
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	delete(firstNodeAction.Values, "evidence")
	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, lead), project.ID, item.ID, "intake", firstNodeAction)
	must(t, err)
	assertField, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, qa), project.ID, item.ID)
	must(t, err)
	if flow.Revision != item.Revision+1 || string(assertField.Values["evidence"]) != `"protected-evidence"` {
		t.Fatal("rejected writes mutated the protected value or consumed the node attempt")
	}

	apply := planningmodel.CreateTaskTemplateApplyInput{AnchorDate: "2026-11-25"}
	catalog, err := world.Planning.TaskTemplateCatalog(ctx, planningActorForAPITest(t, lead), project.ID)
	must(t, err)
	if len(catalog.Items) != 1 || len(catalog.Items[0].Items[0].Values) != 0 {
		t.Fatal("task template catalog exposed a protected configured value")
	}
	_, err = world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, lead), project.ID, item.ID, "protected-template", apply)
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	batch, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, owner), project.ID, item.ID, "protected-template", apply)
	must(t, err)
	if len(batch.Items) != 1 || string(batch.Items[0].Values["evidence"]) != `"template-protected-value"` {
		t.Fatal("administrator could not apply an authorized task template")
	}
	_, err = world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, lead), project.ID, item.ID, "protected-template", apply)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	title := "更新后的私有标题"
	updated, err := world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, lead), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: flow.Revision, Title: &title})
	must(t, err)
	if updated.Title != title || updated.Values["evidence"] != nil {
		t.Fatal("ordinary update failed to project its response")
	}
	defaultInput := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "使用系统默认值"}
	withDefault, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, lead), project.ID, defaultInput, "")
	must(t, err)
	withDefaultAdmin, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, withDefault.ID)
	must(t, err)
	if withDefault.Values["evidence"] != nil || string(withDefaultAdmin.Values["evidence"]) != `"project-configured-default"` {
		t.Fatal("server configured default was not retained under the creation field projection")
	}
	assigned, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "仅经指派可见",
		AssigneeIDs: []string{outsider.MemberID}}, "")
	must(t, err)
	unassigned, err := world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, outsider), project.ID, assigned.ID, workitemtx.UpdateRecordTxInput{Revision: assigned.Revision, AssigneeIDs: []string{}})
	must(t, err)
	if unassigned.ID != assigned.ID || unassigned.Values["evidence"] != nil {
		t.Fatal("removing one's participation did not return a field-projected mutation response")
	}
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, outsider), project.ID, assigned.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	t.Run("applications cannot access participants-only records", func(t *testing.T) {
		scopes := []string{"work_items:read", "work_items:write"}
		installation := installAutomationApp(t, world, owner, project, "记录权限测试", "editor", scopes)
		app := issueReviewSubscriber(t, world.OpenPlatform, installation, nil)
		_, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, app), project.ID, item.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, app), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: updated.Revision, Title: &title})
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		_, err = world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, app), project.ID, defaultInput, "")
		requireDomainError(t, err, http.StatusForbidden, "record_type_access_forbidden")
	})

	t.Run("retired form field keeps its policy", func(t *testing.T) {
		pinned, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, create, "")
		must(t, err)
		_, err = editAPITestProjectDefinition(t, world, owner, project.ID, func(draft *configmodel.ProjectDefinition) {
			draft.Types[0].FieldBindings = slices.DeleteFunc(draft.Types[0].FieldBindings, func(binding configmodel.ProjectFieldBinding) bool {
				return binding.FieldID == "evidence"
			})
			for i := range draft.Forms {
				draft.Forms[i].Fields = []configmodel.ProjectFormField{{FieldID: "extended", Required: true}}
			}
		})
		must(t, err)
		_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, lead), project.ID, pinned.ID, "intake", workitemmodel.RecordNodeActionInput{
			Revision: automationNodeActionRevision(t, world, lead, project.ID, pinned.ID, "intake"), Attempt: 1, Action: "confirm",
			Values: map[string]json.RawMessage{"extended": json.RawMessage("true"), "evidence": json.RawMessage(`"retired-field-write"`)},
		})
		requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, lead), project.ID, pinned.ID)
		must(t, err)
		if flow.Revision != pinned.Revision || len(flow.Forms["routing-form"].Fields) != 1 {
			t.Fatal("pinning did not retain its original authorizations for the retired field")
		}
	})

	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, secondAdmin), project.ID, owner.MemberID, "editor")
	must(t, err)
	replayed, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, create, key)
	must(t, err)
	if replayed.ID != item.ID || replayed.Revision != item.Revision || replayed.Title != item.Title || replayed.Values["evidence"] != nil {
		t.Fatal("replay failed to retain its original receipt under the current field permissions")
	}
}
