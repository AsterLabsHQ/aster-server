package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// ProjectDefinitionTemplateUpgrade identifies the template change awaiting
// approval on the project's ordinary definition draft.
type ProjectDefinitionTemplateUpgrade struct {
	TemplateID       string                         `json:"templateId"`
	TemplateRevision int64                          `json:"templateRevision"`
	Conflicts        []ProjectTemplateUpgradeChange `json:"conflicts"`
}

func projectDefinitionTemplateUpgrade(upgrade *projectTemplateUpgradeDraft) *ProjectDefinitionTemplateUpgrade {
	return &ProjectDefinitionTemplateUpgrade{
		TemplateID: upgrade.TemplateID, TemplateRevision: upgrade.TemplateRevision,
		Conflicts: sliceOrEmpty(upgrade.Conflicts),
	}
}

func (scope configScope) addProjectDefinitionTemplateUpgrade(ctx context.Context, draft *ProjectDefinitionDraft) error {
	upgrade, err := loadProjectTemplateUpgradeDraft(ctx, scope, draft.Revision)
	if err == nil && upgrade != nil {
		draft.TemplateUpgrade = projectDefinitionTemplateUpgrade(upgrade)
	}
	return err
}

// The caller holds the project lock and commits the batch result.
func publishStagedProjectTemplateUpgrade(ctx context.Context, scope configScope, actor Principal, draft ProjectDefinitionDraft) (ProjectConfig, error) {
	_, role, err := manageProjectConfiguration(ctx, scope.tx, actor, scope.project, true)
	if err != nil {
		return ProjectConfig{}, err
	}
	return scope.publishProjectDefinitionDraft(ctx, actor, role, draft, PublishProjectDefinitionDraftInput{}, true)
}

func readTemplateUpgradeProjectViews(ctx context.Context, scope configScope) ([]SavedView, error) {
	return queryRows(ctx, scope.tx, func(row scanner) (SavedView, error) {
		return scanProjectView(row, true, false)
	}, `SELECT id, revision, settings, access_mode FROM project_views
		WHERE (tenant_id,project_id)=($1,$2) AND visibility='shared' AND deleted_at IS NULL ORDER BY id`, scope.args()...)
}

func staleProjectTemplateUpgradeDraft() error {
	return conflict("stale_project_template_upgrade_draft", "模板升级基于的项目配置或共享视图已变化，请重新生成升级草稿")
}

func checkTemplateUpgradeViewRevisions(current []SavedView, revisions map[string]int64) error {
	if len(current) != len(revisions) {
		return staleProjectTemplateUpgradeDraft()
	}
	for _, view := range current {
		if revisions[view.ID] != view.Revision {
			return staleProjectTemplateUpgradeDraft()
		}
	}
	return nil
}

func (scope configScope) checkTemplateUpgradeViews(ctx context.Context, plan projectDefinitionPublication,
	prior, target *ProjectDefinition) error {
	previous := plan.upgradePreviousViews
	previousByID := indexBy(previous, func(view SavedView) string { return view.ID })
	next := make([]SavedView, 0, len(plan.upgrade.Contents.views))
	byID := make(map[string]SavedView, len(plan.upgrade.Contents.views))
	for _, view := range plan.upgrade.Contents.views {
		item := SavedView{ID: view.SourceID, ViewInput: view.ViewInput}
		if item.ID == "" || byID[item.ID].ID != "" || item.Visibility != "shared" || item.Access != nil || item.RecordIDs != nil {
			return invalid("invalid_template_upgrade_view", "模板升级包含无效的共享视图设置")
		}
		binding, err := templateUpgradeTreeViewBinding(target, previousByID[item.ID], item.ViewInput)
		if err != nil {
			return err
		}
		item.TreeBinding = binding
		byID[item.ID] = item
		next = append(next, item)
	}
	previousCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, previous,
		indexBy(plan.previous.Types, func(kind Type) string { return kind.ID }), prior)
	if err != nil {
		return err
	}
	nextCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, next,
		indexBy(plan.next.Types, func(kind Type) string { return kind.ID }), target)
	if err != nil {
		return err
	}
	for _, view := range next {
		old := previousByID[view.ID]
		old.Revision = 0
		unchanged := old.ID != "" && sameDefinition(old.ViewInput, view.ViewInput)
		if old.ID != "" && (old.Scope != view.Scope || (old.Scope == viewScopeFixed && old.TypeID != view.TypeID)) {
			return conflict("immutable_template_upgrade_view_scope", "模板升级不能改变共享视图的范围方式或固定范围的工作项类型")
		}
		if err := nextCatalog.validateCriteriaAudience(view.ViewInput); err != nil {
			return err
		}
		nextErr := nextCatalog.validateSaved(view)
		if nextErr != nil && (!unchanged || (!isStaleProjectTreeView(nextErr) && previousCatalog.validateSaved(old) == nil)) {
			return conflict("invalid_template_upgrade_view", "共享视图「"+view.Name+"」与升级后的项目定义不兼容")
		}
		if old.ID == "" && normalizeTemplateViewScope(&view.ViewInput) != nil {
			return invalid("invalid_template_upgrade_view", "新增模板视图只能使用可移植的条件范围")
		}
	}
	if err := scope.checkTemplateUpgradeViewRetirements(ctx, previous, byID); err != nil {
		return err
	}
	previousModules := indexBy(plan.previous.Modules, func(module Module) string { return module.ID })
	for _, module := range plan.next.Modules {
		if module.DefaultViewID == "" {
			continue
		}
		view := byID[module.DefaultViewID]
		if view.ID == "" || view.TypeID != module.TypeID {
			return invalid("invalid_module_default_view", "模块「"+module.Name+"」的默认视图须为本项目内同类型的共享视图")
		}
		nextErr := nextCatalog.validateSaved(view)
		if nextErr != nil {
			oldModule, oldView := previousModules[module.ID], previousByID[view.ID]
			if oldModule.TypeID != module.TypeID || oldModule.DefaultViewID != view.ID ||
				(!isStaleProjectTreeView(nextErr) && previousCatalog.validateSaved(oldView) == nil) {
				return invalid("invalid_module_default_view", "模块「"+module.Name+"」需要可用的默认视图")
			}
		}
	}
	return nil
}

func (scope configScope) checkTemplateUpgradeViewRetirements(ctx context.Context, previous []SavedView, next map[string]SavedView) error {
	var retiring []string
	for _, view := range previous {
		if next[view.ID].ID != "" {
			continue
		}
		if view.AccessMode == viewAccessRestricted || view.Scope == viewScopeFixed {
			return conflict("template_upgrade_view_in_use", "保留带有本地授权或固定范围的共享视图")
		}
		retiring = append(retiring, view.ID)
	}
	if len(retiring) == 0 {
		return nil
	}
	return scope.requireNoMatch(ctx, "template_upgrade_view_in_use", "保留带有本地授权的共享视图",
		`SELECT EXISTS (
			SELECT 1 FROM project_view_member_grants WHERE (tenant_id,project_id)=($1,$2) AND view_id=ANY($3::text[])
			UNION ALL
			SELECT 1 FROM project_view_group_grants WHERE (tenant_id,project_id)=($1,$2) AND view_id=ANY($3::text[])
		)`, retiring)
}

func (scope configScope) writeTemplateUpgradeViews(ctx context.Context, actor Principal, next []templateViewSnapshot, previous []SavedView, target *ProjectDefinition) error {
	byID := indexBy(previous, func(view SavedView) string { return view.ID })
	for _, candidate := range next {
		old := byID[candidate.SourceID]
		revision := old.Revision + 1
		old.Revision = 0
		candidate.Revision = 0
		if old.ID != "" && sameDefinition(old.ViewInput, candidate.ViewInput) {
			continue
		}
		binding, err := templateUpgradeTreeViewBinding(target, old, candidate.ViewInput)
		if err != nil {
			return err
		}
		encoded, err := marshalProjectViewSettings(candidate.ViewInput, binding)
		if err != nil {
			return err
		}
		writer, err := viewsWriterFrom(ctx)
		if err != nil {
			return err
		}
		eventType := "project.view_updated"
		if old.ID == "" {
			eventType = "project.view_created"
			err = writer.InsertSharedProjectView(ctx, scope.tx, scope.tenant, scope.project, candidate.SourceID, actor.MemberID, string(encoded))
		} else {
			err = writer.UpdateSharedProjectView(ctx, scope.tx, scope.tenant, scope.project, candidate.SourceID, string(encoded), revision)
		}
		if err != nil {
			return err
		}
		if old.ID == "" || old.Name != candidate.Name {
			if err := writeCatalogSearchTitle(ctx, scope.tx, scope.tenant, scope.project, "view", candidate.SourceID, candidate.Name); err != nil {
				return err
			}
		}
		view := SavedView{ID: candidate.SourceID, ViewInput: candidate.ViewInput}
		view.Revision = revision
		if err := appendSharedViewEvent(ctx, scope.tx, actor, scope.project, view, eventType); err != nil {
			return err
		}
	}
	return nil
}

func templateUpgradeTreeViewBinding(definition *ProjectDefinition, previous SavedView, next ViewInput) (string, error) {
	if previous.Mode == projectViewModeTree && next.Mode == projectViewModeTree && previous.TypeID == next.TypeID &&
		previous.Tree != nil && next.Tree != nil && previous.Tree.TreeID == next.Tree.TreeID && previous.Tree.Depth == next.Tree.Depth {
		return previous.TreeBinding, nil
	}
	return bindProjectTreeView(definition, next)
}

func (scope configScope) finishProjectTemplateUpgrade(ctx context.Context, actor Principal, draftRevision int64,
	upgrade *projectTemplateUpgradeDraft, previous []SavedView) error {
	kept := indexBy(upgrade.Contents.views, func(view templateViewSnapshot) string { return view.SourceID })
	for _, view := range previous {
		if kept[view.ID].SourceID == "" {
			writer, err := viewsWriterFrom(ctx)
			if err != nil {
				return err
			}
			nextRevision, err := writer.MarkProjectViewDeleted(ctx, scope.tx, scope.tenant, scope.project, view.ID, actor.MemberID, view.Revision)
			if err != nil {
				return err
			}
			view.Revision = nextRevision
			if err := writeCatalogSearchTitle(ctx, scope.tx, scope.tenant, scope.project, "view", view.ID, ""); err != nil {
				return err
			}
			if err := appendSharedViewEvent(ctx, scope.tx, actor, scope.project, view, "project.view_deleted"); err != nil {
				return err
			}
		}
	}
	var nextRevision int64
	err := scope.tx.QueryRowContext(ctx, `UPDATE projects SET template_revision=$4
		WHERE (tenant_id,id,template_id)=($1,$2,$3) AND template_revision<$4 RETURNING template_revision`,
		scope.args(upgrade.TemplateID, upgrade.TemplateRevision)...).Scan(&nextRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return staleProjectTemplateUpgradeDraft()
	}
	if err != nil {
		return err
	}
	ids := upgrade.ViewIDs
	if ids == nil {
		ids = map[string]string{}
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if err := scope.exec(ctx, `UPDATE project_template_project_bindings SET view_ids=$3 WHERE (tenant_id,project_id)=($1,$2)`, string(encoded)); err != nil {
		return err
	}
	return scope.deleteProjectTemplateUpgradeDraft(ctx, draftRevision)
}

func (scope configScope) deleteProjectTemplateUpgradeDraft(ctx context.Context, draftRevision int64) error {
	return scope.exec(ctx, `DELETE FROM project_template_upgrade_drafts WHERE (tenant_id,project_id,draft_revision)=($1,$2,$3)`, draftRevision)
}
