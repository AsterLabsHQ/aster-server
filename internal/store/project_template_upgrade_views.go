package store

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

func (scope projectReleaseScope) mergeTemplateUpgradeViews(ctx context.Context, plan *projectTemplateUpgradePlan, templateID string, input ProjectTemplateUpgradeInput, incoming []templateViewSnapshot, resolutions map[ProjectTemplateUpgradeConflictKey]string) error {
	views, err := queryRows(ctx, scope.tx, scanView, `SELECT id, revision, settings FROM project_views
		WHERE tenant_id = $1 AND project_id = $2 AND visibility = 'shared' AND deleted_at IS NULL ORDER BY id`, scope.args()...)
	if err != nil {
		return err
	}
	plan.localViews = views
	local := make([]templateViewSnapshot, 0, len(views))
	for _, view := range views {
		settings := view.ViewInput
		settings.Revision = 0
		local = append(local, templateViewSnapshot{SourceID: view.ID, ViewInput: settings})
	}
	plan.nextViews = local
	if !slices.Contains(input.Sections, templatePartSharedViews) {
		return nil
	}
	if plan.state.LegacyViewMappingIncomplete {
		plan.issue("template_upgrade_unmapped_views", "此项目创建时缺少部分视图的来源记录。可单独升级其他范围，共享视图暂时不能自动合并。")
		return nil
	}
	var sourceBaseline []templateViewSnapshot
	if !plan.state.Excluded[templatePartSharedViews] {
		base, err := scope.loadUpgradeTemplate(ctx, templateID, plan.state.Revisions[templatePartSharedViews])
		if err != nil {
			return err
		}
		sourceBaseline = base.views
	}
	bySource := indexBy(sourceBaseline, func(view templateViewSnapshot) string { return view.SourceID })
	byLocal := indexBy(local, func(view templateViewSnapshot) string { return view.SourceID })
	remapped := make(map[string]string)
	for _, view := range incoming {
		id := plan.state.ViewIDs[view.SourceID]
		if id == "" {
			plan.state.ViewIDs[view.SourceID] = scope.nextTemplateUpgradeViewID(templateID, view.SourceID, 0)
		} else if bySource[view.SourceID].SourceID == "" && byLocal[id].SourceID == "" {
			// Re-introducing a previously removed view uses a new ID and revision history.
			nextID := scope.nextTemplateUpgradeViewID(templateID, view.SourceID, input.TemplateRevision)
			plan.state.ViewIDs[view.SourceID], remapped[id] = nextID, nextID
		}
	}
	baseline := projectTemplateViewsWithLocalIDs(sourceBaseline, plan.state.ViewIDs)
	target := projectTemplateViewsWithLocalIDs(incoming, plan.state.ViewIDs)
	baseline, err = scope.excludeTemplateUpgradeViewRemovalsWithLocalAccess(ctx, baseline, target, byLocal)
	if err != nil {
		return err
	}
	merged, changes, err := mergeProjectTemplateSection(templatePartSharedViews, baseline, local, target,
		func(view templateViewSnapshot) string { return view.SourceID }, func(view templateViewSnapshot) string { return view.Name }, resolutions)
	if err != nil {
		return err
	}
	// A template choice may restore a locally deleted baseline view. Preserve the
	// distinction between the deleted aggregate and its new project instance.
	sourceByID := make(map[string]string, len(sourceBaseline))
	for _, view := range sourceBaseline {
		sourceByID[plan.state.ViewIDs[view.SourceID]] = view.SourceID
	}
	for i := range merged {
		id := merged[i].SourceID
		if sourceID := sourceByID[id]; sourceID != "" && byLocal[id].SourceID == "" {
			newID := scope.nextTemplateUpgradeViewID(templateID, sourceID, input.TemplateRevision)
			merged[i].SourceID, plan.state.ViewIDs[sourceID] = newID, newID
			remapped[id] = newID
		}
	}
	if len(remapped) != 0 {
		plan.state.ModuleBase = slices.Clone(plan.state.ModuleBase)
		for i := range plan.state.ModuleBase {
			module := &plan.state.ModuleBase[i]
			if id := remapped[module.DefaultViewID]; id != "" {
				module.DefaultViewID = id
			}
		}
	}
	plan.nextViews = merged
	plan.preview.Changes = append(plan.preview.Changes, changes...)
	return nil
}

func (scope projectReleaseScope) excludeTemplateUpgradeViewRemovalsWithLocalAccess(ctx context.Context, baseline, target []templateViewSnapshot,
	local map[string]templateViewSnapshot,
) ([]templateViewSnapshot, error) {
	incoming := indexBy(target, func(view templateViewSnapshot) string { return view.SourceID })
	var removing []string
	for _, view := range baseline {
		if id := view.SourceID; local[id].SourceID != "" && incoming[id].SourceID == "" {
			removing = append(removing, id)
		}
	}
	if len(removing) == 0 {
		return baseline, nil
	}
	owned, err := queryRows(ctx, scope.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT v.id FROM project_views v
		WHERE (v.tenant_id, v.project_id) = ($1, $2) AND v.id = ANY($3::text[]) AND v.deleted_at IS NULL
		AND (v.access_mode = 'restricted' OR EXISTS (
			SELECT 1 FROM project_view_member_grants grant_row
			WHERE (grant_row.tenant_id, grant_row.project_id, grant_row.view_id) = (v.tenant_id, v.project_id, v.id)
		) OR EXISTS (
			SELECT 1 FROM project_view_group_grants grant_row
			WHERE (grant_row.tenant_id, grant_row.project_id, grant_row.view_id) = (v.tenant_id, v.project_id, v.id)
		))`, scope.tenant, scope.project, removing)
	if err != nil {
		return nil, err
	}
	if len(owned) == 0 {
		return baseline, nil
	}
	// A removed template view with local access stays a project-owned view.
	// Removing it from the merge baseline preserves its current settings and
	// prevents deletion from cascading to member grants.
	return slices.DeleteFunc(baseline, func(view templateViewSnapshot) bool { return slices.Contains(owned, view.SourceID) }), nil
}

func (scope projectReleaseScope) nextTemplateUpgradeViewID(templateID, sourceID string, revision int64) string {
	seed := strings.Join([]string{"ones:project-template-view", scope.tenant, scope.project, templateID, sourceID, strconv.FormatInt(revision, 10)}, "\x00")
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(seed)).String()
}

func projectTemplateViewsWithLocalIDs(views []templateViewSnapshot, ids map[string]string) []templateViewSnapshot {
	result := slices.Clone(views)
	for i := range result {
		result[i].SourceID = ids[result[i].SourceID]
		result[i].Revision = 0
	}
	return result
}

func (scope projectReleaseScope) validateTemplateUpgradeViews(ctx context.Context, plan *projectTemplateUpgradePlan, prior, target *SpaceRelease) error {
	next := make([]SavedView, 0, len(plan.nextViews))
	for _, view := range plan.nextViews {
		next = append(next, SavedView{ID: view.SourceID, ViewInput: view.ViewInput})
	}
	oldCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, plan.localViews,
		indexBy(plan.previous.Types, func(kind Type) string { return kind.ID }), prior)
	if err != nil {
		return err
	}
	newCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, next,
		indexBy(plan.next.Types, func(kind Type) string { return kind.ID }), target)
	if err != nil {
		return err
	}
	oldViews := indexBy(plan.localViews, func(view SavedView) string { return view.ID })
	newViews := indexBy(next, func(view SavedView) string { return view.ID })
	for _, view := range next {
		old := oldViews[view.ID]
		old.Revision = 0
		if newCatalog.validate(view.ViewInput) != nil &&
			(old.ID == "" || !sameDefinition(old.ViewInput, view.ViewInput) || oldCatalog.validate(old.ViewInput) == nil) {
			plan.issue("template_upgrade_invalid_view", "共享视图「"+view.Name+"」与升级后的字段或工作流不兼容")
		}
	}
	oldModules := indexBy(plan.previous.Modules, func(module Module) string { return module.ID })
	for _, module := range plan.next.Modules {
		if module.DefaultViewID == "" {
			continue
		}
		view := newViews[module.DefaultViewID]
		if view.ID == "" || view.TypeID != module.TypeID {
			plan.issue("invalid_module_default_view", "模块「"+module.Name+"」需要同类型的共享视图，请同时检查共享视图和项目模块")
			continue
		}
		if newCatalog.validate(view.ViewInput) != nil {
			oldModule, oldView := oldModules[module.ID], oldViews[view.ID]
			if oldModule.TypeID != module.TypeID || oldModule.DefaultViewID != view.ID || oldCatalog.validate(oldView.ViewInput) == nil {
				plan.issue("invalid_module_default_view", "模块「"+module.Name+"」的默认视图与升级后的配置不兼容")
			}
		}
	}
	return nil
}

func (scope projectReleaseScope) writeTemplateUpgradeViews(ctx context.Context, actor Principal, plan projectTemplateUpgradePlan, deletions bool) error {
	if deletions {
		next := indexBy(plan.nextViews, func(view templateViewSnapshot) string { return view.SourceID })
		for _, old := range plan.localViews {
			if _, kept := next[old.ID]; kept {
				continue
			}
			if err := markProjectViewDeleted(ctx, scope.tx, actor, scope.project, old); err != nil {
				return err
			}
		}
		return nil
	}
	previous := indexBy(plan.localViews, func(view SavedView) string { return view.ID })
	for _, next := range plan.nextViews {
		old := previous[next.SourceID]
		revision := old.Revision + 1
		old.Revision = 0
		if old.ID != "" && sameDefinition(old.ViewInput, next.ViewInput) {
			continue
		}
		body, err := json.Marshal(next.ViewInput)
		if err != nil {
			return err
		}
		eventType := "project.view_updated"
		if old.ID == "" {
			eventType = "project.view_created"
			err = scope.exec(ctx, `INSERT INTO project_views (tenant_id, project_id, id, created_by_member_id, visibility, revision, settings)
				VALUES ($1,$2,$3,$4,'shared',1,$5)`, next.SourceID, actor.MemberID, string(body))
		} else {
			err = scope.exec(ctx, `UPDATE project_views SET settings = $4, revision = $5
				WHERE tenant_id = $1 AND project_id = $2 AND id = $3`, next.SourceID, string(body), revision)
		}
		if err != nil {
			return err
		}
		view := SavedView{ID: next.SourceID, ViewInput: next.ViewInput}
		view.Revision = revision
		if err := appendSharedViewEvent(ctx, scope.tx, actor, scope.project, view, eventType); err != nil {
			return err
		}
	}
	return nil
}
