package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectRoleDefaultBindingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := repo.CreateSpace(ctx, owner, "角色映射空间")
	must(t, err)
	definition := recordFlowTestConfiguration()
	definition.Types[0].RoleDefaultRules = []store.RoleDefaultRule{
		{ID: "default-developers", RoleID: "developer", BindingKey: "developers", WorkflowID: "ordinary",
			Conditions: []store.SpaceFormCondition{{FieldID: "switch", Equals: json.RawMessage("true")}}},
		{ID: "default-qa", RoleID: "qa", BindingKey: "qa"},
	}
	draft, err := repo.SaveSpaceDraft(ctx, owner, space.ID, definition)
	must(t, err)
	first, err := repo.PublishSpaceDraft(ctx, owner, space.ID, draft.Revision)
	must(t, err)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "角色映射项目", SpaceID: space.ID, SpaceReleaseRevision: first.Revision})
	must(t, err)
	other, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "独立角色映射项目", SpaceID: space.ID, SpaceReleaseRevision: first.Revision})
	must(t, err)

	read := func(projectID string) store.ProjectRoleDefaultBindings {
		t.Helper()
		result, err := repo.ProjectRoleDefaultBindings(ctx, owner, projectID)
		must(t, err)
		return result
	}
	replace := func(revision int64, mappings ...store.ProjectRoleDefaultBinding) (store.ProjectRoleDefaultBindings, error) {
		t.Helper()
		return repo.ReplaceProjectRoleDefaultBindings(ctx, owner, project.ID, store.ReplaceProjectRoleDefaultBindingsInput{
			ExpectedRevision: revision, Bindings: append([]store.ProjectRoleDefaultBinding{}, mappings...),
		})
	}
	qa := store.ProjectRoleDefaultBinding{Key: "qa", MemberIDs: []string{editor.MemberID}}
	team := store.ProjectRoleDefaultBinding{Key: "developers", MemberIDs: []string{owner.MemberID, editor.MemberID}}
	initial := read(project.ID)
	if initial.Revision != 0 || !slices.Equal(initial.Keys, []string{"developers", "qa"}) ||
		len(initial.Bindings) != 0 || len(initial.Candidates) != 1 || initial.Candidates[0].ID != owner.MemberID {
		t.Fatalf("initial mappings did not reflect this project's adopted release and roster: %+v", initial)
	}
	_, err = replace(0, qa)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_bindings")
	_, err = repo.SetProjectMember(ctx, owner, project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.ProjectRoleDefaultBindings(ctx, editor, project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.ReplaceProjectRoleDefaultBindings(ctx, editor, project.ID, store.ReplaceProjectRoleDefaultBindingsInput{Bindings: []store.ProjectRoleDefaultBinding{qa}})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = replace(0, store.ProjectRoleDefaultBinding{Key: "qa", MemberIDs: team.MemberIDs})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_bindings")
	_, err = replace(0, store.ProjectRoleDefaultBinding{Key: "outside-release", MemberIDs: qa.MemberIDs})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_bindings")

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_role_default_binding_event
		CHECK (event_type <> 'project.role_default_bindings_updated') NOT VALID`)
	must(t, err)
	if _, err := replace(0, qa, team); err == nil {
		t.Fatal("mapping update committed despite its outbox failure")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_role_default_binding_event`)
	must(t, err)
	if result := read(project.ID); result.Revision != 0 || len(result.Bindings) != 0 {
		t.Fatalf("failed mapping command persisted data: %+v", result)
	}
	result, err := replace(0, qa, team)
	must(t, err)
	if result.Revision != 1 || len(result.Bindings) != 2 || len(result.Candidates) != 2 {
		t.Fatalf("project mappings not saved: %+v", result)
	}
	replay, err := replace(1, team, qa)
	must(t, err)
	if replay.Revision != 1 {
		t.Fatalf("equivalent replacement advanced its revision: %+v", replay)
	}
	_, err = replace(0, qa)
	requireDomainError(t, err, http.StatusConflict, "stale_role_defaults_revision")
	if copied := read(other.ID); copied.Revision != 0 || len(copied.Bindings) != 0 || !slices.Equal(copied.Keys, result.Keys) {
		t.Fatalf("shared definition leaked project mappings: %+v", copied)
	}
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2
		AND event_type = 'project.role_default_bindings_updated' AND NOT customer_visible`, owner.TenantID, project.ID).Scan(&count))
	if count != 1 {
		t.Fatalf("expected one internal mapping event, got %d", count)
	}

	draft.Types[0].RoleDefaultRules[0].RoleID = "qa"
	draft.Types[0].RoleDefaultRules = draft.Types[0].RoleDefaultRules[:1]
	draft, err = repo.SaveSpaceDraft(ctx, owner, space.ID, draft)
	must(t, err)
	second, err := repo.PublishSpaceDraft(ctx, owner, space.ID, draft.Revision)
	must(t, err)
	preview, err := repo.PreviewProjectSpaceRelease(ctx, owner, project.ID, second.Revision)
	must(t, err)
	if !slices.ContainsFunc(preview.Issues, func(issue store.ProjectSpaceReleaseIssue) bool {
		return issue.Code == "role_default_bindings_incompatible"
	}) {
		t.Fatalf("preview did not report a cardinality conflict: %+v", preview)
	}
	_, err = repo.AdoptProjectSpaceRelease(ctx, owner, project.ID, preview.ProjectRevision, second.Revision)
	requireDomainError(t, err, http.StatusConflict, "role_default_bindings_incompatible")

	_, err = repo.SetTenantMemberActive(ctx, owner, editor.MemberID, false)
	must(t, err)
	cleared := read(project.ID)
	if cleared.Revision != 2 || len(cleared.Candidates) != 1 || len(cleared.Bindings) != 1 ||
		!slices.Equal(cleared.Bindings[0].MemberIDs, []string{owner.MemberID}) {
		t.Fatalf("deactivated member was not removed from every mapping: %+v", cleared)
	}
	_, err = repo.SetTenantMemberActive(ctx, owner, editor.MemberID, true)
	must(t, err)
	reinstated := read(project.ID)
	if reinstated.Revision != cleared.Revision || len(reinstated.Candidates) != 2 || len(reinstated.Bindings) != 1 {
		t.Fatalf("reactivation revived previous role mappings: %+v", reinstated)
	}
	_, err = replace(2, qa, cleared.Bindings[0])
	must(t, err)
	_, err = repo.AdoptProjectSpaceRelease(ctx, owner, project.ID, preview.ProjectRevision, second.Revision)
	must(t, err)
	pruned := read(project.ID)
	if pruned.Revision != 4 || !slices.Equal(pruned.Keys, []string{"developers"}) || len(pruned.Bindings) != 1 {
		t.Fatalf("adoption did not prune deleted keys: %+v", pruned)
	}
	active := store.ProjectRoleDefaultBinding{Key: "developers", MemberIDs: []string{editor.MemberID}}
	_, err = replace(pruned.Revision, active)
	must(t, err)
	must(t, repo.RemoveProjectMember(ctx, owner, project.ID, editor.MemberID))
	_, err = repo.SetProjectMember(ctx, owner, project.ID, editor.MemberID, "editor")
	must(t, err)
	removed := read(project.ID)
	if removed.Revision != 6 || len(removed.Bindings) != 0 || len(removed.Candidates) != 2 {
		t.Fatalf("removed membership remained mapped after rejoining: %+v", removed)
	}
}

func TestProjectRoleDefaultRulePublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "校验角色默认人员规则")
	must(t, err)
	definition := recordFlowTestConfiguration()
	kind := &definition.Types[0]
	kind.RoleDefaultRules = []store.RoleDefaultRule{{ID: "invalid-role", RoleID: "unbound-role", BindingKey: "qa"}}
	draft, err := repo.SaveSpaceDraft(ctx, owner, space.ID, definition)
	must(t, err)
	_, err = repo.PublishSpaceDraft(ctx, owner, space.ID, draft.Revision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_rule")

	kind = &draft.Types[0]
	kind.RoleDefaultRules[0].RoleID = "qa"
	kind.RoleDefaultRules[0].Conditions = []store.SpaceFormCondition{{FieldID: "severity", Equals: json.RawMessage(`"missing-option"`)}}
	draft, err = repo.SaveSpaceDraft(ctx, owner, space.ID, draft)
	must(t, err)
	_, err = repo.PublishSpaceDraft(ctx, owner, space.ID, draft.Revision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_condition")

	kind = &draft.Types[0]
	kind.RoleDefaultRules[0].Conditions[0].Equals = json.RawMessage(`"high"`)
	kind.FieldBindings[0].ReadRoleIDs = []string{"qa"}
	draft, err = repo.SaveSpaceDraft(ctx, owner, space.ID, draft)
	must(t, err)
	_, err = repo.PublishSpaceDraft(ctx, owner, space.ID, draft.Revision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_condition")
}

func TestProjectTemplateRoleDefaultBindingUpgradeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "默认人员模板")
	must(t, err)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "独立角色默认人员模板", SpaceID: space.ID, IndependentDefinitions: true, DraftOnly: true,
	})
	must(t, err)
	definition := recordFlowTestConfiguration()
	definition.Types[0].RoleDefaultRules = []store.RoleDefaultRule{{ID: "default-qa", RoleID: "qa", BindingKey: "qa"}}
	publish := func(revision int64) store.ProjectTemplateRelease {
		t.Helper()
		draft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: revision, Name: template.Name, SpaceConfiguration: &definition,
		})
		must(t, err)
		release, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
		must(t, err)
		return release
	}
	first := publish(1)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "绑定模板的项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	oldProject, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "保留原模板版本的项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	definition.Types[0].RoleDefaultRules = nil
	second := publish(first.DraftRevision)
	config, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	input := store.ProjectTemplateUpgradeInput{TemplateRevision: second.Revision, ExpectedRevision: config.Revision, Sections: []string{"spaceConfiguration"}}
	preview, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("template upgrade should be compatible: %+v", preview)
	}
	_, err = repo.ReplaceProjectRoleDefaultBindings(ctx, owner, project.ID, store.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []store.ProjectRoleDefaultBinding{{Key: "qa", MemberIDs: []string{owner.MemberID}}},
	})
	must(t, err)
	_, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_template_upgrade_preview")
	preview, err = repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	_, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, preview.PreviewHash)
	must(t, err)
	current, err := repo.ProjectRoleDefaultBindings(ctx, owner, project.ID)
	must(t, err)
	history, err := repo.ProjectRoleDefaultBindings(ctx, owner, oldProject.ID)
	must(t, err)
	if current.Revision != 2 || current.ConfigRevision != config.Revision+1 || len(current.Keys) != 0 || len(current.Bindings) != 0 ||
		history.Revision != 0 || !slices.Equal(history.Keys, []string{"qa"}) || len(history.Bindings) != 0 {
		t.Fatalf("upgrade did not preserve project isolation or remove old binding: %+v / %+v", current, history)
	}
	_, err = repo.ReplaceProjectRoleDefaultBindings(ctx, owner, project.ID, store.ReplaceProjectRoleDefaultBindingsInput{
		ExpectedRevision: current.Revision, ExpectedConfigRevision: &config.Revision, Bindings: []store.ProjectRoleDefaultBinding{},
	})
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
}
