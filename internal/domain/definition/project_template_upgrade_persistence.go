package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type projectTemplateUpgradeDraft struct {
	TemplateID          string
	TemplateRevision    int64
	BaseProjectRevision int64
	Contents            projectTemplateContents
	Conflicts           []ProjectTemplateUpgradeChange
	ViewIDs             map[string]string
	ViewBaseRevisions   map[string]int64
}

func (scope configScope) saveProjectTemplateBindings(ctx context.Context, views, groups map[string]string) error {
	viewIDs, err := json.Marshal(cloneTemplateUpgradeMap(views))
	if err != nil {
		return err
	}
	groupMappings, err := json.Marshal(cloneTemplateUpgradeMap(groups))
	if err != nil {
		return err
	}
	_, err = scope.tx.ExecContext(ctx, `INSERT INTO project_template_project_bindings (tenant_id,project_id,view_ids,group_mappings)
		VALUES ($1,$2,$3,$4)`, scope.args(string(viewIDs), string(groupMappings))...)
	return err
}

func loadProjectTemplateUpgradeDraft(ctx context.Context, scope configScope, draftRevision int64) (*projectTemplateUpgradeDraft, error) {
	runtime, err := scope.service.requireConfigRuntime()
	if err != nil {
		return nil, err
	}
	var draft projectTemplateUpgradeDraft
	var snapshot, conflicts, viewIDs, viewRevisions []byte
	err = scope.tx.QueryRowContext(ctx, `SELECT template_id,template_revision,base_project_revision,snapshot,conflicts,view_ids,view_base_revisions
		FROM project_template_upgrade_drafts WHERE (tenant_id,project_id,draft_revision)=($1,$2,$3)`,
		scope.args(draftRevision)...).Scan(&draft.TemplateID, &draft.TemplateRevision, &draft.BaseProjectRevision,
		&snapshot, &conflicts, &viewIDs, &viewRevisions)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var portable projectTemplateSnapshot
	for _, value := range []struct {
		raw []byte
		dst any
	}{{snapshot, &portable}, {conflicts, &draft.Conflicts}, {viewIDs, &draft.ViewIDs}, {viewRevisions, &draft.ViewBaseRevisions}} {
		if err := json.Unmarshal(value.raw, value.dst); err != nil {
			return nil, err
		}
	}
	draft.Contents = projectTemplateContentsFor(runtime, portable.Definition, portable.Modules, portable.TaskTemplates,
		portable.AutomationTemplates, portable.RecordNumberSeries, portable.SharedViews)
	return &draft, nil
}

func (scope configScope) loadProjectTemplateBindings(ctx context.Context) (views, groups map[string]string, err error) {
	var rawViews, rawGroups []byte
	err = scope.tx.QueryRowContext(ctx, `SELECT view_ids,group_mappings FROM project_template_project_bindings
		WHERE (tenant_id,project_id)=($1,$2)`, scope.args()...).Scan(&rawViews, &rawGroups)
	if err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(rawViews, &views); err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(rawGroups, &groups); err != nil {
		return nil, nil, err
	}
	return views, groups, nil
}

func (scope configScope) saveProjectTemplateUpgradeDraft(ctx context.Context, draftRevision int64, upgrade *projectTemplateUpgradeDraft) error {
	snapshot, err := upgrade.Contents.snapshot()
	if err != nil {
		return err
	}
	conflicts := upgrade.Conflicts
	if conflicts == nil {
		conflicts = []ProjectTemplateUpgradeChange{}
	}
	conflictJSON, err := json.Marshal(conflicts)
	if err != nil {
		return err
	}
	viewIDs, err := json.Marshal(upgrade.ViewIDs)
	if err != nil {
		return err
	}
	viewRevisions, err := json.Marshal(upgrade.ViewBaseRevisions)
	if err != nil {
		return err
	}
	_, err = scope.tx.ExecContext(ctx, `INSERT INTO project_template_upgrade_drafts
		(tenant_id,project_id,draft_revision,template_id,template_revision,base_project_revision,snapshot,conflicts,view_ids,view_base_revisions)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT (tenant_id,project_id) DO UPDATE
		SET draft_revision=excluded.draft_revision,template_id=excluded.template_id,template_revision=excluded.template_revision,
			base_project_revision=excluded.base_project_revision,snapshot=excluded.snapshot,conflicts=excluded.conflicts,
			view_ids=excluded.view_ids,view_base_revisions=excluded.view_base_revisions`,
		scope.args(draftRevision, upgrade.TemplateID, upgrade.TemplateRevision, upgrade.BaseProjectRevision,
			string(snapshot), string(conflictJSON), string(viewIDs), string(viewRevisions))...)
	return err
}

func (scope configScope) deleteProjectTemplateUpgradeDraft(ctx context.Context, draftRevision int64) error {
	_, err := scope.tx.ExecContext(ctx, `DELETE FROM project_template_upgrade_drafts WHERE (tenant_id,project_id,draft_revision)=($1,$2,$3)`, scope.args(draftRevision)...)
	return err
}

func projectDefinitionTemplateUpgrade(upgrade *projectTemplateUpgradeDraft) *ProjectDefinitionTemplateUpgrade {
	return &ProjectDefinitionTemplateUpgrade{
		TemplateID:       upgrade.TemplateID,
		TemplateRevision: upgrade.TemplateRevision,
		Conflicts:        sliceOrEmpty(upgrade.Conflicts),
	}
}

func (scope configScope) addProjectDefinitionTemplateUpgrade(ctx context.Context, draft *ProjectDefinitionDraft) error {
	upgrade, err := loadProjectTemplateUpgradeDraft(ctx, scope, draft.Revision)
	if err == nil && upgrade != nil {
		draft.TemplateUpgrade = projectDefinitionTemplateUpgrade(upgrade)
	}
	return err
}
