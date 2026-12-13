package definition_test

import (
	"database/sql"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseProjectCreationPreview(t *testing.T, db *sql.DB, repo *projectfixture.World, owner, editor, foreign testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "建项预检空间")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "member")
	must(t, err)
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, identityfixture.CreateTenantPermissionGroupInput{Name: "建项预检审核组"})
	must(t, err)
	identity, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		Name: "建项预检模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definitions := projectfixture.SampleDefinition()
	definitions.Types[0].ReadGroupIDs = []string{group.ID}
	modules := []configmodel.Module{{ID: "preview-bugs", TypeID: "bug", Name: "缺陷入口", VisibleGroupIDs: []string{group.ID}}}
	shared := []configmodel.ProjectTemplateSharedView{{SourceID: "preview-view", ViewInput: configmodel.ViewInput{
		Name: "缺陷视图", TypeID: "bug", Mode: "list", Visibility: "shared",
	}}}
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), identity.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: identity.Name, Definition: &definitions, Modules: &modules, SharedViews: &shared,
	})
	must(t, err)
	first, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), identity.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	parts := []string{"modules"}
	input := configmodel.CreateProjectInput{Name: "预检后创建", SpaceID: space.ID, TemplateID: identity.ID, TemplateParts: &parts}
	_, err = repo.Definition.PreviewProjectCreation(ctx, definitionActorForTest(editor), input)
	requireDomainError(t, err, http.StatusForbidden, "project_template_full_use_forbidden")
	_, err = previewProjectInOwnSpace(repo, ctx, foreign, input)
	requireStatus(t, err, http.StatusNotFound)
	preview, err := previewProjectInOwnSpace(repo, ctx, owner, input)
	must(t, err)
	if !preview.CanCreate || len(preview.PreviewHash) != 64 || preview.TemplateRevision != first.Revision || preview.Summary.Modules != 1 || preview.Summary.SharedViews != 0 ||
		preview.Summary.WorkItemTypes != len(definitions.Types) || preview.Summary.Fields != len(definitions.Fields) ||
		preview.TemplateParts == nil || !slices.Equal(*preview.TemplateParts, parts) ||
		len(preview.Dependencies.Roles) != len(definitions.Roles) || len(preview.Dependencies.PermissionGroups) != 1 ||
		preview.Dependencies.PermissionGroups[0].ID != group.ID || !preview.Dependencies.PermissionGroups[0].Active || len(preview.Issues) != 0 {
		t.Fatalf("creation preview lost the resolved scope, dependencies or selected components: %+v", preview)
	}
	var created, events int
	readEffects := func() {
		t.Helper()
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM projects WHERE tenant_id=$1 AND space_id=$2),
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND event_type='project.created' AND payload#>>'{data,spaceId}'=$2)`,
			owner.TenantID, space.ID).Scan(&created, &events))
	}
	readEffects()
	if created != 0 || events != 0 {
		t.Fatalf("preview created durable state: projects=%d events=%d", created, events)
	}

	definitions.Fields[0].Name = "新版配置字段"
	draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), identity.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: identity.Name, Definition: &definitions,
	})
	must(t, err)
	second, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), identity.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	latest := input
	latest.PreviewHash = preview.PreviewHash
	_, err = createDefinitionProject(ctx, repo, owner, latest)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	readEffects()
	if created != 0 || events != 0 {
		t.Fatalf("stale confirmation created durable state: projects=%d events=%d", created, events)
	}
	exact := latest
	exact.TemplateRevision = preview.TemplateRevision
	exact.IdempotencyKey = "project-preview-v1"
	project, err := createDefinitionProject(ctx, repo, owner, exact)
	must(t, err)
	if project.TemplateRevision != first.Revision {
		t.Fatalf("creation did not adopt the version selected in preview: %+v", project)
	}
	exact.PreviewHash = strings.Repeat("a", 64)
	replay, err := createDefinitionProject(ctx, repo, owner, exact)
	must(t, err)
	if replay.ID != project.ID {
		t.Fatalf("preview digest changed successful idempotent replay: %+v", replay)
	}

	input.TemplateRevision = second.Revision
	active, err := previewProjectInOwnSpace(repo, ctx, owner, input)
	must(t, err)
	group, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	input.PreviewHash = active.PreviewHash
	_, err = createDefinitionProject(ctx, repo, owner, input)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	input.PreviewHash = ""
	active, err = previewProjectInOwnSpace(repo, ctx, owner, input)
	must(t, err)
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: group.MemberIDs,
	})
	must(t, err)
	input.PreviewHash = active.PreviewHash
	_, err = createDefinitionProject(ctx, repo, owner, input)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	input.PreviewHash = ""
	inactive, err := previewProjectInOwnSpace(repo, ctx, owner, input)
	must(t, err)
	if !inactive.CanCreate || len(inactive.Dependencies.PermissionGroups) != 1 || inactive.Dependencies.PermissionGroups[0].Active ||
		len(inactive.Issues) != 1 || inactive.Issues[0].Code != "project_creation_permission_group_inactive" {
		t.Fatalf("preview did not report inactive permission-group semantics: %+v", inactive)
	}
	input.PreviewHash = inactive.PreviewHash
	project, err = createDefinitionProject(ctx, repo, owner, input)
	must(t, err)
	if project.TemplateRevision != second.Revision {
		t.Fatalf("active preview did not commit the intended version: %+v", project)
	}
	readEffects()
	if created != 2 || events != 2 {
		t.Fatalf("unexpected project or creation event count: projects=%d events=%d", created, events)
	}
}
