package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectOwnedDefinitionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	localAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	blank, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "从空白配置完整交付流程"})
	must(t, err)
	if blank.SpaceID == "" || blank.TemplateID != "" {
		t.Fatalf("unexpected blank project scope: %+v", blank)
	}
	workspace := func(projectID string) store.Workspace {
		t.Helper()
		result, err := repo.Workspace(ctx, owner, projectID)
		must(t, err)
		return result
	}
	if first := workspace(blank.ID); len(first.Types)+len(first.Relations)+len(first.Modules)+len(first.Records) != 0 {
		t.Fatalf("blank project seeded business content: %+v", first)
	}
	spaceBefore, err := repo.SpaceDraft(ctx, owner, blank.SpaceID)
	must(t, err)
	virtual, err := repo.ProjectDefinitionDraft(ctx, owner, blank.ID)
	must(t, err)
	if virtual.Revision != 0 || virtual.BaseProjectRevision != 1 || len(virtual.Configuration.Types)+len(virtual.Configuration.Roles)+len(virtual.Configuration.Workflows) != 0 {
		t.Fatalf("blank virtual project draft was not empty: %+v", virtual)
	}
	saved, err := repo.SaveProjectDefinitionDraft(ctx, owner, blank.ID, store.SaveProjectDefinitionDraftInput{
		Revision: virtual.Revision, BaseProjectRevision: virtual.BaseProjectRevision, Configuration: nodeFlowConfiguration(),
	})
	must(t, err)
	if saved.Revision == 0 || saved.BaseProjectRevision != virtual.BaseProjectRevision || len(workspace(blank.ID).Types) != 0 {
		t.Fatalf("saving the draft unexpectedly changed the running model: %+v", saved)
	}
	_, err = repo.PublishProjectDefinitionDraft(ctx, owner, blank.ID, store.PublishProjectDefinitionDraftInput{
		Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
	})
	must(t, err)
	baseConfig, err := repo.Config(ctx, owner, blank.ID)
	must(t, err)
	assertProjectDefinitionOwner(t, baseConfig.DefinitionSource, blank.ID)
	baseRevision := baseConfig.DefinitionSource.ProjectRevision
	baseConfig.Modules = []store.Module{{ID: "delivery", TypeID: "delivery", Name: "交付工作项"}}
	baseConfig, err = repo.PublishConfig(ctx, owner, blank.ID, baseConfig)
	must(t, err)
	if baseConfig.DefinitionSource == nil || baseConfig.DefinitionSource.ProjectRevision != baseRevision || baseConfig.Revision <= baseRevision {
		t.Fatalf("publishing a module changed the business definition pin: %+v", baseConfig.DefinitionSource)
	}
	roles := map[string][]string{"lead": {owner.MemberID}, "developer": {owner.MemberID}, "qa": {owner.MemberID}}
	createDelivery := func(projectID, title string, assignments map[string][]string) store.Record {
		t.Helper()
		item, err := repo.CreateRecord(ctx, owner, projectID, store.CreateRecordInput{TypeID: "delivery", Title: title, RoleAssignments: assignments}, "")
		must(t, err)
		return item
	}
	createDelivery(blank.ID, "来源项目中的实际事项", roles)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{ProjectID: blank.ID, Name: "可复用的交付定义"})
	must(t, err)
	if !template.IndependentDefinitions || template.SpaceReleaseRevision != 0 || template.SpaceID != blank.SpaceID {
		t.Fatalf("save-as did not capture a portable independent definition: %+v", template)
	}
	baseTemplate, err := repo.TemplateRelease(ctx, owner, template.ID, template.Revision)
	must(t, err)
	if baseTemplate.SpaceConfiguration == nil || len(baseTemplate.SpaceConfiguration.Forms) != 2 || len(baseTemplate.Configuration.Modules) != 1 {
		t.Fatalf("save-as lost role workflow or project overlays: %+v", baseTemplate)
	}
	fromTemplate := func(name string, seed store.Template) store.Project {
		t.Helper()
		project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: name, SpaceID: seed.SpaceID, TemplateID: seed.ID, TemplateRevision: seed.Revision})
		must(t, err)
		starting := workspace(project.ID)
		if len(starting.Records)+len(starting.Links) != 0 || len(starting.Members) != 1 {
			t.Fatalf("template copied business records, relationships or membership: %+v", starting)
		}
		return project
	}
	a, b := fromTemplate("本地修改的项目 A", template), fromTemplate("保持模板配置的项目 B", template)
	_, err = repo.SetProjectMember(ctx, owner, a.ID, localAdmin.MemberID, "admin")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, a.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.SpaceDraft(ctx, localAdmin, blank.SpaceID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.ProjectDefinitionDraft(ctx, editor, a.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.ProjectDefinitionDraft(ctx, localAdmin, b.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	old := createDelivery(a.ID, "保留旧角色、表单和流程的在途事项", roles)
	branch, err := repo.ProjectDefinitionDraft(ctx, localAdmin, a.ID)
	must(t, err)
	if branch.Revision != 0 || branch.Configuration.Types[0].Name != "交付事项" || len(branch.Configuration.Forms) != 2 {
		t.Fatalf("project draft did not seed effective template definitions: %+v", branch)
	}
	_, err = repo.SaveProjectDefinitionDraft(ctx, editor, a.ID, store.SaveProjectDefinitionDraftInput{
		Revision: branch.Revision, BaseProjectRevision: branch.BaseProjectRevision, Configuration: branch.Configuration,
	})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	membersReady := make(chan struct{})
	results := make(chan error, 2)
	for _, label := range []string{"交付事项 A 甲", "交付事项 A 乙"} {
		go func() {
			<-membersReady
			_, err := repo.SaveProjectDefinitionDraft(ctx, localAdmin, a.ID, store.SaveProjectDefinitionDraftInput{
				Revision: branch.Revision, BaseProjectRevision: branch.BaseProjectRevision, Configuration: projectLocalDefinitionFixture(label),
			})
			results <- err
		}()
	}
	close(membersReady)
	var winners int
	for range 2 {
		if err := <-results; err == nil {
			winners++
		} else {
			requireDomainError(t, err, http.StatusConflict, "stale_project_definition_draft")
		}
	}
	if winners != 1 {
		t.Fatalf("expected exactly one concurrent draft save, got %d", winners)
	}
	branch, err = repo.ProjectDefinitionDraft(ctx, localAdmin, a.ID)
	must(t, err)
	localLabel := branch.Configuration.Types[0].Name
	if !slices.Contains([]string{"交付事项 A 甲", "交付事项 A 乙"}, localLabel) || workspace(a.ID).DefinitionConfiguration.Types[0].Name != "交付事项" {
		t.Fatalf("draft edit was lost or changed the live template-pinned project: %+v", branch)
	}
	publish := store.PublishProjectDefinitionDraftInput{Revision: branch.Revision, BaseProjectRevision: branch.BaseProjectRevision}
	_, err = repo.PublishProjectDefinitionDraft(ctx, editor, a.ID, publish)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	wrongBase := publish
	wrongBase.BaseProjectRevision++
	_, err = repo.PublishProjectDefinitionDraft(ctx, localAdmin, a.ID, wrongBase)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	wrongDraft := publish
	wrongDraft.Revision++
	_, err = repo.PublishProjectDefinitionDraft(ctx, localAdmin, a.ID, wrongDraft)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_draft")
	_, err = repo.PublishProjectDefinitionDraft(ctx, localAdmin, a.ID, publish)
	must(t, err)
	_, err = repo.PublishProjectDefinitionDraft(ctx, localAdmin, a.ID, publish)
	must(t, err)
	localConfig, err := repo.Config(ctx, owner, a.ID)
	must(t, err)
	assertProjectDefinitionOwner(t, localConfig.DefinitionSource, a.ID)
	if localConfig.Revision != publish.BaseProjectRevision+1 || len(localConfig.Modules) != 1 || localConfig.Modules[0].Name != "交付工作项" {
		t.Fatalf("definition publish lost overlays or repeated the mutation: %+v", localConfig)
	}
	assertProjectLocalModel(t, workspace(a.ID).DefinitionConfiguration, localLabel)
	for _, project := range []store.Project{blank, b} {
		live := workspace(project.ID)
		if live.DefinitionConfiguration == nil || len(live.DefinitionConfiguration.Types) != 1 || live.DefinitionConfiguration.Types[0].Name != "交付事项" ||
			len(live.DefinitionConfiguration.Workflows) != 1 || len(live.DefinitionConfiguration.Relations) != 0 {
			t.Fatalf("project A publication changed project %s: %+v", project.Name, live.DefinitionConfiguration)
		}
	}
	stillTemplate, err := repo.TemplateRelease(ctx, owner, template.ID, template.Revision)
	must(t, err)
	if !reflect.DeepEqual(stillTemplate, baseTemplate) {
		t.Fatal("project-local edits changed the template's immutable source version")
	}
	spaceAfter, err := repo.SpaceDraft(ctx, owner, blank.SpaceID)
	must(t, err)
	spaceReleases, err := repo.SpaceReleases(ctx, owner, blank.SpaceID)
	must(t, err)
	if !reflect.DeepEqual(spaceBefore, spaceAfter) || len(spaceReleases) != 0 {
		t.Fatal("publishing project definitions changed the shared space")
	}
	var localPublishes, siblingPublishes int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE project_id=$2 AND (payload #>> '{data,definitionProjectRevision}')::bigint=$4),
		count(*) FILTER (WHERE project_id=$3) FROM event_outbox WHERE tenant_id=$1 AND event_type='project.config_published'
		AND payload #>> '{resource,type}'='project_config'`, owner.TenantID, a.ID, b.ID, localConfig.DefinitionSource.ProjectRevision).
		Scan(&localPublishes, &siblingPublishes))
	if localPublishes != 1 || siblingPublishes != 0 {
		t.Fatalf("publication events were duplicated or delivered under the sibling: local=%d sibling=%d", localPublishes, siblingPublishes)
	}

	oldFlow, err := repo.RecordNodeFlow(ctx, owner, a.ID, old.ID)
	must(t, err)
	if oldFlow.NodeFlow.Nodes[0].FormID != "routing-form" || oldFlow.DefinitionSource == nil || oldFlow.DefinitionSource.TemplateID != template.ID {
		t.Fatalf("existing node flow no longer uses its pinned template definition: %+v", oldFlow)
	}
	advanceOld, err := repo.ActOnRecordNode(ctx, owner, a.ID, old.ID, "intake", store.RecordNodeActionInput{
		Revision: oldFlow.Revision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
	})
	must(t, err)
	requireNodeState(t, advanceOld, "intake", "completed")
	requireNodeState(t, advanceOld, "quick", "active")
	newRoles := map[string][]string{"lead": {owner.MemberID}, "developer": {owner.MemberID}, "qa": {owner.MemberID}, "release-manager": {localAdmin.MemberID}}
	newItem := createDelivery(a.ID, "按本地角色和表单验证的事项", newRoles)
	newFlow, err := repo.RecordNodeFlow(ctx, localAdmin, a.ID, newItem.ID)
	must(t, err)
	assertProjectDefinitionOwner(t, newFlow.DefinitionSource, a.ID)
	if newFlow.NodeFlow.Nodes[0].FormID != "project-routing" || newFlow.DefinitionSource.ProjectRevision != localConfig.DefinitionSource.ProjectRevision {
		t.Fatalf("new work item did not use the project definition: %+v", newFlow)
	}
	confirm := store.RecordNodeActionInput{Revision: newFlow.Revision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("false")}}
	_, err = repo.ActOnRecordNode(ctx, owner, a.ID, newItem.ID, "intake", confirm)
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.ActOnRecordNode(ctx, localAdmin, a.ID, newItem.ID, "intake", confirm)
	requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
	confirm.Values["approval-note"] = json.RawMessage(`"本地审批通过"`)
	advanced, err := repo.ActOnRecordNode(ctx, localAdmin, a.ID, newItem.ID, "intake", confirm)
	must(t, err)
	requireNodeState(t, advanced, "intake", "completed")
	updated, err := repo.Record(ctx, owner, a.ID, newItem.ID)
	must(t, err)
	if string(updated.Values["approval-note"]) != `"本地审批通过"` {
		t.Fatalf("new node form did not persist its project-local field: %+v", updated.Values)
	}
	var projectedProvenance int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)
		AND event_type IN ('work_item.created','work_item.node_completed') AND customer_payload #>> '{resource,id}'=$3
		AND (customer_payload #>> '{data,definitionProjectRevision}')::bigint=$4
		AND customer_payload #>> '{data,definitionTemplateId}' IS NULL`, owner.TenantID, a.ID, newItem.ID,
		localConfig.DefinitionSource.ProjectRevision).Scan(&projectedProvenance))
	if projectedProvenance != 2 {
		t.Fatalf("customer events did not carry the local definition pin on creation and node completion: %d", projectedProvenance)
	}
	expedited, err := repo.CreateRecord(ctx, owner, a.ID, store.CreateRecordInput{TypeID: "delivery", Title: "快速交付", WorkflowID: "expedited"}, "")
	must(t, err)
	if expedited.HasNodeFlow || expedited.Status != "queued" || expedited.WorkflowID != "expedited" {
		t.Fatalf("additional project-local workflow did not take effect: %+v", expedited)
	}
	vendor, err := repo.CreateRecord(ctx, owner, a.ID, store.CreateRecordInput{TypeID: "vendor", Title: "本地供应商"}, "")
	must(t, err)
	link := store.Link{RelationID: "vendor-delivery", SourceID: newItem.ID, TargetID: vendor.ID}
	_, err = repo.CreateLink(ctx, owner, a.ID, link)
	must(t, err)
	if !slices.Contains(workspace(a.ID).Links, link) {
		t.Fatal("project-local relationship did not take effect")
	}

	captured, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{ProjectID: a.ID, Name: "项目 A 另存的可编辑模板"})
	must(t, err)
	if !captured.IndependentDefinitions || captured.ID == template.ID {
		t.Fatalf("local save-as did not create a new independent template: %+v", captured)
	}
	third := fromTemplate("按项目 A 配置创建的新项目", captured)
	assertProjectLocalModel(t, workspace(third.ID).DefinitionConfiguration, localLabel)
	templateDraft, err := repo.TemplateDraft(ctx, owner, captured.ID)
	must(t, err)
	assertProjectLocalModel(t, templateDraft.SpaceConfiguration, localLabel)
	templateDraft.SpaceConfiguration.Types[0].Name = "只修改另存模板草稿"
	_, err = repo.SaveTemplateDraft(ctx, owner, captured.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: templateDraft.DraftRevision, Name: templateDraft.Name, SpaceConfiguration: templateDraft.SpaceConfiguration,
	})
	must(t, err)
	assertProjectLocalModel(t, workspace(third.ID).DefinitionConfiguration, localLabel)
	assertProjectLocalModel(t, workspace(a.ID).DefinitionConfiguration, localLabel)
}

func TestProjectOwnedDefinitionsRequireCrossSpaceConsentOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "已有跨空间授权的项目")
	must(t, err)
	definition := sampleSpaceConfiguration()
	definition.Revision = 1
	definition.Types[0].CrossSpaceFields = []store.SpaceCrossSpaceField{{ID: "delivery", Name: "跨空间交付", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"}}}
	release := publishAccessPolicyRelease(t, repo, owner, space.ID, definition)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "关系来源", SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
	must(t, err)
	target := createLinkTestProject(t, repo, owner, "关系对端")
	draft, err := repo.ProjectDefinitionDraft(ctx, owner, project.ID)
	must(t, err)
	if len(draft.Configuration.Types[0].CrossSpaceFields) != 1 {
		t.Fatal("project draft seed omitted the configured cross-space field")
	}
	draft, err = repo.SaveProjectDefinitionDraft(ctx, owner, project.ID, store.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)

	relation, err := repo.CreateCrossSpaceRelation(ctx, owner, project.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "跨空间关联", ReverseName: "来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: project.SpaceID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = repo.AcceptCrossSpaceRelation(ctx, owner, target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	create := func(projectID, title string) store.Record {
		t.Helper()
		item, err := repo.CreateRecord(ctx, owner, projectID, store.CreateRecordInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		return item
	}
	origin, receiver := create(project.ID, "已有来源工作项"), create(target.ID, "已有联动工作项")
	link, err := repo.CreateCrossSpaceRecordLink(ctx, owner, project.ID, origin.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: receiver.ID,
	})
	must(t, err)
	input := store.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}
	_, err = repo.PublishProjectDefinitionDraft(ctx, owner, project.ID, input)
	requireDomainError(t, err, http.StatusConflict, "project_definition_cross_space_in_use")
	var rejectedPublications int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND event_type='project.config_published'`,
		owner.TenantID, project.ID).Scan(&rejectedPublications))
	if rejectedPublications != 0 {
		t.Fatal("rejected project definition emitted a configuration event")
	}
	must(t, repo.DeleteCrossSpaceRecordLink(ctx, owner, project.ID, origin.ID, link.ID))
	adopted, err := repo.PublishProjectDefinitionDraft(ctx, owner, project.ID, input)
	must(t, err)
	assertProjectDefinitionOwner(t, adopted.DefinitionSource, project.ID)
	form, err := repo.CreateRecordForm(ctx, owner, project.ID, "bug")
	must(t, err)
	if len(form.CrossSpaceFields) != 1 || form.CrossSpaceFields[0].ID != "delivery" ||
		!form.CrossSpaceFields[0].ReadOnly || form.CrossSpaceFields[0].RelationID != "" {
		t.Fatalf("declaring a project-owned field either omitted it or granted access: %+v", form.CrossSpaceFields)
	}
}

func assertProjectDefinitionOwner(t *testing.T, source *store.ProjectTemplateDefinitionSource, projectID string) {
	t.Helper()
	if source == nil || source.Kind != "project" || source.ProjectID != projectID || source.ProjectRevision < 1 || source.TemplateID != "" {
		t.Fatalf("definition source does not belong to project %s: %+v", projectID, source)
	}
}

func assertProjectLocalModel(t *testing.T, config *store.SpaceConfiguration, name string) {
	t.Helper()
	if config == nil || len(config.Types) != 2 || len(config.Workflows) != 2 || len(config.Relations) != 1 ||
		!slices.ContainsFunc(config.Types, func(kind store.SpaceType) bool { return kind.ID == "delivery" && kind.Name == name }) ||
		!slices.ContainsFunc(config.Roles, func(role store.SpaceRole) bool { return role.ID == "release-manager" }) ||
		!slices.ContainsFunc(config.Fields, func(field store.SpaceField) bool { return field.ID == "approval-note" }) ||
		!slices.ContainsFunc(config.Forms, func(form store.SpaceForm) bool { return form.ID == "project-routing" }) {
		t.Fatalf("effective project-owned configuration is incomplete: %+v", config)
	}
}

func projectLocalDefinitionFixture(name string) store.SpaceConfiguration {
	config := nodeFlowConfiguration()
	config.Types[0].Name = name
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings, store.SpaceFieldBinding{FieldID: "approval-note"})
	config.Types[0].RoleIDs = append(config.Types[0].RoleIDs, "release-manager")
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, "expedited")
	config.Types = append(config.Types, store.SpaceType{ID: "vendor", Key: "vendor", Name: "供应商"})
	config.Fields = append(config.Fields, store.SpaceField{ID: "approval-note", Key: "approval-note", Name: "本地审批意见", Kind: "text"})
	config.Roles = append(config.Roles, store.SpaceRole{ID: "release-manager", Key: "release-manager", Name: "本地发布负责人"})
	config.Forms = append(config.Forms, store.SpaceForm{ID: "project-routing", Key: "project-routing", Name: "本地验收路径", TypeID: "delivery", Context: "transition",
		Fields: []store.SpaceFormField{{FieldID: "extended", Required: true}, {FieldID: "approval-note", Required: true}}})
	config.Workflows[0].NodeFlow.Nodes[0].FormID = "project-routing"
	config.Workflows[0].NodeFlow.Nodes[0].RoleIDs = []string{"release-manager"}
	config.Workflows = append(config.Workflows, store.SpaceWorkflow{ID: "expedited", Key: "expedited", Name: "快速交付", InitialStatusID: "queued",
		Statuses:    []store.WorkflowStatus{{ID: "queued", Name: "待确认", Category: "todo"}, {ID: "complete", Name: "已完成", Category: "done"}},
		Transitions: []store.SpaceWorkflowTransition{{From: "queued", To: "complete"}}})
	config.Relations = append(config.Relations, store.Relation{ID: "vendor-delivery", Name: "供应商", ReverseName: "交付事项", SourceTypeID: "delivery", TargetTypeID: "vendor"})
	return config
}
