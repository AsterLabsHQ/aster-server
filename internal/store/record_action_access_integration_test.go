package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func exerciseRecordActionAccess(t *testing.T, repo *store.Store, owner store.Principal) {
	t.Helper()
	ctx := t.Context()
	lead := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	qa := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	outsider := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	secondAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "fang"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "工作项和字段权限")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types[0].Visibility = "participants"
	protected := store.ProjectFieldBinding{FieldID: "evidence", ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"},
		DefaultValue: json.RawMessage(`"project-configured-default"`)}
	config.Types[0].FieldBindings[1] = protected
	config.Forms[0].Fields = append(config.Forms[0].Fields, store.ProjectFormField{FieldID: "evidence"})
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "visible", Key: "visible", Name: "公开工作项"},
		store.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "私有子任务", IsTask: true, Visibility: "participants",
			FieldBindings: []store.ProjectFieldBinding{protected}, RoleIDs: []string{"qa"}},
	)
	config.Relations = []store.Relation{{ID: "visible-delivery", Name: "关联受理", ReverseName: "受理关联", SourceTypeID: "visible", TargetTypeID: "delivery"}}
	draft, err := saveDefinitionFixtureDraft(ctx, repo, owner, space.ID, config)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, owner, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "工作项权限验证", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{lead, qa, outsider} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, secondAdmin.MemberID, "admin")
	must(t, err)
	projectConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	projectConfig.TaskTemplates = []store.TaskTemplate{{ID: "protected-template", Name: "私有交付清单", ParentTypeID: "delivery",
		Items: []store.TaskTemplateItem{{ID: "proof", Title: "交付确认", TypeID: "private-task",
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"template-protected-value"`)}}},
	}}
	_, err = publishRuntimeTypeFixture(ctx, repo, owner, project.ID, projectConfig)
	must(t, err)

	create := store.CreateRecordInput{TypeID: "delivery", Title: "受限工作项",
		RoleAssignments: map[string][]string{"lead": {lead.MemberID}, "qa": {qa.MemberID}},
		Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"protected-evidence"`)},
	}
	const key = "record-access-replay"
	item, err := createRecordForTest(repo, ctx, owner, project.ID, create, key)
	must(t, err)
	visible, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "visible", Title: "公开工作项"}, "")
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, outsider, project.ID, item.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = updateRecordForTest(repo, ctx, outsider, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, Title: &create.Title})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.RecordNodeFlow(ctx, outsider, project.ID, item.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	firstNodeAction := store.RecordNodeActionInput{Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "confirm"}
	_, err = repo.ActOnRecordNode(ctx, outsider, project.ID, item.ID, "intake", firstNodeAction)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	link := store.Link{RelationID: "visible-delivery", SourceID: visible.ID, TargetID: item.ID}
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(outsider), project.ID, link)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(owner), project.ID, link)
	must(t, err)
	requireDomainError(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(outsider), project.ID, link), http.StatusNotFound, "record_not_found")
	must(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(lead), project.ID, link))

	projected, err := readWorkItemRecord(repo, ctx, lead, project.ID, item.ID)
	must(t, err)
	if _, present := projected.Values["evidence"]; present {
		t.Fatal("record read exposed a protected field")
	}
	flow, err := repo.RecordNodeFlow(ctx, lead, project.ID, item.ID)
	must(t, err)
	form := flow.Forms["routing-form"]
	if form == nil || !slices.ContainsFunc(form.Fields, func(field store.Field) bool { return field.ID == "extended" }) ||
		slices.ContainsFunc(form.Fields, func(field store.Field) bool { return field.ID == "evidence" }) {
		t.Fatal("node form exposed protected metadata or hid the usable field")
	}
	_, err = updateRecordForTest(repo, ctx, lead, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, Values: create.Values})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	firstNodeAction.Values = map[string]json.RawMessage{"extended": json.RawMessage("true"), "evidence": json.RawMessage(`"new-private-value"`)}
	firstNodeAction.Revision = requireNodeState(t, flow, "intake", "active").ActionRevision
	_, err = repo.ActOnRecordNode(ctx, lead, project.ID, item.ID, "intake", firstNodeAction)
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	delete(firstNodeAction.Values, "evidence")
	flow, err = repo.ActOnRecordNode(ctx, lead, project.ID, item.ID, "intake", firstNodeAction)
	must(t, err)
	assertField, err := readWorkItemRecord(repo, ctx, qa, project.ID, item.ID)
	must(t, err)
	if flow.Revision != item.Revision+1 || string(assertField.Values["evidence"]) != `"protected-evidence"` {
		t.Fatal("rejected writes mutated the protected value or consumed the node attempt")
	}

	apply := store.ApplyTaskTemplateInput{AnchorDate: "2026-11-25"}
	catalog, err := store.PlanningForTest(repo).TaskTemplateCatalog(ctx, lead, project.ID)
	must(t, err)
	if len(catalog.Items) != 1 || len(catalog.Items[0].Items[0].Values) != 0 {
		t.Fatal("task template catalog exposed a protected configured value")
	}
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, lead, project.ID, item.ID, "protected-template", apply)
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	batch, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, item.ID, "protected-template", apply)
	must(t, err)
	if len(batch.Items) != 1 || string(batch.Items[0].Values["evidence"]) != `"template-protected-value"` {
		t.Fatal("administrator could not apply an authorized task template")
	}
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, lead, project.ID, item.ID, "protected-template", apply)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	title := "更新后的私有标题"
	updated, err := updateRecordForTest(repo, ctx, lead, project.ID, item.ID, store.UpdateRecordInput{Revision: flow.Revision, Title: &title})
	must(t, err)
	if updated.Title != title || updated.Values["evidence"] != nil {
		t.Fatal("ordinary update failed to project its response")
	}
	defaultInput := store.CreateRecordInput{TypeID: "delivery", Title: "使用系统默认值"}
	withDefault, err := createRecordForTest(repo, ctx, lead, project.ID, defaultInput, "")
	must(t, err)
	withDefaultAdmin, err := readWorkItemRecord(repo, ctx, owner, project.ID, withDefault.ID)
	must(t, err)
	if withDefault.Values["evidence"] != nil || string(withDefaultAdmin.Values["evidence"]) != `"project-configured-default"` {
		t.Fatal("server configured default was not retained under the creation field projection")
	}
	assigned, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "仅经指派可见",
		AssigneeIDs: []string{outsider.MemberID}}, "")
	must(t, err)
	unassigned, err := updateRecordForTest(repo, ctx, outsider, project.ID, assigned.ID, store.UpdateRecordInput{Revision: assigned.Revision, AssigneeIDs: []string{}})
	must(t, err)
	if unassigned.ID != assigned.ID || unassigned.Values["evidence"] != nil {
		t.Fatal("removing one's participation did not return a field-projected mutation response")
	}
	_, err = readWorkItemRecord(repo, ctx, outsider, project.ID, assigned.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	t.Run("applications cannot access participants-only records", func(t *testing.T) {
		scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
		definition, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.CreateApplicationInput{Name: "记录权限测试", Visibility: "private", Scopes: scopes})
		must(t, err)
		installation, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: definition.ID, Scopes: scopes})
		must(t, err)
		_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, installation.Installation.ID, project.ID, "editor")
		must(t, err)
		token, err := openPlatformTestService(repo).IssueApplicationToken(ctx, installation.ClientID, installation.ClientSecret, nil)
		must(t, err)
		app, err := resolveOpenPlatformTestPrincipal(ctx, repo, token.AccessToken)
		must(t, err)
		_, err = readWorkItemRecord(repo, ctx, app, project.ID, item.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		_, err = updateRecordForTest(repo, ctx, app, project.ID, item.ID, store.UpdateRecordInput{Revision: updated.Revision, Title: &title})
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		_, err = createRecordForTest(repo, ctx, app, project.ID, defaultInput, "")
		requireDomainError(t, err, http.StatusForbidden, "record_type_access_forbidden")
	})

	t.Run("retired form field keeps its policy", func(t *testing.T) {
		pinned, err := createRecordForTest(repo, ctx, owner, project.ID, create, "")
		must(t, err)
		newDraft, err := definitionFixtureDraft(ctx, repo, owner, space.ID)
		must(t, err)
		newDraft.Types[0].FieldBindings = slices.DeleteFunc(newDraft.Types[0].FieldBindings, func(binding store.ProjectFieldBinding) bool {
			return binding.FieldID == "evidence"
		})
		for i := range newDraft.Forms {
			newDraft.Forms[i].Fields = []store.ProjectFormField{{FieldID: "extended", Required: true}}
		}
		newDraft, err = saveDefinitionFixtureDraft(ctx, repo, owner, space.ID, newDraft)
		must(t, err)
		newRelease, err := publishDefinitionFixtureDraft(ctx, repo, owner, space.ID, newDraft.Revision)
		must(t, err)
		current, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		_, err = publishDefinitionFixtureToProject(ctx, repo, owner, project.ID, current.Revision, newRelease.Revision)
		must(t, err)
		_, err = repo.ActOnRecordNode(ctx, lead, project.ID, pinned.ID, "intake", store.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo, lead, project.ID, pinned.ID, "intake"), Attempt: 1, Action: "confirm",
			Values: map[string]json.RawMessage{"extended": json.RawMessage("true"), "evidence": json.RawMessage(`"retired-field-write"`)},
		})
		requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
		flow, err := repo.RecordNodeFlow(ctx, lead, project.ID, pinned.ID)
		must(t, err)
		if flow.Revision != pinned.Revision || len(flow.Forms["routing-form"].Fields) != 1 {
			t.Fatal("pinning did not retain its original authorizations for the retired field")
		}
	})

	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(secondAdmin), project.ID, owner.MemberID, "editor")
	must(t, err)
	replayed, err := createRecordForTest(repo, ctx, owner, project.ID, create, key)
	must(t, err)
	if replayed.ID != item.ID || replayed.Revision != item.Revision || replayed.Title != item.Title || replayed.Values["evidence"] != nil {
		t.Fatal("replay failed to retain its original receipt under the current field permissions")
	}
}
