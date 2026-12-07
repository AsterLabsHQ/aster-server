package store_test

import (
	"database/sql"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseProjectCreationPreview(t *testing.T, db *sql.DB, repo *store.Store, owner, editor, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "建项预检空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "member")
	must(t, err)
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{Name: "建项预检审核组"})
	must(t, err)
	identity, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{
		Name: "建项预检模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definitions := sampleProjectDefinition()
	definitions.Types[0].ReadGroupIDs = []string{group.ID}
	modules := []store.Module{{ID: "preview-bugs", TypeID: "bug", Name: "缺陷入口", VisibleGroupIDs: []string{group.ID}}}
	shared := []store.ProjectTemplateSharedView{{SourceID: "preview-view", ViewInput: store.ViewInput{
		Name: "缺陷视图", TypeID: "bug", Mode: "list", Visibility: "shared",
	}}}
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), identity.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: identity.Name, Definition: &definitions, Modules: &modules, SharedViews: &shared,
	})
	must(t, err)
	first, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), identity.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	parts := []string{"modules"}
	input := store.CreateProjectInput{Name: "预检后创建", SpaceID: space.ID, TemplateID: identity.ID, TemplateParts: &parts}
	_, err = definitionServiceForTest(repo).PreviewProjectCreation(ctx, definitionActorForTest(editor), input)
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
	draft, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), identity.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: identity.Name, Definition: &definitions,
	})
	must(t, err)
	second, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), identity.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	latest := input
	latest.PreviewHash = preview.PreviewHash
	_, err = createProjectInOwnSpace(repo, ctx, owner, latest)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	readEffects()
	if created != 0 || events != 0 {
		t.Fatalf("stale confirmation created durable state: projects=%d events=%d", created, events)
	}
	exact := latest
	exact.TemplateRevision = preview.TemplateRevision
	exact.IdempotencyKey = "project-preview-v1"
	project, err := createProjectInOwnSpace(repo, ctx, owner, exact)
	must(t, err)
	if project.TemplateRevision != first.Revision {
		t.Fatalf("creation did not adopt the version selected in preview: %+v", project)
	}
	exact.PreviewHash = strings.Repeat("a", 64)
	replay, err := createProjectInOwnSpace(repo, ctx, owner, exact)
	must(t, err)
	if replay.ID != project.ID {
		t.Fatalf("preview digest changed successful idempotent replay: %+v", replay)
	}

	input.TemplateRevision = second.Revision
	active, err := previewProjectInOwnSpace(repo, ctx, owner, input)
	must(t, err)
	group, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	input.PreviewHash = active.PreviewHash
	_, err = createProjectInOwnSpace(repo, ctx, owner, input)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	input.PreviewHash = ""
	active, err = previewProjectInOwnSpace(repo, ctx, owner, input)
	must(t, err)
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: group.MemberIDs,
	})
	must(t, err)
	input.PreviewHash = active.PreviewHash
	_, err = createProjectInOwnSpace(repo, ctx, owner, input)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	input.PreviewHash = ""
	inactive, err := previewProjectInOwnSpace(repo, ctx, owner, input)
	must(t, err)
	if !inactive.CanCreate || len(inactive.Dependencies.PermissionGroups) != 1 || inactive.Dependencies.PermissionGroups[0].Active ||
		len(inactive.Issues) != 1 || inactive.Issues[0].Code != "project_creation_permission_group_inactive" {
		t.Fatalf("preview did not report inactive permission-group semantics: %+v", inactive)
	}
	input.PreviewHash = inactive.PreviewHash
	project, err = createProjectInOwnSpace(repo, ctx, owner, input)
	must(t, err)
	if project.TemplateRevision != second.Revision {
		t.Fatalf("active preview did not commit the intended version: %+v", project)
	}
	readEffects()
	if created != 2 || events != 2 {
		t.Fatalf("unexpected project or creation event count: projects=%d events=%d", created, events)
	}
}
