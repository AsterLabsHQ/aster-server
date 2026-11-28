package store_test

import (
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/store"
)

func exerciseTemplateSpaceCopy(t *testing.T, db *sql.DB, repo *store.Store, owner, copier, viewer, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	must(t, repo.GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	createGroup := func(name, memberID string) store.TenantPermissionGroup {
		t.Helper()
		group, err := repo.CreateTenantPermissionGroup(ctx, owner, store.CreateTenantPermissionGroupInput{
			Name: name, MemberIDs: []string{memberID},
		})
		must(t, err)
		return group
	}
	sourceGroup := createGroup("模板复制来源权限组", owner.MemberID)
	targetGroup := createGroup("模板复制目标权限组", copier.MemberID)
	inactiveGroup := createGroup("模板复制停用权限组", viewer.MemberID)
	source, first, sourceBase := publishTemplateForSpaceCopy(t, repo, owner, copier, viewer, sourceGroup.ID, inactiveGroup.ID)
	_, err := repo.UpdateTenantPermissionGroup(ctx, owner, inactiveGroup.ID, store.UpdateTenantPermissionGroupInput{
		Name: inactiveGroup.Name, Revision: inactiveGroup.Revision, Active: false, MemberIDs: inactiveGroup.MemberIDs,
	})
	must(t, err)
	beforeSource, err := repo.TemplateRelease(ctx, owner, first.ID, first.Revision)
	must(t, err)

	parts := []string{"modules", "taskTemplates"}
	input := store.TemplateSpaceCopyInput{
		Name: "  独立缺陷管理空间  ", TemplateParts: &parts,
		GroupMappings: map[string]string{sourceGroup.ID: targetGroup.ID},
	}
	before := templateSpaceCopyRowCounts(t, db, copier)
	_, err = repo.PreviewTemplateSpaceCopy(ctx, viewer, first.ID, first.Revision, input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.CopyTemplateToSpace(ctx, viewer, first.ID, first.Revision, input, "viewer-template-space-copy")
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.PreviewTemplateSpaceCopy(ctx, foreign, first.ID, first.Revision, input)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.CopyTemplateToSpace(ctx, foreign, first.ID, first.Revision, input, "foreign-template-space-copy")
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.PreviewTemplateSpaceCopy(ctx, copier, first.ID, first.Revision+2, input)
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	preview, err := repo.PreviewTemplateSpaceCopy(ctx, copier, first.ID, first.Revision, input)
	must(t, err)
	if preview.SourceSpaceID != source.ID || preview.SourceSpaceReleaseRevision != sourceBase.Revision ||
		preview.SourceTemplateID != first.ID || preview.SourceTemplateRevision != first.Revision ||
		preview.Name != "独立缺陷管理空间" || len(preview.PermissionGroups) != 2 || preview.WorkItemTypes != 3 ||
		preview.Fields != 2 || preview.Roles != 2 || preview.Workflows != 2 || preview.Forms != 1 || preview.Relations != 1 ||
		preview.Modules != 1 || preview.TaskTemplates != 1 || preview.SharedViews != 0 {
		t.Fatalf("preview selected the wrong immutable version, sections or group references: %+v", preview)
	}
	if !slices.ContainsFunc(preview.PermissionGroups, func(group store.TemplateSpaceCopyGroup) bool {
		return group.SourceGroupID == sourceGroup.ID && group.TargetGroupID == targetGroup.ID && group.TargetActive &&
			group.SourceName == sourceGroup.Name && group.TargetName == targetGroup.Name
	}) || !slices.ContainsFunc(preview.PermissionGroups, func(group store.TemplateSpaceCopyGroup) bool {
		return group.SourceGroupID == inactiveGroup.ID && group.TargetGroupID == inactiveGroup.ID && !group.TargetActive
	}) {
		t.Fatalf("preview failed to describe remapped and retained inactive groups: %+v", preview.PermissionGroups)
	}
	if after := templateSpaceCopyRowCounts(t, db, copier); before != after {
		t.Fatalf("preview or denied copy changed persistent state: before=%v after=%v", before, after)
	}

	const key = "stable-published-template-space-copy"
	reordered := []string{"taskTemplates", "modules"}
	equivalent := input
	equivalent.Name, equivalent.TemplateParts = preview.Name, &reordered
	type attempt struct {
		result store.TemplateSpaceCopyResult
		err    error
	}
	start := make(chan struct{})
	attempts := make(chan attempt, 2)
	for _, request := range []store.TemplateSpaceCopyInput{input, equivalent} {
		go func() {
			<-start
			result, err := repo.CopyTemplateToSpace(ctx, copier, first.ID, first.Revision, request, key)
			attempts <- attempt{result: result, err: err}
		}()
	}
	close(start)
	a, b := <-attempts, <-attempts
	must(t, a.err)
	must(t, b.err)
	if a.result != b.result {
		t.Fatalf("equivalent concurrent requests created different results: %+v and %+v", a.result, b.result)
	}
	copied := a.result
	if copied.Space.ID == "" || copied.Space.ID == source.ID || copied.Space.Name != preview.Name || copied.Space.Role != "admin" ||
		copied.Template.ID == "" || copied.Template.ID == first.ID || copied.Template.SpaceID != copied.Space.ID ||
		copied.Template.Revision != 1 || copied.Template.SpaceReleaseRevision != 1 || copied.Template.SampleDataAvailable {
		t.Fatalf("copy did not create an independent published space and template: %+v", copied)
	}
	assertTemplateSpaceCopyLineage(t, db, copier, first, copied, key)
	conflict := input
	conflict.Name = "相同键不同目标名称"
	_, err = repo.CopyTemplateToSpace(ctx, copier, first.ID, first.Revision, conflict, key)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")

	assertTemplateSpaceCopyContents(t, repo, copier, copied, beforeSource, sourceBase, targetGroup.ID, inactiveGroup.ID)
	afterSource, err := repo.TemplateRelease(ctx, owner, first.ID, first.Revision)
	must(t, err)
	if !reflect.DeepEqual(afterSource, beforeSource) {
		t.Fatal("destination remapping or selection changed the historical source template or space release")
	}
	assertTemplateSpaceCopyRollback(t, db, repo, copier, first, input)

	_, err = repo.SetSpaceMember(ctx, owner, source.ID, copier.MemberID, "member")
	must(t, err)
	_, err = repo.CopyTemplateToSpace(ctx, copier, first.ID, first.Revision, input, key)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, copier.MemberID, "admin")
	must(t, err)
	replay, err := repo.CopyTemplateToSpace(ctx, copier, first.ID, first.Revision, input, key)
	must(t, err)
	if replay != copied {
		t.Fatalf("restored source authority could not replay the original result: %+v", replay)
	}
	_, err = repo.SetSpaceMember(ctx, copier, copied.Space.ID, owner.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, copied.Space.ID, copier.MemberID, "member")
	must(t, err)
	_, err = repo.CopyTemplateToSpace(ctx, copier, first.ID, first.Revision, input, key)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")

	t.Run("reuse an independent historical template release", func(t *testing.T) {
		exerciseIndependentTemplateSpaceReuse(t, db, repo, owner, viewer, foreign, source.ID)
	})
}

func exerciseIndependentTemplateSpaceReuse(t *testing.T, db *sql.DB, repo *store.Store, owner, viewer, foreign store.Principal, unrelatedSpaceID string) {
	t.Helper()
	ctx := t.Context()
	source, err := repo.CreateSpace(ctx, owner, "独立模板跨空间复用来源")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, viewer.MemberID, "member")
	must(t, err)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		SpaceID: source.ID, Name: "独立制作模板", DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	definitions := sampleSpaceConfiguration()
	definitions.Types[0].Name = "历史缺陷类型"
	modules := []store.Module{{ID: "bug-nav", TypeID: "bug", Name: "缺陷模块"}}
	draft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, SpaceConfiguration: &definitions, Modules: &modules,
	})
	must(t, err)
	first, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	definitions.Types[0].Name = "当前缺陷类型"
	draft, err = repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, SpaceConfiguration: &definitions,
	})
	must(t, err)
	_, err = repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	copyInput := store.TemplateSpaceCopyInput{Name: "历史独立模板的复制空间"}
	_, err = repo.PreviewTemplateSpaceCopy(ctx, viewer, first.ID, first.Revision, copyInput)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.CopyTemplateToSpace(ctx, foreign, first.ID, first.Revision, copyInput, "independent-copy-other-tenant")
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	preview, err := repo.PreviewTemplateSpaceCopy(ctx, owner, first.ID, first.Revision, copyInput)
	must(t, err)
	if !preview.SourceIndependentDefinitions || preview.SourceSpaceReleaseRevision != 0 || preview.SourceSpaceID != source.ID ||
		preview.SourceTemplateID != first.ID || preview.SourceTemplateRevision != first.Revision || preview.WorkItemTypes != len(definitions.Types) || preview.Modules != 1 {
		t.Fatalf("independent template copy preview lost source or content: %+v", preview)
	}
	const key = "independent-copy-historical-template"
	copied, err := repo.CopyTemplateToSpace(ctx, owner, first.ID, first.Revision, copyInput, key)
	must(t, err)
	replay, err := repo.CopyTemplateToSpace(ctx, owner, first.ID, first.Revision, copyInput, key)
	must(t, err)
	if replay != copied || copied.Template.IndependentDefinitions || copied.Template.SpaceReleaseRevision != 1 {
		t.Fatalf("independent copy retry or target release is inconsistent: copy=%+v retry=%+v", copied, replay)
	}
	copiedRelease, err := repo.TemplateRelease(ctx, owner, copied.Template.ID, copied.Template.Revision)
	must(t, err)
	if copiedRelease.SpaceConfiguration == nil || copiedRelease.SpaceConfiguration.Types[0].Name != "历史缺陷类型" || len(copiedRelease.Configuration.Modules) != 1 {
		t.Fatalf("copied release did not materialize the selected historical definitions: %+v", copiedRelease)
	}
	var lineage bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM space_template_copies copy JOIN space_config_audit_events audit
		  ON (copy.tenant_id, copy.target_space_id) = (audit.tenant_id, audit.space_id)
		WHERE copy.tenant_id=$1 AND copy.target_space_id=$2 AND copy.source_space_id=$3
		  AND copy.source_template_id=$4 AND copy.source_template_revision=$5
		  AND copy.source_owns_definition AND copy.source_space_release_revision IS NULL
		  AND audit.event_type='space.project_template_copied' AND audit.details @> '{"sourceIndependentDefinitions":true}'
		  AND NOT (audit.details ? 'sourceSpaceReleaseRevision'))`, owner.TenantID, copied.Space.ID, source.ID, first.ID, first.Revision).Scan(&lineage))
	if !lineage {
		t.Fatal("missing independent source lineage or audit details")
	}
	_, err = db.ExecContext(ctx, `UPDATE space_template_copies SET source_space_id=$3 WHERE tenant_id=$1 AND target_space_id=$2`,
		owner.TenantID, copied.Space.ID, unrelatedSpaceID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "space_template_copy_source_definition_fk" {
		t.Fatalf("copy lineage accepted a template from the wrong space: %v", err)
	}
	target, err := repo.CreateSpace(ctx, owner, "独立模板按类型导入目标")
	must(t, err)
	importInput := store.SpaceTemplateImportInput{
		SourceTemplateID: first.ID, SourceTemplateRevision: first.Revision, ExpectedDraftRevision: 1,
		Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "bug"}},
	}
	importPreview, err := repo.PreviewSpaceTemplateImport(ctx, owner, target.ID, importInput)
	must(t, err)
	if !importPreview.CanImport || !importPreview.SourceIndependentDefinitions || importPreview.SourceSpaceReleaseRevision != 0 || importPreview.PreviewHash == "" {
		t.Fatalf("independent template import preview is incomplete: %+v", importPreview)
	}
	imported, err := repo.ImportSpaceTemplate(ctx, owner, target.ID, importInput, importPreview.PreviewHash)
	must(t, err)
	if len(imported.Types) != 1 || imported.Types[0].Name != "历史缺陷类型" {
		t.Fatalf("selected import did not use the pinned template version: %+v", imported)
	}
	for _, id := range []string{source.ID, target.ID} {
		releases, err := repo.SpaceReleases(ctx, owner, id)
		must(t, err)
		if len(releases) != 0 {
			t.Fatalf("reuse published a shared release outside the newly copied space: %+v", releases)
		}
	}
}

func publishTemplateForSpaceCopy(t *testing.T, repo *store.Store, owner, copier, viewer store.Principal, groupID, inactiveID string) (store.Space, store.ProjectTemplateRelease, store.SpaceRelease) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, owner, "模板复制来源空间")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, copier.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, viewer.MemberID, "member")
	must(t, err)
	definitions := sampleSpaceConfiguration()
	definitions.Revision = 1
	definitions.Types = append(definitions.Types, store.SpaceType{ID: "repair-task", Key: "repair-task", Name: "修复工序", IsTask: true})
	bug := &definitions.Types[0]
	bug.ReadGroupIDs = []string{groupID, inactiveID}
	bug.FieldBindings[1].ReadGroupIDs = []string{groupID}
	bug.FieldBindings[1].WriteGroupIDs = []string{groupID}
	rule := func() *store.WorkItemActionRule { return &store.WorkItemActionRule{GroupIDs: []string{groupID}} }
	bug.ActionPolicy = &store.WorkItemActionPolicy{Create: rule(), Update: rule(), Transition: rule(), Archive: rule(), Restore: rule()}
	base := publishAccessPolicyRelease(t, repo, owner, space.ID, definitions)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "缺陷管理模板", Description: "定义工作项和工序", SpaceID: space.ID, SpaceReleaseRevision: base.Revision, DraftOnly: true,
	})
	must(t, err)
	modules := []store.Module{{ID: "bugs", TypeID: "bug", Name: "缺陷列表", DefaultViewID: "portable-view", VisibleGroupIDs: []string{groupID}}}
	views := []store.ProjectTemplateSharedView{{SourceID: "portable-view", ViewInput: store.ViewInput{
		Name: "待修复缺陷", TypeID: "bug", Mode: "list", Visibility: "shared", StatusID: "open",
	}}}
	tasks := []store.TaskTemplate{{ID: "repair-pack", Name: "修复工序包", ParentTypeID: "bug", DefaultOnCreate: true,
		Items: []store.TaskTemplateItem{{ID: "fix", TypeID: "repair-task", Title: "修复"}},
	}}
	draft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Description: template.Description, Modules: &modules, SharedViews: &views, TaskTemplates: &tasks,
	})
	must(t, err)
	first, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "模板复制来源数据", SpaceID: space.ID, TemplateID: first.ID, TemplateRevision: first.Revision})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, project.ID, viewer.MemberID, "editor")
	must(t, err)
	_, err = repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "仅在来源项目存在的实际工作项"}, "")
	must(t, err)

	definitions, err = repo.SpaceDraft(ctx, owner, space.ID)
	must(t, err)
	definitions.Types[0].Name = "第二版缺陷名称"
	nextBase := publishAccessPolicyRelease(t, repo, owner, space.ID, definitions)
	draft, err = repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: "第二版缺陷管理模板", SpaceReleaseRevision: &nextBase.Revision,
	})
	must(t, err)
	_, err = repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	return space, first, base
}

func assertTemplateSpaceCopyContents(t *testing.T, repo *store.Store, actor store.Principal, copied store.TemplateSpaceCopyResult, source store.ProjectTemplateRelease, sourceBase store.SpaceRelease, mappedID, inactiveID string) {
	t.Helper()
	ctx := t.Context()
	spaceMembers, err := repo.SpaceMembers(ctx, actor, copied.Space.ID)
	must(t, err)
	if len(spaceMembers) != 1 || spaceMembers[0].ID != actor.MemberID || spaceMembers[0].Role != "admin" {
		t.Fatalf("copy recreated source space memberships: %+v", spaceMembers)
	}
	spaceReleases, err := repo.SpaceReleases(ctx, actor, copied.Space.ID)
	must(t, err)
	if len(spaceReleases) != 1 || spaceReleases[0].Revision != 1 {
		t.Fatalf("target published multiple releases or inherited source history: %+v", spaceReleases)
	}
	base, err := repo.SpaceRelease(ctx, actor, copied.Space.ID, copied.Template.SpaceReleaseRevision)
	must(t, err)
	if !reflect.DeepEqual(base.Configuration.Fields, sourceBase.Configuration.Fields) ||
		!reflect.DeepEqual(base.Configuration.Roles, sourceBase.Configuration.Roles) ||
		!reflect.DeepEqual(base.Configuration.Relations, sourceBase.Configuration.Relations) ||
		!reflect.DeepEqual(base.Configuration.Workflows, sourceBase.Configuration.Workflows) ||
		!reflect.DeepEqual(base.Configuration.Forms, sourceBase.Configuration.Forms) {
		t.Fatal("copy changed the pinned field, role, relation, workflow or form definitions")
	}
	bug := base.Configuration.Types[0]
	binding, policy := bug.FieldBindings[1], bug.ActionPolicy
	if bug.Name != "缺陷" || len(bug.ReadGroupIDs) != 2 || !slices.Contains(bug.ReadGroupIDs, mappedID) || !slices.Contains(bug.ReadGroupIDs, inactiveID) ||
		!slices.Equal(binding.ReadGroupIDs, []string{mappedID}) || !slices.Equal(binding.WriteGroupIDs, []string{mappedID}) || policy == nil {
		t.Fatalf("copied version or remapped read/write references are incorrect: %+v", bug)
	}
	for _, rule := range []*store.WorkItemActionRule{policy.Create, policy.Update, policy.Transition, policy.Archive, policy.Restore} {
		if rule == nil || !slices.Equal(rule.GroupIDs, []string{mappedID}) {
			t.Fatalf("work-item action did not remap its group selector: %+v", rule)
		}
	}
	version, err := repo.TemplateRelease(ctx, actor, copied.Template.ID, copied.Template.Revision)
	must(t, err)
	if version.Name != source.Name || version.Description != source.Description || len(version.Configuration.Modules) != 1 ||
		version.Configuration.Modules[0].ID != "bugs" || version.Configuration.Modules[0].DefaultViewID != "" ||
		!slices.Equal(version.Configuration.Modules[0].VisibleGroupIDs, []string{mappedID}) ||
		!reflect.DeepEqual(version.Configuration.TaskTemplates, source.Configuration.TaskTemplates) || len(version.SharedViews) != 0 {
		t.Fatalf("copied template version has wrong snapshot or a dangling default view: %+v", version)
	}
	project, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{
		Name: "从复制版本实例化", SpaceID: copied.Space.ID, TemplateID: version.ID, TemplateRevision: version.Revision,
	})
	must(t, err)
	workspace, err := repo.Workspace(ctx, actor, project.ID)
	must(t, err)
	config, err := repo.Config(ctx, actor, project.ID)
	must(t, err)
	views, err := repo.Views(ctx, actor, project.ID)
	must(t, err)
	if project.SpaceID != copied.Space.ID || project.TemplateID != version.ID || project.TemplateRevision != 1 || workspace.SpaceRelease == nil ||
		workspace.SpaceRelease.Revision != 1 || len(workspace.Records) != 0 || len(workspace.Links) != 0 || len(workspace.Members) != 1 ||
		workspace.Members[0].ID != actor.MemberID || len(views) != 0 || len(workspace.Modules) != 1 || workspace.Modules[0].DefaultViewID != "" {
		t.Fatalf("instantiated project lost configuration or copied source business data: project=%+v workspace=%+v views=%+v", project, workspace, views)
	}
	compiled := config.Types[0]
	if !slices.Equal(compiled.ReadGroupIDs, bug.ReadGroupIDs) || !reflect.DeepEqual(compiled.ActionPolicy, policy) ||
		!slices.Equal(compiled.Fields[1].ReadGroupIDs, binding.ReadGroupIDs) || !slices.Equal(compiled.Fields[1].WriteGroupIDs, binding.WriteGroupIDs) ||
		!slices.Equal(config.Modules[0].VisibleGroupIDs, version.Configuration.Modules[0].VisibleGroupIDs) {
		t.Fatalf("target project compiled stale data access groups: %+v", config)
	}
	parent, err := repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "复制空间中的新工作项"}, "")
	must(t, err)
	requireCreatedTaskPack(t, parent, "repair-pack", 1)
}

func assertTemplateSpaceCopyLineage(t *testing.T, db *sql.DB, actor store.Principal, source store.ProjectTemplateRelease, copied store.TemplateSpaceCopyResult, key string) {
	t.Helper()
	ctx := t.Context()
	var spaces, projects, copies, events, publishedConfig, publishedTemplate, linkedCopy int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM spaces WHERE tenant_id=$1 AND name=$2),
		(SELECT count(*) FROM projects WHERE tenant_id=$1 AND space_id=$3),
		(SELECT count(*) FROM space_template_copies WHERE tenant_id=$1 AND target_space_id=$3 AND target_space_release_revision=1
		 AND target_template_id=$4 AND target_template_revision=1 AND source_space_id=$5 AND source_space_release_revision=$6
		 AND source_template_id=$7 AND source_template_revision=$8 AND actor_member_id=$9 AND idempotency_key=$10),
		(SELECT count(*) FROM space_config_outbox WHERE tenant_id=$1 AND space_id=$3),
		(SELECT count(*) FROM space_config_outbox WHERE tenant_id=$1 AND space_id=$3 AND event_type='space.config_published'),
		(SELECT count(*) FROM space_config_outbox WHERE tenant_id=$1 AND space_id=$3 AND event_type='space.project_template_published'),
		(SELECT count(*) FROM space_config_outbox o JOIN space_config_audit_events a ON (a.tenant_id,a.space_id,a.id)=(o.tenant_id,o.space_id,o.event_id)
		 WHERE o.tenant_id=$1 AND o.space_id=$3 AND o.event_type='space.project_template_copied' AND a.event_type=o.event_type
		 AND a.details=o.payload->'data' AND o.payload #>> '{resource,type}'='project_template' AND o.payload #>> '{resource,id}'=$4
		 AND a.details->>'spaceId'=$3 AND a.details->>'templateId'=$4 AND a.details->>'sourceSpaceId'=$5
		 AND (a.details->>'sourceSpaceReleaseRevision')::bigint=$6 AND a.details->>'sourceTemplateId'=$7
		 AND (a.details->>'sourceTemplateRevision')::bigint=$8 AND a.actor_member_id=$9)`,
		actor.TenantID, copied.Space.Name, copied.Space.ID, copied.Template.ID, source.SpaceID, source.SpaceReleaseRevision,
		source.ID, source.Revision, actor.MemberID, key).Scan(&spaces, &projects, &copies, &events, &publishedConfig, &publishedTemplate, &linkedCopy))
	if spaces != 1 || projects != 0 || copies != 1 || events != 3 || publishedConfig != 1 || publishedTemplate != 1 || linkedCopy != 1 {
		t.Fatalf("copy committed duplicate or incomplete lineage: spaces=%d projects=%d copies=%d events=%d config=%d template=%d linked copy=%d",
			spaces, projects, copies, events, publishedConfig, publishedTemplate, linkedCopy)
	}
}

func assertTemplateSpaceCopyRollback(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal, source store.ProjectTemplateRelease, input store.TemplateSpaceCopyInput) {
	t.Helper()
	ctx := t.Context()
	before := templateSpaceCopyRowCounts(t, db, actor)
	_, err := db.ExecContext(ctx, `ALTER TABLE space_config_audit_events ADD CONSTRAINT test_reject_template_space_copy
		CHECK (event_type <> 'space.project_template_copied') NOT VALID`)
	must(t, err)
	input.Name = "必须完整回滚的复制空间"
	const key = "forced-template-space-copy-rollback"
	_, copyErr := repo.CopyTemplateToSpace(ctx, actor, source.ID, source.Revision, input, key)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_config_audit_events DROP CONSTRAINT test_reject_template_space_copy`)
	must(t, err)
	var pgErr *pgconn.PgError
	if !errors.As(copyErr, &pgErr) || pgErr.ConstraintName != "test_reject_template_space_copy" {
		t.Fatalf("copy did not reach the forced write failure: %v", copyErr)
	}
	if after := templateSpaceCopyRowCounts(t, db, actor); before != after {
		t.Fatalf("copy left persistent destination state after failure: before=%v after=%v", before, after)
	}
	result, err := repo.CopyTemplateToSpace(ctx, actor, source.ID, source.Revision, input, key)
	must(t, err)
	assertTemplateSpaceCopyLineage(t, db, actor, source, result, key)
}

func templateSpaceCopyRowCounts(t *testing.T, db *sql.DB, actor store.Principal) (counts [9]int) {
	t.Helper()
	must(t, db.QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM spaces WHERE tenant_id=$1),
		(SELECT count(*) FROM space_members WHERE tenant_id=$1),
		(SELECT count(*) FROM space_config_releases WHERE tenant_id=$1),
		(SELECT count(*) FROM project_templates WHERE tenant_id=$1),
		(SELECT count(*) FROM project_template_drafts WHERE tenant_id=$1),
		(SELECT count(*) FROM projects WHERE tenant_id=$1),
		(SELECT count(*) FROM space_template_copies WHERE tenant_id=$1),
		(SELECT count(*) FROM space_config_audit_events WHERE tenant_id=$1),
		(SELECT count(*) FROM space_config_outbox WHERE tenant_id=$1)`, actor.TenantID).
		Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4], &counts[5], &counts[6], &counts[7], &counts[8]))
	return counts
}
