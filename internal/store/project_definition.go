package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type ProjectDefinitionDraft struct {
	ProjectID            string                            `json:"projectId"`
	Revision             int64                             `json:"revision"`
	BaseProjectRevision  int64                             `json:"baseProjectRevision"`
	RestoredFromRevision int64                             `json:"restoredFromRevision,omitempty"`
	Configuration        ProjectDefinition                 `json:"configuration"`
	TemplateUpgrade      *ProjectDefinitionTemplateUpgrade `json:"templateUpgrade,omitempty"`
}

type SaveProjectDefinitionDraftInput struct {
	Revision            int64             `json:"revision"`
	BaseProjectRevision int64             `json:"baseProjectRevision"`
	Configuration       ProjectDefinition `json:"configuration"`
}

type PublishProjectDefinitionDraftInput struct {
	Revision              int64  `json:"revision"`
	BaseProjectRevision   int64  `json:"baseProjectRevision"`
	PreviewHash           string `json:"previewHash,omitempty"`
	AutoUpgradeUnfinished bool   `json:"autoUpgradeUnfinished,omitempty"`
}

func (s *Store) ProjectDefinitionDraft(ctx context.Context, actor Principal, projectID string) (ProjectDefinitionDraft, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	defer tx.Rollback()
	current, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false)
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	draft, err := loadProjectDefinitionDraft(ctx, tx, actor.TenantID, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		draft.BaseProjectRevision = current
		draft.Configuration, err = seedProjectDefinitionDraft(ctx, tx, actor.TenantID, projectID, current)
	} else if err == nil {
		scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
		err = scope.addProjectDefinitionTemplateUpgrade(ctx, &draft)
	}
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	return draft, tx.Commit()
}

// seedProjectDefinitionDraft starts a draft from the definition the project currently runs on.
func seedProjectDefinitionDraft(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (ProjectDefinition, error) {
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
	definition.Revision = 0
	return definition, err
}

func loadProjectDefinitionDraft(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (ProjectDefinitionDraft, error) {
	draft := ProjectDefinitionDraft{ProjectID: projectID}
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT revision, base_project_revision, COALESCE(restored_from_revision, 0), snapshot FROM project_definition_drafts
		WHERE (tenant_id, project_id) = ($1, $2)`, tenantID, projectID).
		Scan(&draft.Revision, &draft.BaseProjectRevision, &draft.RestoredFromRevision, &snapshot)
	if err != nil {
		return draft, err
	}
	if err := json.Unmarshal(snapshot, &draft.Configuration); err != nil {
		return draft, err
	}
	draft.Configuration.Revision = draft.Revision
	return draft, nil
}

func (s *Store) SaveProjectDefinitionDraft(ctx context.Context, actor Principal, projectID string,
	input SaveProjectDefinitionDraftInput) (ProjectDefinitionDraft, error) {
	if input.Revision < 0 || input.BaseProjectRevision < 1 {
		return ProjectDefinitionDraft{}, invalid("invalid_revision", "请提供项目配置及草稿的修订号")
	}
	if err := normalizeProjectDefinition(&input.Configuration); err != nil {
		return ProjectDefinitionDraft{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	defer tx.Rollback()
	current, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, true)
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
	origin, err := scope.projectDefinitionDraftOriginForWrite(ctx, current, input.Revision, input.BaseProjectRevision)
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	draft := ProjectDefinitionDraft{ProjectID: projectID, Revision: input.Revision + 1, BaseProjectRevision: current,
		RestoredFromRevision: origin, Configuration: input.Configuration}
	if err := scope.persistProjectDefinitionDraft(ctx, &draft); err != nil {
		return ProjectDefinitionDraft{}, err
	}
	if err := scope.addProjectDefinitionTemplateUpgrade(ctx, &draft); err != nil {
		return ProjectDefinitionDraft{}, err
	}
	return draft, tx.Commit()
}

func (scope configScope) projectDefinitionDraftOriginForWrite(ctx context.Context, current, expectedDraftRevision,
	expectedBaseRevision int64) (int64, error) {
	if current != expectedBaseRevision {
		return 0, staleProjectDefinitionBase()
	}
	var revision, origin int64
	err := scope.tx.QueryRowContext(ctx, `SELECT draft.revision,
		CASE WHEN EXISTS (SELECT 1 FROM project_config_revisions published
			WHERE (published.tenant_id, published.project_id, published.definition_draft_revision) = (draft.tenant_id, draft.project_id, draft.revision))
		THEN 0 ELSE COALESCE(draft.restored_from_revision, 0) END
		FROM project_definition_drafts draft WHERE (draft.tenant_id, draft.project_id) = ($1, $2)`, scope.args()...).Scan(&revision, &origin)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if revision != expectedDraftRevision {
		return 0, staleProjectDefinitionDraft()
	}
	return origin, nil
}

func (scope configScope) persistProjectDefinitionDraft(ctx context.Context, draft *ProjectDefinitionDraft) error {
	if err := scope.checkWorkItemTypeReuseClaims(ctx, draft.BaseProjectRevision, draft.Configuration); err != nil {
		return err
	}
	draft.Configuration.Revision = draft.Revision
	snapshot, err := json.Marshal(draft.Configuration)
	if err != nil {
		return err
	}
	if len(snapshot) > maxProjectDefinitionBytes {
		return invalid("project_definition_limit", "项目配置草稿超出 1 MiB 上限")
	}
	return scope.exec(ctx, `INSERT INTO project_definition_drafts
		(tenant_id, project_id, revision, base_project_revision, snapshot, restored_from_revision)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6::bigint, 0)) ON CONFLICT (tenant_id, project_id) DO UPDATE
		SET revision = excluded.revision, base_project_revision = excluded.base_project_revision, snapshot = excluded.snapshot,
			restored_from_revision = excluded.restored_from_revision`,
		draft.Revision, draft.BaseProjectRevision, string(snapshot), draft.RestoredFromRevision)
}

func (s *Store) PublishProjectDefinitionDraft(ctx context.Context, actor Principal, projectID string,
	input PublishProjectDefinitionDraftInput) (ProjectConfig, error) {
	ctx = s.withNotificationWriter(ctx)
	if input.Revision < 1 || input.BaseProjectRevision < 1 {
		return ProjectConfig{}, invalid("invalid_revision", "请提供项目配置及待发布草稿的修订号")
	}
	if input.AutoUpgradeUnfinished && input.PreviewHash == "" {
		return ProjectConfig{}, invalid("workflow_upgrade_preview_required", "自动升级工作项前请确认发布预览")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectConfig{}, err
	}
	defer tx.Rollback()
	authorization, err := recordAuthorizationContext(tx, actor, projectID, "project_definition.publish")
	if err != nil {
		return ProjectConfig{}, err
	}
	current, role, err := manageProjectConfiguration(ctx, authorization.Transaction(), actor, authorization.ProjectID(), true)
	if err != nil {
		return ProjectConfig{}, err
	}
	scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
	var publishedSnapshot []byte
	var publishedBase int64
	var publishedConfirmation string
	confirmation := projectDefinitionConfirmation(actor.MemberID, input.PreviewHash)
	var publishedAutoUpgrade bool
	err = tx.QueryRowContext(ctx, `SELECT c.revision - 1, COALESCE(c.preview_confirmation_digest, ''), c.snapshot,
		EXISTS (SELECT 1 FROM project_workflow_upgrade_jobs job WHERE (job.tenant_id,job.project_id,job.definition_revision)
			=(c.tenant_id,c.project_id,c.revision))
		FROM project_config_revisions c WHERE (c.tenant_id, c.project_id, c.definition_draft_revision) = ($1, $2, $3)`,
		scope.args(input.Revision)...).Scan(&publishedBase, &publishedConfirmation, &publishedSnapshot, &publishedAutoUpgrade)
	if err == nil {
		if publishedBase != input.BaseProjectRevision {
			return ProjectConfig{}, staleProjectDefinitionDraft()
		}
		if input.AutoUpgradeUnfinished != publishedAutoUpgrade || (input.PreviewHash != "" && confirmation != publishedConfirmation) {
			return ProjectConfig{}, staleProjectDefinitionPreview()
		}
		var previous ProjectConfig
		if err := json.Unmarshal(publishedSnapshot, &previous); err != nil {
			return ProjectConfig{}, err
		}
		return previous, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ProjectConfig{}, err
	}
	draft, err := scope.requireProjectDefinitionDraft(ctx, current, input.Revision, input.BaseProjectRevision)
	if err != nil {
		return ProjectConfig{}, err
	}
	next, err := scope.publishProjectDefinitionDraft(ctx, actor, role, draft, input, false)
	if err != nil {
		return ProjectConfig{}, err
	}
	return next, tx.Commit()
}

func (scope configScope) publishProjectDefinitionDraft(ctx context.Context, actor Principal, role string, draft ProjectDefinitionDraft,
	input PublishProjectDefinitionDraftInput, automaticTemplate bool) (ProjectConfig, error) {
	// Publication runs the same checks as the preview, so a blocked publication reports the
	// preview's first issue whether or not a preview was confirmed.
	preview := newProjectDefinitionPublishPreview(draft)
	plan, err := scope.planProjectDefinitionPublication(ctx, draft, preview, role)
	if err != nil {
		return ProjectConfig{}, err
	}
	if input.PreviewHash != "" && len(preview.Issues) == 0 {
		if err := scope.addWorkflowUpgradeCounts(ctx, actor, role, draft, plan, input.AutoUpgradeUnfinished, preview); err != nil {
			return ProjectConfig{}, err
		}
	}
	if err := preview.finalize(actor, draft.Configuration); err != nil {
		return ProjectConfig{}, err
	}
	if !preview.CanPublish {
		// An invalid draft reports its validation error; a valid draft that would break
		// current project content conflicts with it.
		if plan.invalid != nil {
			return ProjectConfig{}, plan.invalid
		}
		issue := preview.Issues[0]
		return ProjectConfig{}, conflict(issue.Code, issue.Message)
	}
	if automaticTemplate && plan.upgrade == nil {
		return ProjectConfig{}, staleProjectDefinitionDraft()
	}
	if plan.upgrade != nil && len(plan.upgrade.Conflicts) != 0 && (automaticTemplate || input.PreviewHash == "") {
		return ProjectConfig{}, conflict("template_upgrade_confirmation_required", "请核对模板升级草稿的冲突并确认预览后再发布")
	}
	if input.PreviewHash != "" && input.PreviewHash != preview.PreviewHash {
		return ProjectConfig{}, staleProjectDefinitionPreview()
	}
	if err := scope.persistProjectDefinition(ctx, actor, draft, plan, projectDefinitionConfirmation(actor.MemberID, input.PreviewHash)); err != nil {
		return ProjectConfig{}, err
	}
	if input.AutoUpgradeUnfinished {
		if err := scope.enqueueProjectWorkflowUpgrade(ctx, actor, plan.next.Revision, ""); err != nil {
			return ProjectConfig{}, err
		}
	}
	return plan.next, nil
}

func staleProjectDefinitionBase() error {
	return conflict("stale_config_revision", "项目配置已更新，请核对最新版本后重存草稿")
}

func staleProjectDefinitionDraft() error {
	return conflict("stale_project_definition_draft", "项目配置草稿已更新，请刷新后再保存或发布")
}

func (scope configScope) persistProjectDefinition(ctx context.Context, actor Principal, draft ProjectDefinitionDraft,
	plan projectDefinitionPublication, confirmation string) error {
	revision := plan.next.Revision
	publication := definitionPublication{draftRevision: draft.Revision, restoredFrom: draft.RestoredFromRevision, confirmation: confirmation}
	if plan.upgrade != nil {
		if err := scope.writeTemplateUpgradeViews(ctx, actor, plan.upgrade.Contents.views, plan.upgradePreviousViews, &draft.Configuration); err != nil {
			return err
		}
	}
	if err := scope.persist(ctx, plan.previous, plan.next, draft.Configuration, publication); err != nil {
		return err
	}
	if err := pruneProjectRoleDefaultBindings(ctx, scope.tx, scope.tenant, scope.project, plan.roleDefaultLimits); err != nil {
		return err
	}
	if err := scope.persistCrossSpaceFieldAdoption(ctx, actor, plan.crossSpaceFields); err != nil {
		return err
	}
	if err := scope.exec(ctx, `UPDATE project_definition_drafts SET base_project_revision = $3
		WHERE (tenant_id, project_id) = ($1, $2)`, revision); err != nil {
		return err
	}
	if err := wakeWorkItemTypeReusesAfterPublication(ctx, scope.tx, scope.tenant, scope.project, "", scope.reuseWriteID == ""); err != nil {
		return err
	}
	data := map[string]any{"revision": revision}
	if plan.upgrade != nil {
		if err := scope.finishProjectTemplateUpgrade(ctx, actor, draft.Revision, plan.upgrade, plan.upgradePreviousViews); err != nil {
			return err
		}
		data["templateId"], data["templateRevision"] = plan.upgrade.TemplateID, plan.upgrade.TemplateRevision
	}
	if draft.RestoredFromRevision > 0 {
		data["restoredFromRevision"] = draft.RestoredFromRevision
	}
	return appendEvent(ctx, scope.tx, actor, scope.project, "project.config_published",
		eventResource{Type: "project_config", ID: scope.project, Revision: revision}, data)
}

// checkProjectDefinitionLinkScope keeps every active cross-space relation of the project
// satisfiable: the new definition must still define its type and workflows.
func (scope configScope) checkProjectDefinitionLinkScope(ctx context.Context, definition ProjectDefinition) error {
	endpoints, err := queryRows(ctx, scope.tx, scanCrossSpaceRelation, `SELECT `+crossSpaceRelationColumns+`
		FROM cross_space_relations WHERE tenant_id = $1 AND state = 'active' AND (source_project_id = $2 OR target_project_id = $2)
		ORDER BY id`, scope.args()...)
	if err != nil {
		return err
	}
	types := indexBy(definition.Types, func(kind ProjectWorkItemType) string { return kind.ID })
	for _, relation := range endpoints {
		endpoint := relation.Source
		if endpoint.ProjectID != scope.project {
			endpoint = relation.Target
		}
		kind, ok := types[endpoint.TypeID]
		if !ok || slices.ContainsFunc(endpoint.WorkflowIDs, func(id string) bool { return !slices.Contains(kind.WorkflowIDs, id) }) {
			return conflict("project_definition_cross_space_endpoint_in_use", "新项目定义移除了跨空间关系「"+relation.Name+"」授权的类型或流程，请先解除该关系")
		}
	}
	return nil
}
