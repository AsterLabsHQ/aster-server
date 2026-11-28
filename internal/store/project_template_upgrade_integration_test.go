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

func exerciseProjectTemplateUpgrade(t *testing.T, db *sql.DB, repo *store.Store, owner, member, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, owner, "模板升级验收空间")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, member.MemberID, "member")
	must(t, err)
	definitions := sampleSpaceConfiguration()
	definitions.Revision = 1
	definitions.Types = append(definitions.Types, store.SpaceType{ID: "fix-task", Key: "fix-task", Name: "修复工序", IsTask: true})
	base1 := publishAccessPolicyRelease(t, repo, owner, space.ID, definitions)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "缺陷升级模板", SpaceID: space.ID, SpaceReleaseRevision: base1.Revision, DraftOnly: true,
	})
	must(t, err)
	modules := []store.Module{
		{ID: "bug", Name: "缺陷入口", TypeID: "bug", DefaultViewID: "bug-view"},
		{ID: "req", Name: "需求入口", TypeID: "requirement"},
	}
	views := []store.ProjectTemplateSharedView{
		{SourceID: "bug-view", ViewInput: store.ViewInput{Name: "缺陷列表", TypeID: "bug", Mode: "list", Visibility: "shared",
			BusinessLineFilter: &store.BusinessLineFilter{RoutingKeys: []string{"studio"}}}},
		{SourceID: "unbound", ViewInput: store.ViewInput{Name: "未绑定的共享视图", TypeID: "requirement", Mode: "list", Visibility: "shared"}},
	}
	tasks := []store.TaskTemplate{{
		ID: "fix", Name: "原始修复工序", ParentTypeID: "bug",
		Items: []store.TaskTemplateItem{{ID: "step", TypeID: "fix-task", Title: "执行修复"}},
	}}
	draft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Modules: &modules, TaskTemplates: &tasks, SharedViews: &views,
	})
	must(t, err)
	first, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	create := store.CreateProjectInput{
		Name: "原模板 v1 的项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
		IdempotencyKey: "s34-upgrade-lineage",
	}
	project, err := repo.CreateProject(ctx, owner, create)
	must(t, err)
	initial, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	initialViewID := initial.Modules[0].DefaultViewID
	active, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: "bug", Title: "在途缺陷", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"已填写"`)},
	}, "")
	must(t, err)
	initial.Modules[0].Icon = "board"
	initial.Modules[1].Name = "项目自己的需求入口"
	initial.Modules = append(initial.Modules, store.Module{ID: "local", Name: "项目独立模块", TypeID: "bug"})
	local, err := repo.PublishConfig(ctx, owner, project.ID, initial)
	must(t, err)

	definitions, err = repo.SpaceDraft(ctx, owner, space.ID)
	must(t, err)
	definitions.Types[0].Name = "缺陷工单"
	base2 := publishAccessPolicyRelease(t, repo, owner, space.ID, definitions)
	modules[0].Name, modules[1].Name = "模板的新缺陷入口", "模板的新需求入口"
	views[0].Name, tasks[0].Name = "模板的新缺陷列表", "新版修复工序"
	views[0].BusinessLineFilter = &store.BusinessLineFilter{RoutingKeys: []string{"delivery"}, IncludeDescendants: true}
	draft, err = repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, SpaceReleaseRevision: &base2.Revision,
		Modules: &modules, TaskTemplates: &tasks, SharedViews: &views,
	})
	must(t, err)
	second, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	input := store.ProjectTemplateUpgradeInput{
		TemplateRevision: second.Revision, ExpectedRevision: local.Revision, Sections: []string{"modules", "sharedViews"},
	}
	_, err = repo.PreviewProjectTemplateUpgrade(ctx, foreign, project.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.SetProjectMember(ctx, owner, project.ID, member.MemberID, "admin")
	must(t, err)
	_, err = repo.PreviewProjectTemplateUpgrade(ctx, member, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, member.MemberID, "admin")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, project.ID, member.MemberID, "editor")
	must(t, err)
	_, err = repo.PreviewProjectTemplateUpgrade(ctx, member, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")

	missing := input
	missing.TemplateRevision = 999
	_, err = repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, missing)
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	pending, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	if pending.CanApply || pending.PreviewHash != "" || !slices.ContainsFunc(pending.Changes, func(row store.ProjectTemplateUpgradeChange) bool {
		return row.Section == "modules" && row.ID == "req" && row.Action == "conflict"
	}) {
		t.Fatalf("expected a conflicting concurrent rename: %+v", pending)
	}
	input.Resolutions = []store.ProjectTemplateUpgradeResolution{{Section: "modules", ID: "req", Choice: "local"}}
	preview, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	requireTemplateUpgradeReady(t, preview)
	boundView := projectUpgradeView(t, repo, owner, project.ID, initialViewID)
	edit := boundView.ViewInput
	edit.Search = "保留本地搜索"
	editedView, err := repo.UpdateView(ctx, owner, project.ID, initialViewID, edit)
	must(t, err)
	_, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_template_upgrade_preview")
	preview, err = repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	requireTemplateUpgradeReady(t, preview)

	if _, err := db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_test_template_upgrade
        CHECK (event_type <> 'project.template_upgraded') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	_, applyErr := repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, preview.PreviewHash)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_test_template_upgrade`)
	must(t, err)
	if applyErr == nil {
		t.Fatal("forced audit failure unexpectedly committed")
	}
	afterFailure, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	if !reflect.DeepEqual(afterFailure, local) || !reflect.DeepEqual(projectUpgradeView(t, repo, owner, project.ID, initialViewID).ViewInput, editedView.ViewInput) {
		t.Fatalf("failed audit committed a partial config or view: %+v", afterFailure)
	}
	applied, err := repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, preview.PreviewHash)
	must(t, err)
	if applied.Revision != local.Revision+1 || applied.SpaceReleaseRevision != base1.Revision ||
		applied.TaskTemplates[0].Name != "原始修复工序" || len(applied.Modules) != 3 ||
		applied.Modules[0].Name != modules[0].Name || applied.Modules[0].Icon != "board" || applied.Modules[0].DefaultViewID != initialViewID ||
		applied.Modules[1].Name != "项目自己的需求入口" || applied.Modules[2].ID != "local" {
		t.Fatalf("merge discarded a local change or applied an unselected section: %+v", applied)
	}
	actualView := projectUpgradeView(t, repo, owner, project.ID, initialViewID)
	if actualView.Name != views[0].Name || actualView.Search != edit.Search || actualView.Revision != editedView.Revision+1 ||
		!reflect.DeepEqual(actualView.BusinessLineFilter, views[0].BusinessLineFilter) {
		t.Fatalf("shared view lost its stable identity, local settings or revision: %+v", actualView)
	}
	_, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	idempotent, err := repo.CreateProject(ctx, owner, create)
	must(t, err)
	if idempotent != project {
		t.Fatalf("creation replay metadata changed: %+v != %+v", idempotent, project)
	}

	input.ExpectedRevision, input.Sections, input.Resolutions = applied.Revision, []string{"spaceConfiguration", "taskTemplates"}, nil
	preview, err = repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	requireTemplateUpgradeReady(t, preview)
	if !reflect.DeepEqual(preview.BaseRevisions, map[string]int64{"modules": 2, "sharedViews": 2, "taskTemplates": 1, "spaceConfiguration": 1}) {
		t.Fatalf("section checkpoints moved together: %+v", preview.BaseRevisions)
	}
	final, err := repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, preview.PreviewHash)
	must(t, err)
	stillActive, err := repo.Record(ctx, owner, project.ID, active.ID)
	must(t, err)
	if final.SpaceReleaseRevision != base2.Revision || final.TaskTemplates[0].Name != tasks[0].Name ||
		stillActive.SpaceReleaseRevision != active.SpaceReleaseRevision || string(stillActive.Values["evidence"]) != `"已填写"` {
		t.Fatalf("space adoption changed in-flight data or omitted selected parts: cfg=%+v record=%+v", final, stillActive)
	}

	definitions, err = repo.SpaceDraft(ctx, owner, space.ID)
	must(t, err)
	definitions.Fields[1].Kind = "number"
	base3 := publishAccessPolicyRelease(t, repo, owner, space.ID, definitions)
	draft, err = repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, SpaceReleaseRevision: &base3.Revision,
	})
	must(t, err)
	third, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	input.ExpectedRevision, input.TemplateRevision, input.Sections = final.Revision, third.Revision, []string{"spaceConfiguration"}
	blocked, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	if blocked.CanApply || !slices.ContainsFunc(blocked.Issues, func(issue store.ProjectSpaceReleaseIssue) bool { return issue.Code == "field_in_use" }) {
		t.Fatalf("upgrade failed to protect populated field: %+v", blocked)
	}

	verifyLegacyProjectUpgradeViews(t, db, repo, owner, space.ID, template.ID, second.Revision)
	verifyProjectUpgradeFromExcludedSections(t, repo, owner, space.ID, template.ID, second.Revision)
	verifyProjectUpgradeViewProvenance(t, repo, owner, space.ID, third, modules, views)
}

func verifyProjectUpgradeViewProvenance(t *testing.T, repo *store.Store, owner store.Principal, spaceID string, source store.ProjectTemplateRelease, modules []store.Module, views []store.ProjectTemplateSharedView) {
	t.Helper()
	ctx := t.Context()
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "保持本地默认视图", SpaceID: spaceID, TemplateID: source.ID, TemplateRevision: 1,
	})
	must(t, err)
	current, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	created, err := repo.CreateView(ctx, owner, project.ID, store.ViewInput{Name: "项目默认视图", TypeID: "bug", Mode: "list", Visibility: "shared"})
	must(t, err)
	current.Modules[0].DefaultViewID = created.ID
	current, err = repo.PublishConfig(ctx, owner, project.ID, current)
	must(t, err)
	projectViews, err := repo.Views(ctx, owner, project.ID)
	must(t, err)
	removedIndex := slices.IndexFunc(projectViews, func(view store.SavedView) bool { return view.Name == views[1].Name })
	if removedIndex < 0 {
		t.Fatalf("missing template view to remove: %+v", projectViews)
	}
	removed := projectViews[removedIndex]
	must(t, repo.DeleteView(ctx, owner, project.ID, removed.ID, removed.Revision))
	modules, views = slices.Clone(modules), slices.Clone(views)
	modules[0].DefaultViewID = "another-view"
	views[1].Name = "需要重新创建的视图"
	views = append(views, store.ProjectTemplateSharedView{SourceID: "another-view",
		ViewInput: store.ViewInput{Name: "新模板默认视图", TypeID: "bug", Mode: "list", Visibility: "shared"}})
	draft, err := repo.SaveTemplateDraft(ctx, owner, source.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: source.DraftRevision, Name: source.Name, Modules: &modules, SharedViews: &views,
	})
	must(t, err)
	release, err := repo.PublishTemplateDraft(ctx, owner, source.ID, draft.DraftRevision)
	must(t, err)

	input := store.ProjectTemplateUpgradeInput{ExpectedRevision: current.Revision, TemplateRevision: release.Revision,
		Sections: []string{"modules"}, Resolutions: []store.ProjectTemplateUpgradeResolution{{Section: "modules", ID: "bug", Choice: "local"}}}
	plan, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	requireTemplateUpgradeReady(t, plan)
	current, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, plan.PreviewHash)
	must(t, err)
	if current.Modules[0].DefaultViewID != created.ID {
		t.Fatalf("module-only adoption replaced the project's default view: %+v", current.Modules)
	}

	input.ExpectedRevision, input.Sections, input.Resolutions = current.Revision, []string{"sharedViews"},
		[]store.ProjectTemplateUpgradeResolution{{Section: "sharedViews", ID: removed.ID, Choice: "template"}}
	plan, err = repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	requireTemplateUpgradeReady(t, plan)
	current, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, plan.PreviewHash)
	must(t, err)
	projectViews, err = repo.Views(ctx, owner, project.ID)
	must(t, err)
	if !slices.ContainsFunc(projectViews, func(view store.SavedView) bool {
		return view.Name == views[1].Name && view.ID != removed.ID && view.Revision == 1
	}) ||
		slices.ContainsFunc(projectViews, func(view store.SavedView) bool { return view.ID == removed.ID }) {
		t.Fatalf("restoring a deleted view reused its history or omitted the replacement: %+v", projectViews)
	}

	input.ExpectedRevision, input.Sections, input.Resolutions = current.Revision, []string{"modules"}, nil
	plan, err = repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	requireTemplateUpgradeReady(t, plan)
	repeated, err := repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, plan.PreviewHash)
	must(t, err)
	if repeated.Revision != current.Revision || repeated.Modules[0].DefaultViewID != created.ID {
		t.Fatalf("re-applying a processed section changed the module or advanced the revision: %+v", repeated)
	}
}

func requireTemplateUpgradeReady(t *testing.T, plan store.ProjectTemplateUpgradePreview) {
	t.Helper()
	if !plan.CanApply || len(plan.PreviewHash) != 64 {
		t.Fatalf("template upgrade not ready: %+v", plan)
	}
}

func projectUpgradeView(t *testing.T, repo *store.Store, actor store.Principal, projectID, id string) store.SavedView {
	t.Helper()
	views, err := repo.Views(t.Context(), actor, projectID)
	must(t, err)
	for _, view := range views {
		if view.ID == id {
			return view
		}
	}
	t.Fatalf("saved view %q is missing: %+v", id, views)
	return store.SavedView{}
}

func verifyLegacyProjectUpgradeViews(t *testing.T, db *sql.DB, repo *store.Store, owner store.Principal, spaceID, templateID string, revision int64) {
	t.Helper()
	ctx := t.Context()
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "模拟旧项目的视图来源", SpaceID: spaceID, TemplateID: templateID, TemplateRevision: 1,
	})
	must(t, err)
	_, err = db.ExecContext(ctx, `DELETE FROM project_template_upgrade_state WHERE tenant_id = $1 AND project_id = $2`, owner.TenantID, project.ID)
	must(t, err)
	views, err := repo.Views(ctx, owner, project.ID)
	must(t, err)
	viewIndex := slices.IndexFunc(views, func(view store.SavedView) bool { return view.Name == "未绑定的共享视图" })
	if viewIndex < 0 {
		t.Fatalf("expected unbound legacy view: %+v", views)
	}
	legacy := views[viewIndex]
	edit := legacy.ViewInput
	edit.Name = "旧项目已编辑的视图"
	_, err = repo.UpdateView(ctx, owner, project.ID, legacy.ID, edit)
	must(t, err)
	unrelated := legacy.ViewInput
	unrelated.Revision = 0
	localNew, err := repo.CreateView(ctx, owner, project.ID, unrelated)
	must(t, err)
	input := store.ProjectTemplateUpgradeInput{ExpectedRevision: 1, TemplateRevision: revision, Sections: []string{"sharedViews"}}
	plan, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	requireTemplateUpgradeReady(t, plan)
	_, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, plan.PreviewHash)
	must(t, err)
	results, err := repo.Views(ctx, owner, project.ID)
	must(t, err)
	if len(results) != 3 || projectUpgradeView(t, repo, owner, project.ID, legacy.ID).Name != edit.Name ||
		projectUpgradeView(t, repo, owner, project.ID, localNew.ID).Name != unrelated.Name {
		t.Fatalf("legacy recovery duplicated views, discarded a local edit or misidentified a locally created view: %+v", results)
	}
}

func verifyProjectUpgradeFromExcludedSections(t *testing.T, repo *store.Store, owner store.Principal, spaceID, templateID string, revision int64) {
	t.Helper()
	ctx := t.Context()
	parts := []string{"modules"}
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "创建时只选择了模板模块", SpaceID: spaceID, TemplateID: templateID, TemplateRevision: 1, TemplateParts: &parts,
	})
	must(t, err)
	initial, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	if initial.Modules[0].DefaultViewID != "" || len(initial.TaskTemplates) != 0 {
		t.Fatalf("parts were imported at creation: %+v", initial)
	}
	input := store.ProjectTemplateUpgradeInput{ExpectedRevision: initial.Revision, TemplateRevision: revision, Sections: []string{"sharedViews"}}
	plan, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	requireTemplateUpgradeReady(t, plan)
	afterViews, err := repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, plan.PreviewHash)
	must(t, err)
	views, err := repo.Views(ctx, owner, project.ID)
	must(t, err)
	if len(views) != 2 || afterViews.Modules[0].DefaultViewID != "" {
		t.Fatalf("view-only upgrade omitted views or changed modules: cfg=%+v views=%+v", afterViews, views)
	}
	input.ExpectedRevision, input.Sections = afterViews.Revision, []string{"modules", "taskTemplates"}
	plan, err = repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, input)
	must(t, err)
	requireTemplateUpgradeReady(t, plan)
	if plan.BaseRevisions["modules"] != 1 || plan.BaseRevisions["sharedViews"] != revision {
		t.Fatalf("view-only upgrade moved module baseline: %+v", plan.BaseRevisions)
	}
	result, err := repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, input, plan.PreviewHash)
	must(t, err)
	bound := projectUpgradeView(t, repo, owner, project.ID, result.Modules[0].DefaultViewID)
	if bound.Name != "模板的新缺陷列表" || len(result.TaskTemplates) != 1 {
		t.Fatalf("later module and task upgrade did not adopt their sections: cfg=%+v bound=%+v", result, bound)
	}
}
