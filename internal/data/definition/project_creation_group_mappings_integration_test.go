package definition_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectCreationGroupMappingConfirmationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	foreign := permissionGroupFixture(t, repo, owner)
	makeGroup := func(actor testworld.Actor, name string) identityfixture.TenantPermissionGroup {
		t.Helper()
		group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(actor), actor.RequestID, identityfixture.CreateTenantPermissionGroupInput{Name: name})
		must(t, err)
		return group
	}
	source := makeGroup(owner, "模板字段组")
	moduleGroup := makeGroup(owner, "模板导航组")
	target := makeGroup(owner, "本项目复核组")
	otherTenant := makeGroup(foreign, "不应出现在预检里的组名")
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "建项映射预检")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, member.MemberID, "member")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		Name: "带权限组定义的模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Types[0].FieldBindings[1].ReadGroupIDs = []string{source.ID}
	modules := []configmodel.Module{{ID: "bugs", TypeID: "bug", Name: "缺陷入口", VisibleGroupIDs: []string{moduleGroup.ID}}}
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definition, Modules: &modules,
	})
	must(t, err)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	input := configmodel.CreateProjectInput{Name: "按权限组映射建项", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, source.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: source.Name, Revision: source.Revision, Active: false,
	})
	must(t, err)
	preview, err := previewProjectInOwnSpace(repo, ctx, owner, input)
	must(t, err)
	if !preview.CanCreate || len(preview.Dependencies.PermissionGroupBindings) != 2 || len(preview.Issues) != 1 ||
		preview.Issues[0].Code != "project_creation_permission_group_inactive" {
		t.Fatalf("implicit identity should expose an inactive source as an advisory: %+v", preview)
	}

	invalid := input
	invalid.GroupMappings = map[string]string{source.ID: otherTenant.ID}
	preview, err = previewProjectInOwnSpace(repo, ctx, owner, invalid)
	must(t, err)
	if preview.CanCreate || preview.PreviewHash != "" || len(preview.Issues) != 1 ||
		preview.Issues[0].Code != "project_creation_group_mapping_target_unavailable" ||
		!slices.ContainsFunc(preview.Dependencies.PermissionGroupBindings, func(binding configmodel.ProjectCreationGroupBinding) bool {
			return binding.SourceGroupID == source.ID && binding.SourceAvailable && !binding.SourceActive &&
				binding.TargetGroupID == otherTenant.ID && !binding.TargetActive && !binding.TargetAvailable && binding.TargetName == ""
		}) {
		t.Fatalf("mapping leaked a foreign group or allowed it as a target: %+v", preview)
	}
	invalid.GroupMappings = map[string]string{source.ID: source.ID}
	preview, err = previewProjectInOwnSpace(repo, ctx, owner, invalid)
	must(t, err)
	if preview.CanCreate || preview.PreviewHash != "" || len(preview.Issues) != 1 || preview.Issues[0].Code != "project_creation_group_mapping_target_unavailable" {
		t.Fatalf("explicit mapping to an inactive group should block: %+v", preview)
	}
	invalid.GroupMappings = map[string]string{"unknown": "unknown"}
	_, err = previewProjectInOwnSpace(repo, ctx, owner, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_creation_group_mapping")
	invalid = configmodel.CreateProjectInput{Name: "空白项目", GroupMappings: map[string]string{source.ID: target.ID}}
	_, err = previewProjectInOwnSpace(repo, ctx, owner, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_creation_group_mapping")
	invalid = input
	invalid.TemplateParts = &[]string{"sharedViews"}
	invalid.GroupMappings = map[string]string{moduleGroup.ID: target.ID}
	_, err = previewProjectInOwnSpace(repo, ctx, owner, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_creation_group_mapping")

	input.GroupMappings = map[string]string{source.ID: target.ID, moduleGroup.ID: target.ID}
	// A destination group mapping cannot authorize copying a hidden source definition or module.
	_, err = repo.Definition.PreviewProjectCreation(ctx, definitionActorForTest(member), input)
	requireDomainError(t, err, http.StatusForbidden, "project_template_full_use_forbidden")
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(member), input)
	requireDomainError(t, err, http.StatusForbidden, "project_template_full_use_forbidden")
	_, err = createDefinitionProject(ctx, repo, owner, input)
	requireDomainError(t, err, http.StatusBadRequest, "project_creation_group_mapping_preview_required")
	preview, err = previewProjectInOwnSpace(repo, ctx, owner, input)
	must(t, err)
	if !preview.CanCreate || len(preview.PreviewHash) != 64 || len(preview.Issues) != 0 ||
		len(preview.Dependencies.PermissionGroups) != 1 || preview.Dependencies.PermissionGroups[0].ID != target.ID ||
		len(preview.Dependencies.PermissionGroupBindings) != 2 {
		t.Fatalf("many-to-one mapping did not resolve a unique target without losing source bindings: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	input.IdempotencyKey = "mapping-confirmed-project"
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, target.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: target.Name, Revision: target.Revision, Active: true, MemberIDs: []string{member.MemberID},
	})
	must(t, err)
	_, err = createDefinitionProject(ctx, repo, owner, input)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	var projectCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE tenant_id=$1 AND space_id=$2`, owner.TenantID, space.ID).
		Scan(&projectCount))
	if projectCount != 0 {
		t.Fatalf("rejected create or preview wrote %d projects", projectCount)
	}

	request := input
	request.PreviewHash = ""
	matched, err := previewProjectInOwnSpace(repo, ctx, owner, request)
	must(t, err)
	if !matched.CanCreate || matched.PreviewHash == input.PreviewHash {
		t.Fatalf("target revision did not invalidate confirmation: %+v", matched)
	}
	input.PreviewHash = matched.PreviewHash
	project, err := createDefinitionProject(ctx, repo, owner, input)
	must(t, err)
	var auditMappingCount int
	var auditHasMappingIDs bool
	must(t, db.QueryRowContext(ctx, `SELECT (payload#>>'{data,permissionGroupMappingCount}')::int,
		(payload->'data') ? 'groupMappings' FROM event_outbox
		WHERE tenant_id=$1 AND project_id=$2 AND event_type='project.created'`, owner.TenantID, project.ID).
		Scan(&auditMappingCount, &auditHasMappingIDs))
	if auditMappingCount != 2 || auditHasMappingIDs {
		t.Fatalf("creation event should expose only the mapping count: count=%d ids=%t", auditMappingCount, auditHasMappingIDs)
	}
	replayed, err := createDefinitionProject(ctx, repo, owner, request)
	must(t, err)
	if replayed.ID != project.ID {
		t.Fatal("successful mapped request did not replay after its original confirmation")
	}
	request.GroupMappings = map[string]string{source.ID: target.ID}
	_, err = createDefinitionProject(ctx, repo, owner, request)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	config, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if !slices.Equal(config.Modules[0].VisibleGroupIDs, []string{target.ID}) ||
		!slices.ContainsFunc(config.Types, func(kind configmodel.Type) bool {
			return kind.ID == "bug" && slices.ContainsFunc(kind.Fields, func(field configmodel.Field) bool {
				return field.ID == "evidence" && slices.Equal(field.ReadGroupIDs, []string{target.ID})
			})
		}) {
		t.Fatalf("a confirmed plan did not persist the effective group IDs: %+v", config)
	}
	unchanged, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), template.ID, release.Revision)
	must(t, err)
	if !slices.Equal(unchanged.Configuration.Modules[0].VisibleGroupIDs, []string{moduleGroup.ID}) ||
		!slices.Equal(unchanged.Definition.Types[0].FieldBindings[1].ReadGroupIDs, []string{source.ID}) {
		t.Fatalf("project creation changed the published source template: %+v", unchanged)
	}
}
