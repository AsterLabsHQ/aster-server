package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// The caller holds the project lock and commits the batch result.
func publishStagedProjectTemplateUpgrade(ctx context.Context, scope configScope, actor definitionbiz.Actor, draft definitionbiz.ProjectDefinitionDraft) (definitionbiz.ProjectConfig, error) {
	_, role, err := manageProjectConfiguration(ctx, scope.tx, actor, scope.project, true)
	if err != nil {
		return definitionbiz.ProjectConfig{}, err
	}
	return scope.publishProjectDefinitionDraft(ctx, actor, role, draft, definitionbiz.PublishProjectDefinitionDraftInput{}, true)
}

func staleProjectTemplateUpgradeDraft() error {
	return conflict("stale_project_template_upgrade_draft", "模板升级基于的项目配置或共享视图已变化，请重新生成升级草稿")
}

func checkTemplateUpgradeViewRevisions(current []viewsmodel.SavedView, revisions map[string]int64) error {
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

func (scope configScope) writeTemplateUpgradeViews(ctx context.Context, actor definitionbiz.Actor, next []ProjectTemplateSharedView,
	previous []viewsmodel.SavedView, target *definitionbiz.ProjectDefinition,
) error {
	viewsWriter, err := scope.service.requireViewsWriter()
	if err != nil {
		return err
	}
	searchWriter, err := scope.service.requireSearchWriter()
	if err != nil {
		return err
	}
	byID := indexBy(previous, func(view viewsmodel.SavedView) string { return view.ID })
	for _, candidate := range next {
		old := byID[candidate.SourceID]
		revision := old.Revision + 1
		oldForCompare := old
		oldForCompare.Revision = 0
		candidate.Revision = 0
		if oldForCompare.ID != "" && sameDefinition(oldForCompare.ViewInput, candidate.ViewInput) {
			continue
		}
		var prevPtr *viewsmodel.SavedView
		if old.ID != "" {
			prevCopy := old
			prevPtr = &prevCopy
		}
		encoded, err := prepareSharedViewSettings(target, prevPtr, candidate.ViewInput)
		if err != nil {
			return err
		}
		eventType := "project.view_updated"
		if old.ID == "" {
			eventType = "project.view_created"
			err = viewsWriter.InsertSharedProjectView(ctx, scope.tx, scope.tenant, scope.project, candidate.SourceID, actor.MemberID(), encoded)
		} else {
			err = viewsWriter.UpdateSharedProjectView(ctx, scope.tx, scope.tenant, scope.project, candidate.SourceID, encoded, revision)
		}
		if err != nil {
			return err
		}
		if old.ID == "" || old.Name != candidate.Name {
			if err := searchWriter.WriteCatalogTitle(ctx, scope.tx, scope.tenant, scope.project, "view", candidate.SourceID, candidate.Name); err != nil {
				return err
			}
		}
		view := viewsmodel.SavedView{ID: candidate.SourceID, ViewInput: candidate.ViewInput}
		view.Revision = revision
		if err := scope.appendSharedViewEvent(ctx, actor, view, eventType); err != nil {
			return err
		}
	}
	return nil
}

func (scope configScope) finishProjectTemplateUpgrade(ctx context.Context, actor definitionbiz.Actor, draftRevision int64,
	upgrade *projectTemplateUpgradeDraft, previous []viewsmodel.SavedView,
) error {
	viewsWriter, err := scope.service.requireViewsWriter()
	if err != nil {
		return err
	}
	searchWriter, err := scope.service.requireSearchWriter()
	if err != nil {
		return err
	}
	kept := indexBy(upgrade.Contents.views, func(view ProjectTemplateSharedView) string { return view.SourceID })
	for _, view := range previous {
		if kept[view.ID].SourceID == "" {
			nextRevision, err := viewsWriter.MarkProjectViewDeleted(ctx, scope.tx, scope.tenant, scope.project, view.ID, actor.MemberID(), view.Revision)
			if err != nil {
				return err
			}
			view.Revision = nextRevision
			if err := searchWriter.WriteCatalogTitle(ctx, scope.tx, scope.tenant, scope.project, "view", view.ID, ""); err != nil {
				return err
			}
			if err := scope.appendSharedViewEvent(ctx, actor, view, "project.view_deleted"); err != nil {
				return err
			}
		}
	}
	var nextRevision int64
	err = scope.tx.QueryRowContext(ctx, `UPDATE projects SET template_revision=$4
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
	if _, err := scope.tx.ExecContext(ctx, `UPDATE project_template_project_bindings SET view_ids=$3 WHERE (tenant_id,project_id)=($1,$2)`, scope.args(string(encoded))...); err != nil {
		return err
	}
	return scope.deleteProjectTemplateUpgradeDraft(ctx, draftRevision)
}

func (scope configScope) appendSharedViewEvent(ctx context.Context, actor definitionbiz.Actor, view viewsmodel.SavedView, eventType string) error {
	if view.Visibility == "private" {
		return nil
	}
	return scope.service.appendProjectEvent(ctx, scope.tx, actor, scope.project, eventType,
		eventResource{Type: "project_view", ID: view.ID, Revision: view.Revision},
		map[string]string{"viewId": view.ID})
}
