package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

const crossSpaceRelationColumns = `id, name, reverse_name,
	source_space_id, source_project_id, source_type_id, to_jsonb(source_workflow_ids),
	target_space_id, target_project_id, target_type_id, to_jsonb(target_workflow_ids),
	source_max, target_max, state, revision`

func (s *Service) ProjectDefinitionDraft(ctx context.Context, actor definitionbiz.Actor, projectID string) (definitionbiz.ProjectDefinitionDraft, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectDefinitionDraft, error) {
		current, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false)
		if err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		draft, err := loadProjectDefinitionDraft(ctx, tx, actor.TenantID(), projectID)
		if errors.Is(err, sql.ErrNoRows) {
			draft.BaseProjectRevision = current
			draft.Configuration, err = seedProjectDefinitionDraft(ctx, tx, actor.TenantID(), projectID, current)
		} else if err == nil {
			scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
			err = scope.addProjectDefinitionTemplateUpgrade(ctx, &draft)
		}
		if err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		return draft, nil
	})
}

// loadProjectDefinition returns the definition a project configuration revision runs on. Every
// revision stores its own copy: the project owns its definition and nothing upstream changes it.
func loadProjectDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (definitionbiz.ProjectDefinition, error) {
	var definition definitionbiz.ProjectDefinition
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)`, tenantID, projectID, revision).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return definition, missing("project_config_not_found", "项目配置版本不存在或无法访问")
	}
	if err != nil {
		return definition, err
	}
	if err := json.Unmarshal(snapshot, &definition); err != nil {
		return definition, err
	}
	definition.Revision = revision
	return definition, nil
}

// seedProjectDefinitionDraft starts a draft from the definition the project currently runs on.
func seedProjectDefinitionDraft(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (definitionbiz.ProjectDefinition, error) {
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
	definition.Revision = 0
	return definition, err
}

func loadProjectDefinitionDraft(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (definitionbiz.ProjectDefinitionDraft, error) {
	draft := definitionbiz.ProjectDefinitionDraft{ProjectID: projectID}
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

func (s *Service) SaveProjectDefinitionDraft(ctx context.Context, actor definitionbiz.Actor, projectID string,
	input definitionbiz.SaveProjectDefinitionDraftInput,
) (definitionbiz.ProjectDefinitionDraft, error) {
	if input.Revision < 0 || input.BaseProjectRevision < 1 {
		return definitionbiz.ProjectDefinitionDraft{}, invalid("invalid_revision", "请提供项目配置及草稿的修订号")
	}
	if err := configengine.NormalizeProjectDefinition(&input.Configuration); err != nil {
		return definitionbiz.ProjectDefinitionDraft{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectDefinitionDraft, error) {
		current, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, true)
		if err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
		origin, err := scope.projectDefinitionDraftOriginForWrite(ctx, current, input.Revision, input.BaseProjectRevision)
		if err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		draft := definitionbiz.ProjectDefinitionDraft{
			ProjectID:            projectID,
			Revision:             input.Revision + 1,
			BaseProjectRevision:  current,
			RestoredFromRevision: origin,
			Configuration:        input.Configuration,
		}
		if err := scope.persistProjectDefinitionDraft(ctx, &draft); err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		if err := scope.addProjectDefinitionTemplateUpgrade(ctx, &draft); err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		return draft, nil
	})
}

func (scope configScope) projectDefinitionDraftOriginForWrite(ctx context.Context, current, expectedDraftRevision,
	expectedBaseRevision int64,
) (int64, error) {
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

func (scope configScope) persistProjectDefinitionDraft(ctx context.Context, draft *definitionbiz.ProjectDefinitionDraft) error {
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
	_, err = scope.tx.ExecContext(ctx, `INSERT INTO project_definition_drafts
		(tenant_id, project_id, revision, base_project_revision, snapshot, restored_from_revision)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6::bigint, 0)) ON CONFLICT (tenant_id, project_id) DO UPDATE
		SET revision = excluded.revision, base_project_revision = excluded.base_project_revision, snapshot = excluded.snapshot,
			restored_from_revision = excluded.restored_from_revision`,
		scope.args(draft.Revision, draft.BaseProjectRevision, string(snapshot), draft.RestoredFromRevision)...)
	return err
}

func (s *Service) PublishProjectDefinitionDraft(ctx context.Context, actor definitionbiz.Actor, projectID string,
	input definitionbiz.PublishProjectDefinitionDraftInput,
) (definitionbiz.ProjectConfig, error) {
	if input.Revision < 1 || input.BaseProjectRevision < 1 {
		return definitionbiz.ProjectConfig{}, invalid("invalid_revision", "请提供项目配置及待发布草稿的修订号")
	}
	if input.AutoUpgradeUnfinished && input.PreviewHash == "" {
		return definitionbiz.ProjectConfig{}, invalid("workflow_upgrade_preview_required", "自动升级工作项前请确认发布预览")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectConfig, error) {
		authorization, err := projectAuthorizationContext(tx, actor, projectID, "project_definition.publish")
		if err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		current, role, err := manageProjectConfiguration(ctx, authorization.Transaction(), actor, authorization.ProjectID(), true)
		if err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
		var publishedSnapshot []byte
		var publishedBase int64
		var publishedConfirmation string
		confirmation := projectDefinitionConfirmation(actor.MemberID(), input.PreviewHash)
		var publishedAutoUpgrade bool
		err = tx.QueryRowContext(ctx, `SELECT c.revision - 1, COALESCE(c.preview_confirmation_digest, ''), c.snapshot,
			EXISTS (SELECT 1 FROM project_workflow_upgrade_jobs job WHERE (job.tenant_id,job.project_id,job.definition_revision)
				=(c.tenant_id,c.project_id,c.revision))
			FROM project_config_revisions c WHERE (c.tenant_id, c.project_id, c.definition_draft_revision) = ($1, $2, $3)`,
			scope.args(input.Revision)...).Scan(&publishedBase, &publishedConfirmation, &publishedSnapshot, &publishedAutoUpgrade)
		if err == nil {
			if publishedBase != input.BaseProjectRevision {
				return definitionbiz.ProjectConfig{}, staleProjectDefinitionDraft()
			}
			if input.AutoUpgradeUnfinished != publishedAutoUpgrade || (input.PreviewHash != "" && confirmation != publishedConfirmation) {
				return definitionbiz.ProjectConfig{}, staleProjectDefinitionPreview()
			}
			var previous definitionbiz.ProjectConfig
			if err := json.Unmarshal(publishedSnapshot, &previous); err != nil {
				return definitionbiz.ProjectConfig{}, err
			}
			return previous, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.ProjectConfig{}, err
		}
		draft, err := scope.requireProjectDefinitionDraft(ctx, current, input.Revision, input.BaseProjectRevision)
		if err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		return scope.publishProjectDefinitionDraft(ctx, actor, role, draft, input, false)
	})
}

func (scope configScope) publishProjectDefinitionDraft(ctx context.Context, actor definitionbiz.Actor, role string, draft definitionbiz.ProjectDefinitionDraft,
	input definitionbiz.PublishProjectDefinitionDraftInput, automaticTemplate bool,
) (definitionbiz.ProjectConfig, error) {
	// Publication runs the same checks as the preview, so a blocked publication reports the
	// preview's first issue whether or not a preview was confirmed.
	preview := newProjectDefinitionPublishPreview(draft)
	plan, err := scope.planProjectDefinitionPublication(ctx, draft, preview, role)
	if err != nil {
		return definitionbiz.ProjectConfig{}, err
	}
	if input.PreviewHash != "" && len(preview.Issues) == 0 {
		if err := scope.addWorkflowUpgradeCounts(ctx, actor, role, draft, plan, input.AutoUpgradeUnfinished, preview); err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
	}
	if err := finalizeProjectDefinitionPreview(preview, actor, draft.Configuration); err != nil {
		return definitionbiz.ProjectConfig{}, err
	}
	if !preview.CanPublish {
		// An invalid draft reports its validation error; a valid draft that would break
		// current project content conflicts with it.
		if plan.invalid != nil {
			return definitionbiz.ProjectConfig{}, plan.invalid
		}
		issue := preview.Issues[0]
		return definitionbiz.ProjectConfig{}, conflict(issue.Code, issue.Message)
	}
	if automaticTemplate && plan.upgrade == nil {
		return definitionbiz.ProjectConfig{}, staleProjectDefinitionDraft()
	}
	if plan.upgrade != nil && len(plan.upgrade.Conflicts) != 0 && (automaticTemplate || input.PreviewHash == "") {
		return definitionbiz.ProjectConfig{}, conflict("template_upgrade_confirmation_required", "请核对模板升级草稿的冲突并确认预览后再发布")
	}
	if input.PreviewHash != "" && input.PreviewHash != preview.PreviewHash {
		return definitionbiz.ProjectConfig{}, staleProjectDefinitionPreview()
	}
	if err := scope.persistProjectDefinition(ctx, actor, draft, plan, projectDefinitionConfirmation(actor.MemberID(), input.PreviewHash)); err != nil {
		return definitionbiz.ProjectConfig{}, err
	}
	if input.AutoUpgradeUnfinished {
		if err := scope.enqueueProjectWorkflowUpgrade(ctx, actor, plan.next.Revision, ""); err != nil {
			return definitionbiz.ProjectConfig{}, err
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

func (scope configScope) persistProjectDefinition(ctx context.Context, actor definitionbiz.Actor, draft definitionbiz.ProjectDefinitionDraft,
	plan projectDefinitionPublication, confirmation string,
) error {
	roleDefaults, err := scope.service.requireRoleDefaults()
	if err != nil {
		return err
	}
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
	if err := roleDefaults.PruneBindings(ctx, scope.tx, scope.tenant, scope.project, plan.roleDefaultLimits); err != nil {
		return err
	}
	if err := scope.persistCrossSpaceFieldAdoption(ctx, actor, plan.crossSpaceFields); err != nil {
		return err
	}
	if _, err := scope.tx.ExecContext(ctx, `UPDATE project_definition_drafts SET base_project_revision = $3
		WHERE (tenant_id, project_id) = ($1, $2)`, scope.args(revision)...); err != nil {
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
	return scope.service.appendProjectEvent(ctx, scope.tx, actor, scope.project, "project.config_published",
		eventResource{Type: "project_config", ID: scope.project, Revision: revision}, data)
}

// checkProjectDefinitionLinkScope keeps every active cross-space relation of the project
// satisfiable: the new definition must still define its type and workflows.
func (scope configScope) checkProjectDefinitionLinkScope(ctx context.Context, definition definitionbiz.ProjectDefinition) error {
	rows, err := scope.tx.QueryContext(ctx, `SELECT `+crossSpaceRelationColumns+`
		FROM cross_space_relations WHERE tenant_id = $1 AND state = 'active' AND (source_project_id = $2 OR target_project_id = $2)
		ORDER BY id`, scope.args()...)
	endpoints, err := querySpaceRows(rows, err, func(row scanner) (crossspacemodel.CrossSpaceRelation, error) {
		return crossspacemodel.ScanRelation(row)
	})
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

type crossSpaceFieldAdoption struct {
	PreviousRevision int64
	Retained         []crossspacemodel.ProjectCrossSpaceFieldBinding
	Removed          bool
}

func loadCrossSpaceRelation(ctx context.Context, tx *sql.Tx, tenantID, relationID string) (crossspacemodel.CrossSpaceRelation, error) {
	relation, err := crossspacemodel.ScanRelation(tx.QueryRowContext(ctx,
		`SELECT `+crossSpaceRelationColumns+` FROM cross_space_relations WHERE tenant_id = $1 AND id = $2`,
		tenantID, relationID))
	if errors.Is(err, sql.ErrNoRows) {
		return crossspacemodel.CrossSpaceRelation{}, missing("cross_space_relation_not_found", "跨空间关系不存在或无法访问")
	}
	return relation, err
}

func loadCrossSpaceFieldBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (crossspacemodel.ProjectCrossSpaceFieldBindings, error) {
	result := crossspacemodel.ProjectCrossSpaceFieldBindings{
		Fields:  []crossspacemodel.ProjectCrossSpaceField{},
		Options: []crossspacemodel.ProjectCrossSpaceFieldBindingOption{},
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_cross_space_field_binding_revisions
		WHERE tenant_id = $1 AND project_id = $2), 0)`, tenantID, projectID).Scan(&result.Revision); err != nil {
		return crossspacemodel.ProjectCrossSpaceFieldBindings{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT type_id, field_id, relation_id, candidate_scope FROM project_cross_space_field_bindings
		WHERE tenant_id = $1 AND project_id = $2 ORDER BY type_id COLLATE "C", field_id COLLATE "C"`, tenantID, projectID)
	bindings, err := querySpaceRows(rows, err, func(row scanner) (crossspacemodel.ProjectCrossSpaceFieldBinding, error) {
		var binding crossspacemodel.ProjectCrossSpaceFieldBinding
		var scope []byte
		if err := row.Scan(&binding.TypeID, &binding.FieldID, &binding.RelationID, &scope); err != nil {
			return binding, err
		}
		if len(scope) != 0 {
			if err := json.Unmarshal(scope, &binding.CandidateScope); err != nil {
				return binding, err
			}
		}
		return binding, nil
	})
	result.Bindings = bindings
	return result, err
}

// planCrossSpaceFieldAdoption keeps the project's cross-space field bindings that the new
// definition still supports and drops those whose field it removed.
func (scope configScope) planCrossSpaceFieldAdoption(ctx context.Context, target definitionbiz.ProjectDefinition) (*crossSpaceFieldAdoption, error) {
	current, err := loadCrossSpaceFieldBindings(ctx, scope.tx, scope.tenant, scope.project)
	if err != nil || len(current.Bindings) == 0 {
		return nil, err
	}
	plan := &crossSpaceFieldAdoption{PreviousRevision: current.Revision, Retained: []crossspacemodel.ProjectCrossSpaceFieldBinding{}}
	types := indexBy(target.Types, func(kind ProjectWorkItemType) string { return kind.ID })
	for _, binding := range current.Bindings {
		kind := types[binding.TypeID]
		i := slices.IndexFunc(kind.CrossSpaceFields, func(field ProjectCrossSpaceFieldDefinition) bool { return field.ID == binding.FieldID })
		if i < 0 {
			plan.Removed = true
			continue
		}
		field := kind.CrossSpaceFields[i]
		relation, err := loadCrossSpaceRelation(ctx, scope.tx, scope.tenant, binding.RelationID)
		if err != nil {
			return nil, err
		}
		if _, ok := crossspacemodel.FieldBindingOption(scope.project, kind.ID, kind.WorkflowIDs, field, relation); !ok {
			return nil, conflict("cross_space_field_binding_incompatible", "目标版本中的跨空间字段「"+field.Name+"」与当前映射不兼容，请先调整映射")
		}
		plan.Retained = append(plan.Retained, binding)
	}
	return plan, nil
}

func (scope configScope) persistCrossSpaceFieldAdoption(ctx context.Context, actor definitionbiz.Actor, plan *crossSpaceFieldAdoption) error {
	if plan == nil || !plan.Removed {
		return nil
	}
	write := scope.service.crossSpaceHooks.Writer.ReplaceFieldBindings
	if write == nil {
		write = crossspacetx.HooksFrom(ctx).Writer.ReplaceFieldBindings
	}
	if write == nil {
		return errMissingCrossSpaceWriter
	}
	return write(ctx, scope.tx, crossSpaceActor(actor), scope.project, crossspacemodel.ProjectCrossSpaceFieldBindings{
		Revision: plan.PreviousRevision + 1,
		Bindings: plan.Retained,
	})
}
