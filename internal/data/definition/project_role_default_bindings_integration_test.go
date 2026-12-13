package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestProjectRoleDefaultBindingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "角色映射空间")
	must(t, err)
	definition := projectfixture.RecordFlowDefinition()
	definition.Types[0].RoleDefaultRules = []configmodel.RoleDefaultRule{
		{ID: "default-developers", RoleID: "developer", BindingKey: "developers", WorkflowID: "ordinary",
			Conditions: []configmodel.ProjectFormCondition{{FieldID: "switch", Equals: json.RawMessage("true")}}},
		{ID: "default-qa", RoleID: "qa", BindingKey: "qa"},
	}
	first := publishDefinitionTemplate(t, repo, owner, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "角色映射项目", SpaceID: space.ID, TemplateID: first.ID, TemplateRevision: first.Revision})
	must(t, err)
	other, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "独立角色映射项目", SpaceID: space.ID, TemplateID: first.ID, TemplateRevision: first.Revision})
	must(t, err)

	read := func(projectID string) workitemfixture.ProjectRoleDefaultBindings {
		t.Helper()
		result, err := repo.WorkItems.ProjectRoleDefaultBindings(ctx, workItemActor(owner), projectID)
		must(t, err)
		return result
	}
	replace := func(revision int64, mappings ...workitemfixture.ProjectRoleDefaultBinding) (workitemfixture.ProjectRoleDefaultBindings, error) {
		t.Helper()
		return repo.WorkItems.ReplaceProjectRoleDefaultBindings(ctx, workItemActor(owner), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
			ExpectedRevision: revision, Bindings: append([]workitemfixture.ProjectRoleDefaultBinding{}, mappings...),
		})
	}
	qa := workitemfixture.ProjectRoleDefaultBinding{Key: "qa", MemberIDs: []string{editor.MemberID}}
	team := workitemfixture.ProjectRoleDefaultBinding{Key: "developers", MemberIDs: []string{owner.MemberID, editor.MemberID}}
	initial := read(project.ID)
	if initial.Revision != 0 || !slices.Equal(initial.Keys, []string{"developers", "qa"}) ||
		len(initial.Bindings) != 0 || len(initial.Candidates) != 1 || initial.Candidates[0].ID != owner.MemberID {
		t.Fatalf("initial mappings did not reflect this project's adopted release and roster: %+v", initial)
	}
	_, err = replace(0, qa)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_bindings")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.WorkItems.ProjectRoleDefaultBindings(ctx, workItemActor(editor), project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.WorkItems.ReplaceProjectRoleDefaultBindings(ctx, workItemActor(editor), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{Bindings: []workitemfixture.ProjectRoleDefaultBinding{qa}})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = replace(0, workitemfixture.ProjectRoleDefaultBinding{Key: "qa", MemberIDs: team.MemberIDs})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_bindings")
	_, err = replace(0, workitemfixture.ProjectRoleDefaultBinding{Key: "outside-release", MemberIDs: qa.MemberIDs})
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

	definition.Types[0].RoleDefaultRules[0].RoleID = "qa"
	definition.Types[0].RoleDefaultRules = definition.Types[0].RoleDefaultRules[:1]
	current, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	staged, err := stageDefinitionFixture(ctx, repo, owner, project.ID, current.Revision, definition)
	must(t, err)
	preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: staged.Revision, BaseProjectRevision: staged.BaseProjectRevision,
	})
	must(t, err)
	if !slices.ContainsFunc(preview.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool {
		return issue.Code == "role_default_bindings_incompatible"
	}) {
		t.Fatalf("preview did not report a cardinality conflict: %+v", preview)
	}
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: staged.Revision, BaseProjectRevision: staged.BaseProjectRevision,
	})
	requireDomainError(t, err, http.StatusConflict, "role_default_bindings_incompatible")

	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(owner), owner.RequestID, editor.MemberID, false)
	must(t, err)
	cleared := read(project.ID)
	if cleared.Revision != 2 || len(cleared.Candidates) != 1 || len(cleared.Bindings) != 1 ||
		!slices.Equal(cleared.Bindings[0].MemberIDs, []string{owner.MemberID}) {
		t.Fatalf("deactivated member was not removed from every mapping: %+v", cleared)
	}
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(owner), owner.RequestID, editor.MemberID, true)
	must(t, err)
	reinstated := read(project.ID)
	if reinstated.Revision != cleared.Revision || len(reinstated.Candidates) != 2 || len(reinstated.Bindings) != 1 {
		t.Fatalf("reactivation revived previous role mappings: %+v", reinstated)
	}
	_, err = replace(2, qa, cleared.Bindings[0])
	must(t, err)
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: staged.Revision, BaseProjectRevision: staged.BaseProjectRevision,
	})
	must(t, err)
	pruned := read(project.ID)
	if pruned.Revision != 4 || !slices.Equal(pruned.Keys, []string{"developers"}) || len(pruned.Bindings) != 1 {
		t.Fatalf("adoption did not prune deleted keys: %+v", pruned)
	}
	active := workitemfixture.ProjectRoleDefaultBinding{Key: "developers", MemberIDs: []string{editor.MemberID}}
	_, err = replace(pruned.Revision, active)
	must(t, err)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID))
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	removed := read(project.ID)
	if removed.Revision != 6 || len(removed.Bindings) != 0 || len(removed.Candidates) != 2 {
		t.Fatalf("removed membership remained mapped after rejoining: %+v", removed)
	}
}

func TestProjectRoleDefaultRulePublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "校验角色默认人员规则")
	must(t, err)
	definition := projectfixture.RecordFlowDefinition()
	kind := &definition.Types[0]
	kind.RoleDefaultRules = []configmodel.RoleDefaultRule{{ID: "invalid-role", RoleID: "unbound-role", BindingKey: "qa"}}
	draft, err := saveNamedTemplateFixture(ctx, repo, owner, configmodel.CreateTemplateInput{SpaceID: space.ID, Name: "角色默认规则校验模板"}, definition)
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), draft.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_rule")

	kind = &definition.Types[0]
	kind.RoleDefaultRules[0].RoleID = "qa"
	kind.RoleDefaultRules[0].Conditions = []configmodel.ProjectFormCondition{{FieldID: "severity", Equals: json.RawMessage(`"missing-option"`)}}
	draft, err = saveTemplateFixture(ctx, repo, definitionActorForTest(owner), draft.ID, definition)
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), draft.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_condition")

	kind = &definition.Types[0]
	kind.RoleDefaultRules[0].Conditions[0].Equals = json.RawMessage(`"high"`)
	kind.FieldBindings[0].ReadRoleIDs = []string{"qa"}
	draft, err = saveTemplateFixture(ctx, repo, definitionActorForTest(owner), draft.ID, definition)
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), draft.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_default_condition")
}
