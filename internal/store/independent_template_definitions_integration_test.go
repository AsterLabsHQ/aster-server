package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseIndependentTemplateDefinitions(t *testing.T, db *sql.DB, repo *store.Store, owner, editor, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, owner, "模板定义互相独立")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, editor.MemberID, "member")
	must(t, err)
	spaceDraft, err := repo.SpaceDraft(ctx, owner, space.ID)
	must(t, err)
	input := store.CreateTemplateInput{Name: "缺陷模板", SpaceID: space.ID, DraftOnly: true, IndependentDefinitions: true}
	_, err = repo.CreateTemplate(ctx, editor, input)
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.CreateTemplate(ctx, foreign, input)
	requireStatus(t, err, http.StatusNotFound)
	identity, err := repo.CreateTemplate(ctx, owner, input)
	must(t, err)
	draft, err := repo.TemplateDraft(ctx, owner, identity.ID)
	must(t, err)
	if !identity.IndependentDefinitions || identity.Revision != 0 || draft.SpaceConfiguration == nil || len(draft.SpaceConfiguration.Types) != 0 || draft.SpaceReleaseRevision != 0 {
		t.Fatalf("independent template did not start with its own empty draft: %+v", draft)
	}
	_, err = repo.TemplateDraft(ctx, editor, identity.ID)
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.TemplateDraft(ctx, foreign, identity.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.TemplateRelease(ctx, owner, identity.ID, 1)
	requireStatus(t, err, http.StatusNotFound)
	listed, err := repo.TemplateDrafts(ctx, owner)
	must(t, err)
	if !slices.ContainsFunc(listed, func(candidate store.ProjectTemplateDraftSummary) bool {
		return candidate.ID == identity.ID && candidate.IndependentDefinitions
	}) {
		t.Fatalf("draft list does not identify the independent template: %+v", listed)
	}

	definitions := sampleSpaceConfiguration()
	definitions.Revision = 1
	definitions.Types[0].CreateFormID = "intake"
	definitions.Types[0].DetailFormID = "overview"
	definitions.Types[0].DetailFormVariants = []store.SpaceDetailFormVariant{{FormID: "quality-detail", RoleIDs: []string{"qa"}}}
	definitions.Forms = append(definitions.Forms,
		store.SpaceForm{ID: "intake", Key: "intake", Name: "创建缺陷", TypeID: "bug", Context: "create", RequiredRoleIDs: []string{"qa"},
			Fields: []store.SpaceFormField{{FieldID: "priority", Required: true}}},
		store.SpaceForm{ID: "overview", Key: "overview", Name: "缺陷摘要", TypeID: "bug", Context: "detail", Fields: []store.SpaceFormField{{FieldID: "priority"}}},
		store.SpaceForm{ID: "quality-detail", Key: "quality-detail", Name: "质检详情", TypeID: "bug", Context: "detail", Fields: []store.SpaceFormField{{FieldID: "evidence"}}},
	)
	modules := []store.Module{{ID: "bugs", TypeID: "bug", Name: "缺陷导航", DefaultViewID: "bug-view"}}
	views := []store.ProjectTemplateSharedView{{SourceID: "bug-view", ViewInput: store.ViewInput{
		Name: "打开的缺陷", TypeID: "bug", Mode: "list", Visibility: "shared", StatusID: "open",
	}}}
	// Navigation can be drafted before its work item type and default view exist.
	draft, err = repo.SaveTemplateDraft(ctx, owner, identity.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, Modules: &modules,
	})
	must(t, err)
	blocked, err := repo.ValidateTemplateDraftPublication(ctx, owner, identity.ID, draft.DraftRevision)
	must(t, err)
	if blocked.CanPublish || blocked.DraftRevision != draft.DraftRevision || len(blocked.Issues) != 1 || blocked.Summary.WorkItemTypes != 0 || blocked.Summary.Modules != 1 {
		t.Fatalf("expected dry run to detect a missing module type: %+v", blocked)
	}
	_, err = repo.PublishTemplateDraft(ctx, owner, identity.ID, draft.DraftRevision)
	requireDomainError(t, err, http.StatusBadRequest, blocked.Issues[0].Code)
	if err.Error() != blocked.Issues[0].Message {
		t.Fatalf("dry run and publication reported different messages: %+v / %v", blocked, err)
	}
	draftRevision := draft.DraftRevision
	edits := store.SaveProjectTemplateDraftInput{DraftRevision: draftRevision, Name: draft.Name, SpaceConfiguration: &definitions, Modules: &modules, SharedViews: &views}
	draft, err = repo.SaveTemplateDraft(ctx, owner, identity.ID, edits)
	must(t, err)
	_, err = repo.SaveTemplateDraft(ctx, owner, identity.ID, edits)
	requireDomainError(t, err, http.StatusConflict, "stale_template_draft")
	_, err = repo.PublishTemplateDraft(ctx, owner, identity.ID, draftRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_template_draft")
	_, err = repo.ValidateTemplateDraftPublication(ctx, owner, identity.ID, draftRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_template_draft")
	_, err = repo.ValidateTemplateDraftPublication(ctx, editor, identity.ID, draft.DraftRevision)
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.ValidateTemplateDraftPublication(ctx, foreign, identity.ID, draft.DraftRevision)
	requireStatus(t, err, http.StatusNotFound)
	validated, err := repo.ValidateTemplateDraftPublication(ctx, owner, identity.ID, draft.DraftRevision)
	must(t, err)
	if !validated.CanPublish || len(validated.Issues) != 0 || validated.Summary.WorkItemTypes != len(definitions.Types) ||
		validated.Summary.SharedViews != len(views) || validated.Summary.Forms != len(definitions.Forms) {
		t.Fatalf("expected completed publication preflight with exact definition summary: %+v", validated)
	}
	unchanged, err := repo.TemplateDraft(ctx, owner, identity.ID)
	must(t, err)
	if !reflect.DeepEqual(draft, unchanged) {
		t.Fatalf("validation modified the template draft: before %+v, after %+v", draft, unchanged)
	}
	_, err = repo.TemplateRelease(ctx, owner, identity.ID, 1)
	requireStatus(t, err, http.StatusNotFound)
	first, err := repo.PublishTemplateDraft(ctx, owner, identity.ID, draft.DraftRevision)
	must(t, err)
	if first.Revision != 1 || !first.IndependentDefinitions || first.SpaceReleaseRevision != 0 || first.SpaceConfiguration == nil || len(first.SpaceConfiguration.Types) != 2 {
		t.Fatalf("definition snapshot missing from release: %+v", first)
	}
	_, err = repo.TemplateRelease(ctx, editor, identity.ID, first.Revision)
	must(t, err)
	_, err = repo.TemplateRelease(ctx, foreign, identity.ID, first.Revision)
	requireStatus(t, err, http.StatusNotFound)
	projectInput := store.CreateProjectInput{Name: "按缺陷模板 v1 创建", SpaceID: space.ID, TemplateID: identity.ID, TemplateRevision: first.Revision, IdempotencyKey: "owned-v1"}
	_, err = repo.CreateProject(ctx, foreign, projectInput)
	requireStatus(t, err, http.StatusNotFound)
	wrongSpace, err := repo.CreateSpace(ctx, owner, "同租户其他空间")
	must(t, err)
	wrongScope := projectInput
	wrongScope.SpaceID = wrongSpace.ID
	_, err = repo.CreateProject(ctx, owner, wrongScope)
	requireDomainError(t, err, http.StatusBadRequest, "space_template_scope_mismatch")
	firstProject, err := repo.CreateProject(ctx, owner, projectInput)
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, firstProject.ID, editor.MemberID, "editor")
	must(t, err)
	firstRecord := createIndependentTemplateRecord(t, repo, owner, editor, firstProject.ID)

	// A second template can use the same definition IDs without borrowing the first template's labels or defaults.
	otherIdentity, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "资产模板", SpaceID: space.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	otherDraft, err := repo.TemplateDraft(ctx, owner, otherIdentity.ID)
	must(t, err)
	assetDefs := sampleSpaceConfiguration()
	assetDefs.Revision = 1
	assetDefs.Types[0].Name = "拍摄资产"
	assetDefs.Types[0].FieldBindings[0].DefaultValue = json.RawMessage(`"normal"`)
	assetDefs.Workflows[0].Statuses = append(assetDefs.Workflows[0].Statuses, store.WorkflowStatus{ID: "building", Name: "制作中", Category: "in_progress"})
	assetDefs.Workflows[0].Transitions = nil
	assetDefs.Workflows[0].NodeFlow = &store.SpaceNodeFlow{StartNodeID: "deliver", InProgressStatusID: "building", CompletedStatusID: "closed",
		Nodes: []store.SpaceWorkflowNode{{ID: "deliver", Name: "确认交付", Completion: "any", RoleIDs: []string{"qa"}, FormID: "verify"}}}
	otherDraft, err = repo.SaveTemplateDraft(ctx, owner, otherIdentity.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: otherDraft.DraftRevision, Name: otherDraft.Name, SpaceConfiguration: &assetDefs,
	})
	must(t, err)
	otherRelease, err := repo.PublishTemplateDraft(ctx, owner, otherIdentity.ID, otherDraft.DraftRevision)
	must(t, err)
	assetProject, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "按资产模板创建", SpaceID: space.ID, TemplateID: otherRelease.ID, TemplateRevision: otherRelease.Revision,
	})
	must(t, err)
	assetWorkspace := checkIndependentProjectWorkspace(t, repo, owner, assetProject.ID, otherRelease.ID, 1, "拍摄资产")
	if len(assetWorkspace.Records) != 0 || !slices.ContainsFunc(assetWorkspace.DefinitionConfiguration.Types, func(def store.SpaceType) bool {
		return def.ID == "bug" && string(def.FieldBindings[0].DefaultValue) == `"normal"`
	}) {
		t.Fatalf("second template leaked the original definitions or records: %+v", assetWorkspace)
	}
	checkIndependentNodeFlow(t, repo, owner, assetProject.ID, otherRelease.ID)

	definitions.Types[0].Name = "缺陷改版"
	definitions.Types[0].FieldBindings = append(definitions.Types[0].FieldBindings, store.SpaceFieldBinding{FieldID: "release-note"})
	definitions.Fields = append(definitions.Fields, store.SpaceField{ID: "release-note", Key: "release-note", Name: "发布说明", Kind: "text"})
	definitions.Forms[0].Fields = []store.SpaceFormField{{FieldID: "release-note", Required: true}}
	draft, err = repo.SaveTemplateDraft(ctx, owner, identity.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, SpaceConfiguration: &definitions,
	})
	must(t, err)
	second, err := repo.PublishTemplateDraft(ctx, owner, identity.ID, draft.DraftRevision)
	must(t, err)
	replayed, err := repo.PublishTemplateDraft(ctx, owner, identity.ID, first.DraftRevision)
	must(t, err)
	if second.Revision != 2 || !reflect.DeepEqual(replayed, first) {
		t.Fatalf("later publication or retry changed history: v2=%d replayed=%+v", second.Revision, replayed)
	}
	projectReplay, err := repo.CreateProject(ctx, owner, projectInput)
	must(t, err)
	if projectReplay != firstProject {
		t.Fatalf("creating a project from a pinned definition did not replay its durable result: %+v", projectReplay)
	}
	lateV1, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "改版后仍用模板 v1", SpaceID: space.ID, TemplateID: identity.ID, TemplateRevision: 1,
	})
	must(t, err)
	checkIndependentProjectWorkspace(t, repo, owner, lateV1.ID, identity.ID, 1, "缺陷")
	secondProject, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "按缺陷模板 v2 创建", SpaceID: space.ID, TemplateID: identity.ID, TemplateRevision: second.Revision,
	})
	must(t, err)
	secondWorkspace := checkIndependentProjectWorkspace(t, repo, owner, secondProject.ID, identity.ID, 2, "缺陷改版")
	firstWorkspace := checkIndependentProjectWorkspace(t, repo, owner, firstProject.ID, identity.ID, 1, "缺陷")
	if len(firstWorkspace.Modules) != 1 || len(secondWorkspace.Modules) != 1 || firstWorkspace.Modules[0].DefaultViewID == secondWorkspace.Modules[0].DefaultViewID {
		t.Fatalf("copied navigation did not remap the shared views: v1=%+v v2=%+v", firstWorkspace.Modules, secondWorkspace.Modules)
	}
	for _, workspace := range []store.Workspace{firstWorkspace, secondWorkspace} {
		copiedViews, err := repo.Views(ctx, owner, workspace.Project.ID)
		must(t, err)
		if len(copiedViews) != 1 || workspace.Modules[0].DefaultViewID != copiedViews[0].ID || copiedViews[0].ID == "bug-view" {
			t.Fatalf("module lost its remapped view: modules=%+v views=%+v", workspace.Modules, copiedViews)
		}
	}
	if len(firstWorkspace.Links) != 1 || len(secondWorkspace.Records) != 0 || len(secondWorkspace.Links) != 0 {
		t.Fatalf("record and relation data were not isolated: v1.links=%d v2.records=%d v2.links=%d",
			len(firstWorkspace.Links), len(secondWorkspace.Records), len(secondWorkspace.Links))
	}

	current, err := repo.Config(ctx, owner, firstProject.ID)
	must(t, err)
	assertIndependentDefinitionSource(t, current.DefinitionSource, identity.ID, 1)
	spoofed := current
	spoofed.DefinitionSource = &store.ProjectTemplateDefinitionSource{Kind: "project_template", TemplateID: otherRelease.ID, TemplateRevision: 1}
	_, err = repo.PublishConfig(ctx, owner, firstProject.ID, spoofed)
	requireDomainError(t, err, http.StatusConflict, "template_definition_source_managed")
	current.Modules[0].Name = "项目自己的缺陷导航"
	published, err := repo.PublishConfig(ctx, owner, firstProject.ID, current)
	must(t, err)
	assertIndependentDefinitionSource(t, published.DefinitionSource, identity.ID, 1)
	for i := range published.Types {
		if published.Types[i].ID == "bug" {
			published.Types[i].Name = "非法覆盖模板类型"
		}
	}
	_, err = repo.PublishConfig(ctx, owner, firstProject.ID, published)
	requireStatus(t, err, http.StatusConflict)
	checkIndependentProjectWorkspace(t, repo, owner, firstProject.ID, identity.ID, 1, "缺陷")
	recordToMigrate, err := repo.CreateRecord(ctx, owner, firstProject.ID, store.CreateRecordInput{
		TypeID: "bug", Title: "显式采用新版流程", WorkflowID: "hotfix", RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	}, "")
	must(t, err)
	target := adoptIndependentTemplateDefinitions(t, repo, owner, firstProject, identity.ID, published.Revision)
	assertIndependentDefinitionSource(t, recordToMigrate.DefinitionSource, identity.ID, 1)
	migrateIndependentTemplateRecord(t, db, repo, owner, editor, firstProject.ID, recordToMigrate, target, identity.ID)

	closed := "closed"
	_, err = repo.UpdateRecord(ctx, owner, firstProject.ID, firstRecord.ID, store.UpdateRecordInput{Revision: firstRecord.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	_, err = repo.UpdateRecord(ctx, editor, firstProject.ID, firstRecord.ID, store.UpdateRecordInput{Revision: firstRecord.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
	finished, err := repo.UpdateRecord(ctx, editor, firstProject.ID, firstRecord.ID, store.UpdateRecordInput{
		Revision: firstRecord.Revision, Status: &closed, TransitionValues: map[string]json.RawMessage{"evidence": json.RawMessage(`"v1 验证意见"`)},
	})
	must(t, err)
	if finished.Status != closed || string(finished.Values["evidence"]) != `"v1 验证意见"` {
		t.Fatalf("old workflow no longer accepts its pinned form: %+v", finished)
	}
	assertIndependentDefinitionSource(t, finished.DefinitionSource, identity.ID, 1)
	assertIndependentPublicationsDidNotChangeSpace(t, db, repo, owner, space.ID, spaceDraft)
	checkIndependentTemplateCapture(t, repo, owner, firstProject, "缺陷改版")
	checkIndependentTemplateSharedSeed(t, repo, owner, space.ID)
}

func adoptIndependentTemplateDefinitions(t *testing.T, repo *store.Store, owner store.Principal, project store.Project, templateID string, projectRevision int64) store.ProjectConfig {
	t.Helper()
	ctx := t.Context()
	input := store.ProjectTemplateUpgradeInput{TemplateRevision: 2, ExpectedRevision: projectRevision, Sections: []string{"spaceConfiguration"}}
	preview, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	if !preview.CanApply || preview.PreviewHash == "" {
		t.Fatalf("project cannot preview a compatible independent template revision: %+v", preview)
	}
	target, err := repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, preview.PreviewHash)
	must(t, err)
	assertIndependentDefinitionSource(t, target.DefinitionSource, templateID, 2)
	workspace, err := repo.Workspace(ctx, owner, project.ID)
	must(t, err)
	assertIndependentDefinitionSource(t, workspace.DefinitionSource, templateID, 2)
	if workspace.Project.TemplateRevision != 1 || len(workspace.Modules) != 1 || workspace.Modules[0].Name != "项目自己的缺陷导航" {
		t.Fatalf("adoption lost creation provenance or the unselected project edits: %+v", workspace)
	}
	return target
}

func migrateIndependentTemplateRecord(t *testing.T, db *sql.DB, repo *store.Store, owner, editor store.Principal, projectID string, record store.Record, target store.ProjectConfig, templateID string) {
	t.Helper()
	ctx := t.Context()
	input := store.RecordWorkflowMigrationInput{ExpectedConfigRevision: target.Revision, Records: []store.RecordWorkflowMigrationRecordInput{{
		RecordID: record.ID, ExpectedRevision: record.Revision, TargetWorkflowID: "hotfix", TargetStatusID: "open",
	}}}
	preview, err := repo.PreviewRecordWorkflowMigration(ctx, owner, projectID, input)
	must(t, err)
	if !preview.CanApply || len(preview.Items) != 1 || preview.Items[0].Action != "migrate" || preview.TargetSpaceReleaseRevision != 0 {
		t.Fatalf("migrating the same workflow ID to a newer template definition must change its source: %+v", preview)
	}
	assertIndependentDefinitionSource(t, preview.TargetDefinitionSource, templateID, 2)
	assertIndependentDefinitionSource(t, preview.Items[0].SourceDefinitionSource, templateID, 1)
	assertIndependentDefinitionSource(t, preview.Items[0].TargetDefinitionSource, templateID, 2)
	result, err := repo.ApplyRecordWorkflowMigration(ctx, owner, projectID, input, preview.PreviewHash)
	must(t, err)
	if len(result.Items) != 1 {
		t.Fatalf("missing migrated work item: %+v", result)
	}
	migrated := result.Items[0]
	assertIndependentDefinitionSource(t, migrated.DefinitionSource, templateID, 2)
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.workflow_migrated'
		AND payload #>> '{resource,id}'=$3 AND payload #>> '{data,definitionTemplateId}'=$4
		AND payload #>> '{data,definitionTemplateRevision}'='2' AND payload #> '{data,spaceReleaseRevision}' IS NULL`,
		owner.TenantID, projectID, record.ID, templateID).Scan(&events))
	if events != 1 {
		t.Fatalf("migration outbox did not identify the new template definition: %d", events)
	}
	closed := "closed"
	_, err = repo.UpdateRecord(ctx, editor, projectID, record.ID, store.UpdateRecordInput{Revision: migrated.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
	confirmed, err := repo.UpdateRecord(ctx, editor, projectID, record.ID, store.UpdateRecordInput{
		Revision: migrated.Revision, Status: &closed, TransitionValues: map[string]json.RawMessage{"release-note": json.RawMessage(`"v2 发布说明"`)},
	})
	must(t, err)
	assertIndependentDefinitionSource(t, confirmed.DefinitionSource, templateID, 2)
}

func createIndependentTemplateRecord(t *testing.T, repo *store.Store, owner, reviewer store.Principal, projectID string) store.Record {
	t.Helper()
	ctx := t.Context()
	form, err := repo.CreateRecordForm(ctx, owner, projectID, "bug")
	must(t, err)
	if form.ID != "intake" || form.DefaultWorkflowID != "regular" || !slices.Equal(form.RequiredRoleIDs, []string{"qa"}) || len(form.Fields) != 1 || form.Fields[0].ID != "priority" {
		t.Fatalf("creation form lost the independent definition: %+v", form)
	}
	bug, err := repo.CreateRecord(ctx, owner, projectID, store.CreateRecordInput{
		TypeID: "bug", Title: "固定到模板第一版", WorkflowID: "hotfix", RoleAssignments: map[string][]string{"qa": {reviewer.MemberID}},
	}, "")
	must(t, err)
	if form.SpaceReleaseRevision > 0 || !reflect.DeepEqual(form.DefinitionSource, bug.DefinitionSource) {
		t.Fatalf("creation form and record refer to different definition sources: form=%+v record=%+v", form, bug)
	}
	requirement, err := repo.CreateRecord(ctx, owner, projectID, store.CreateRecordInput{
		TypeID: "requirement", Title: "关联需求", Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
	}, "")
	must(t, err)
	_, err = repo.CreateLink(ctx, owner, projectID, store.CreateLinkInput{RelationID: "issue_requirement", SourceID: bug.ID, TargetID: requirement.ID})
	must(t, err)
	defaultForm, err := repo.RecordDetailForm(ctx, owner, projectID, bug.ID)
	must(t, err)
	qualityForm, err := repo.RecordDetailForm(ctx, reviewer, projectID, bug.ID)
	must(t, err)
	if defaultForm.ID != "overview" || len(defaultForm.Fields) != 1 || defaultForm.Fields[0].ID != "priority" ||
		qualityForm.ID != "quality-detail" || len(qualityForm.Fields) != 1 || qualityForm.Fields[0].ID != "evidence" {
		t.Fatalf("detail layout did not follow the record role: owner=%+v reviewer=%+v", defaultForm, qualityForm)
	}
	return bug
}

func checkIndependentNodeFlow(t *testing.T, repo *store.Store, owner store.Principal, projectID, templateID string) {
	t.Helper()
	ctx := t.Context()
	record, err := repo.CreateRecord(ctx, owner, projectID, store.CreateRecordInput{
		TypeID: "bug", Title: "资产完成节点", RoleAssignments: map[string][]string{"qa": {owner.MemberID}},
	}, "")
	must(t, err)
	flow, err := repo.RecordNodeFlow(ctx, owner, projectID, record.ID)
	must(t, err)
	assertIndependentDefinitionSource(t, flow.DefinitionSource, templateID, 1)
	if !record.HasNodeFlow || flow.SpaceReleaseRevision != 0 || len(flow.Nodes) != 1 || !flow.Nodes[0].CanConfirm ||
		!slices.Equal(flow.Nodes[0].WritableFieldIDs, []string{"evidence"}) {
		t.Fatalf("independent node flow omitted its form or action: record=%+v flow=%+v", record, flow)
	}
	finished, err := repo.ActOnRecordNode(ctx, owner, projectID, record.ID, "deliver", store.RecordNodeActionInput{
		Action: "confirm", Revision: flow.Revision, Attempt: flow.Nodes[0].Attempt,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"素材齐全"`)},
	})
	must(t, err)
	assertIndependentDefinitionSource(t, finished.DefinitionSource, templateID, 1)
	if finished.State != "completed" {
		t.Fatalf("independent node command did not complete: %+v", finished)
	}
}

func checkIndependentProjectWorkspace(t *testing.T, repo *store.Store, owner store.Principal, projectID, templateID string, revision int64, typeName string) store.Workspace {
	t.Helper()
	workspace, err := repo.Workspace(t.Context(), owner, projectID)
	must(t, err)
	assertIndependentDefinitionSource(t, workspace.DefinitionSource, templateID, revision)
	if workspace.Project.TemplateID != templateID || workspace.Project.TemplateRevision != revision || workspace.SpaceRelease != nil ||
		workspace.DefinitionConfiguration == nil || !slices.ContainsFunc(workspace.Types, func(kind store.Type) bool {
		return kind.ID == "bug" && kind.Name == typeName
	}) {
		t.Fatalf("wrong effective project source, expected type name %q: %+v", typeName, workspace)
	}
	return workspace
}

func assertIndependentDefinitionSource(t *testing.T, source *store.ProjectTemplateDefinitionSource, templateID string, revision int64) {
	t.Helper()
	want := store.ProjectTemplateDefinitionSource{Kind: "project_template", TemplateID: templateID, TemplateRevision: revision}
	if source == nil || *source != want {
		t.Fatalf("effective definition source mismatch: want %+v, got %+v", want, source)
	}
}

func assertIndependentPublicationsDidNotChangeSpace(t *testing.T, db *sql.DB, repo *store.Store, owner store.Principal, spaceID string, prior store.SpaceConfiguration) {
	t.Helper()
	ctx := t.Context()
	after, err := repo.SpaceDraft(ctx, owner, spaceID)
	must(t, err)
	releases, err := repo.SpaceReleases(ctx, owner, spaceID)
	must(t, err)
	if !reflect.DeepEqual(prior, after) || len(releases) != 0 {
		t.Fatalf("template editing changed the shared space draft or releases: before=%+v after=%+v releases=%+v", prior, after, releases)
	}
	var events, otherEvents, ownedEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type = 'space.project_template_published'),
		count(*) FILTER (WHERE event_type NOT IN ('space.project_template_published', 'space.membership_updated')),
		count(*) FILTER (WHERE payload #>> '{data,independentDefinitions}' = 'true' AND payload #> '{data,spaceReleaseRevision}' IS NULL)
		FROM space_config_outbox WHERE tenant_id = $1 AND space_id = $2`, owner.TenantID, spaceID).Scan(&events, &otherEvents, &ownedEvents))
	if events != 3 || ownedEvents != events || otherEvents != 0 {
		t.Fatalf("template publication emitted incorrect space outbox events: template=%d with owned source=%d other=%d", events, ownedEvents, otherEvents)
	}
}

func checkIndependentTemplateCapture(t *testing.T, repo *store.Store, owner store.Principal, source store.Project, typeName string) {
	t.Helper()
	ctx := t.Context()
	captured, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{Name: "采集正在采用的项目定义", ProjectID: source.ID})
	must(t, err)
	if !captured.IndependentDefinitions || captured.SpaceReleaseRevision != 0 {
		t.Fatalf("capturing an independent project retained the wrong definition source: %+v", captured)
	}
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "根据采集模板创建", SpaceID: source.SpaceID, TemplateID: captured.ID, TemplateRevision: captured.Revision,
	})
	must(t, err)
	workspace := checkIndependentProjectWorkspace(t, repo, owner, project.ID, captured.ID, captured.Revision, typeName)
	if len(workspace.Records) > 0 || len(workspace.Links) > 0 {
		t.Fatalf("capture copied work items or their links: %+v", workspace)
	}
}

func checkIndependentTemplateSharedSeed(t *testing.T, repo *store.Store, owner store.Principal, spaceID string) {
	t.Helper()
	ctx := t.Context()
	shared := sampleSpaceConfiguration()
	shared.Revision = 1
	shared.Types[0].Name = "正式空间类型"
	release := publishAccessPolicyRelease(t, repo, owner, spaceID, shared)
	seeded, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "复制空间定义到模板", SpaceID: spaceID, SpaceReleaseRevision: release.Revision, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	draft, err := repo.TemplateDraft(ctx, owner, seeded.ID)
	must(t, err)
	if !draft.IndependentDefinitions || draft.SpaceReleaseRevision != 0 || draft.SpaceConfiguration == nil ||
		!reflect.DeepEqual(draft.SpaceConfiguration.Types, release.Configuration.Types) {
		t.Fatalf("template seed did not copy the space definitions: %+v", draft)
	}
	configuration := *draft.SpaceConfiguration
	for index := range configuration.Types {
		if configuration.Types[index].ID == "bug" {
			configuration.Types[index].Name = "只有模板里改名"
		}
	}
	draft, err = repo.SaveTemplateDraft(ctx, owner, seeded.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, SpaceConfiguration: &configuration,
	})
	must(t, err)
	_, err = repo.PublishTemplateDraft(ctx, owner, seeded.ID, draft.DraftRevision)
	must(t, err)
	legacy, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{Name: "沿用同空间发布版本", SpaceID: spaceID, SpaceReleaseRevision: release.Revision})
	must(t, err)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "仍按空间引用创建", SpaceID: spaceID, TemplateID: legacy.ID, TemplateRevision: legacy.Revision,
	})
	must(t, err)
	workspace, err := repo.Workspace(ctx, owner, project.ID)
	must(t, err)
	if workspace.DefinitionSource != nil || workspace.SpaceRelease == nil || workspace.SpaceRelease.Revision != release.Revision ||
		!slices.ContainsFunc(workspace.Types, func(kind store.Type) bool { return kind.ID == "bug" && kind.Name == "正式空间类型" }) {
		t.Fatalf("editing a seeded template changed the shared release or legacy path: %+v", workspace)
	}
}
