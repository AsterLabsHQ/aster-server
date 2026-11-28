package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type ProjectDefinitionDraft struct {
	ProjectID            string             `json:"projectId"`
	Revision             int64              `json:"revision"`
	BaseProjectRevision  int64              `json:"baseProjectRevision"`
	RestoredFromRevision int64              `json:"restoredFromRevision,omitempty"`
	Configuration        SpaceConfiguration `json:"configuration"`
}

type SaveProjectDefinitionDraftInput struct {
	Revision            int64              `json:"revision"`
	BaseProjectRevision int64              `json:"baseProjectRevision"`
	Configuration       SpaceConfiguration `json:"configuration"`
}

type PublishProjectDefinitionDraftInput struct {
	Revision            int64  `json:"revision"`
	BaseProjectRevision int64  `json:"baseProjectRevision"`
	PreviewHash         string `json:"previewHash,omitempty"`
}

func (s *Store) ProjectDefinitionDraft(ctx context.Context, actor Principal, projectID string) (ProjectDefinitionDraft, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	defer tx.Rollback()
	current, err := requireConfigAdmin(ctx, tx, actor, projectID, false)
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	draft, err := loadProjectDefinitionDraft(ctx, tx, actor.TenantID, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		draft.BaseProjectRevision = current
		draft.Configuration, err = seedProjectDefinitionDraft(ctx, tx, actor.TenantID, projectID, current)
	}
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	return draft, tx.Commit()
}

func seedProjectDefinitionDraft(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (SpaceConfiguration, error) {
	release, err := loadAdoptedSpaceRelease(ctx, tx, tenantID, projectID, revision)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	if release != nil {
		definition := release.Configuration
		definition.Revision = 0
		return definition, nil
	}
	legacy, err := readConfig(ctx, tx, tenantID, projectID, revision)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	return projectSpaceDraft(tenantID, projectID, legacy)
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
	if err := normalizeSpaceConfiguration(&input.Configuration); err != nil {
		return ProjectDefinitionDraft{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	defer tx.Rollback()
	current, err := requireConfigAdmin(ctx, tx, actor, projectID, true)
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
	return draft, tx.Commit()
}

func (scope configScope) projectDefinitionDraftOriginForWrite(ctx context.Context, current, expectedDraftRevision,
	expectedBaseRevision int64) (int64, error) {
	if current != expectedBaseRevision {
		return 0, staleProjectDefinitionBase()
	}
	var revision, origin int64
	err := scope.tx.QueryRowContext(ctx, `SELECT draft.revision,
		CASE WHEN EXISTS (SELECT 1 FROM project_definition_releases published
			WHERE (published.tenant_id, published.project_id, published.draft_revision) = (draft.tenant_id, draft.project_id, draft.revision))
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
	draft.Configuration.Revision = draft.Revision
	snapshot, err := json.Marshal(draft.Configuration)
	if err != nil {
		return err
	}
	if len(snapshot) > maxSpaceConfigurationBytes {
		return invalid("space_configuration_limit", "项目配置草稿超出 1 MiB 上限")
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
	if input.Revision < 1 || input.BaseProjectRevision < 1 {
		return ProjectConfig{}, invalid("invalid_revision", "请提供项目配置及待发布草稿的修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectConfig{}, err
	}
	defer tx.Rollback()
	current, err := requireConfigAdmin(ctx, tx, actor, projectID, true)
	if err != nil {
		return ProjectConfig{}, err
	}
	scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
	var publishedSnapshot []byte
	var publishedBase int64
	var publishedConfirmation string
	confirmation := projectDefinitionConfirmation(actor.MemberID, input.PreviewHash)
	err = tx.QueryRowContext(ctx, `SELECT p.base_project_revision, COALESCE(p.preview_confirmation_digest, ''), c.snapshot
		FROM project_definition_releases p JOIN project_config_revisions c
		ON (c.tenant_id, c.project_id, c.revision) = (p.tenant_id, p.project_id, p.revision)
		WHERE (p.tenant_id, p.project_id, p.draft_revision) = ($1, $2, $3)`, scope.args(input.Revision)...).
		Scan(&publishedBase, &publishedConfirmation, &publishedSnapshot)
	if err == nil {
		if publishedBase != input.BaseProjectRevision {
			return ProjectConfig{}, staleProjectDefinitionDraft()
		}
		if input.PreviewHash != "" && confirmation != publishedConfirmation {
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
	var preview *ProjectDefinitionPublishPreview
	if input.PreviewHash != "" {
		preview = newProjectDefinitionPublishPreview(draft)
	}
	plan, err := scope.planProjectDefinitionPublication(ctx, draft, preview)
	if err != nil {
		return ProjectConfig{}, err
	}
	if preview != nil {
		if err := preview.finalize(actor, draft.Configuration); err != nil {
			return ProjectConfig{}, err
		}
		if !preview.CanPublish || input.PreviewHash != preview.PreviewHash {
			return ProjectConfig{}, staleProjectDefinitionPreview()
		}
	}
	if err := scope.persistProjectDefinition(ctx, actor, draft, plan, confirmation); err != nil {
		return ProjectConfig{}, err
	}
	return plan.next, tx.Commit()
}

func staleProjectDefinitionBase() error {
	return conflict("stale_config_revision", "项目配置已更新，请核对最新版本后重存草稿")
}

func staleProjectDefinitionDraft() error {
	return conflict("stale_project_definition_draft", "项目配置草稿已更新，请刷新后再保存或发布")
}

func (scope configScope) persistProjectDefinition(ctx context.Context, actor Principal, draft ProjectDefinitionDraft,
	plan projectDefinitionPublication, confirmation string) error {
	snapshot, err := json.Marshal(draft.Configuration)
	if err != nil {
		return err
	}
	revision := plan.next.Revision
	if err := scope.exec(ctx, `INSERT INTO project_definition_releases
		(tenant_id, project_id, revision, draft_revision, base_project_revision, snapshot, preview_confirmation_digest, restored_from_revision)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8::bigint, 0))`, revision, draft.Revision, plan.previous.Revision,
		string(snapshot), confirmation, draft.RestoredFromRevision); err != nil {
		return err
	}
	if err := scope.persist(ctx, plan.previous, plan.next); err != nil {
		return err
	}
	if err := pruneProjectRoleDefaultBindings(ctx, scope.tx, scope.tenant, scope.project, plan.roleDefaultLimits); err != nil {
		return err
	}
	if err := (projectReleaseScope{configScope: scope}).persistCrossSpaceFieldAdoption(ctx, actor, plan.crossSpaceFields); err != nil {
		return err
	}
	if err := scope.exec(ctx, `UPDATE project_definition_drafts SET base_project_revision = $3
		WHERE (tenant_id, project_id) = ($1, $2)`, revision); err != nil {
		return err
	}
	data := map[string]int64{"revision": revision, "definitionProjectRevision": revision}
	if draft.RestoredFromRevision > 0 {
		data["restoredFromRevision"] = draft.RestoredFromRevision
	}
	return appendEvent(ctx, scope.tx, actor, scope.project, "project.config_published",
		eventResource{Type: "project_config", ID: scope.project, Revision: revision}, data)
}

func (scope configScope) checkProjectDefinitionLinkScope(ctx context.Context, spaceID string, definition SpaceConfiguration) error {
	var linked bool
	err := scope.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM project_cross_space_field_bindings binding JOIN cross_space_relations relation
			ON (relation.tenant_id, relation.id) = (binding.tenant_id, binding.relation_id)
		WHERE (binding.tenant_id, binding.project_id) = ($1, $2) AND $2 IS DISTINCT FROM
			(CASE WHEN relation.source_space_id = $3 THEN relation.source_project_id ELSE relation.target_project_id END)
		UNION ALL
		SELECT 1 FROM cross_space_record_links edge JOIN cross_space_relations relation
			ON (relation.tenant_id, relation.id) = (edge.tenant_id, edge.relation_id)
		WHERE edge.tenant_id = $1 AND relation.state = 'active'
			AND ((edge.source_project_id = $2 AND relation.source_project_id IS DISTINCT FROM $2)
				OR (edge.target_project_id = $2 AND relation.target_project_id IS DISTINCT FROM $2))
	)`, scope.args(spaceID)...).Scan(&linked)
	if err != nil {
		return err
	}
	if linked {
		return conflict("project_definition_cross_space_in_use", "当前跨空间关系或字段绑定使用其他定义来源，请先解除再切换")
	}
	endpoints, err := queryRows(ctx, scope.tx, scanCrossSpaceRelation, `SELECT `+crossSpaceRelationColumns+`
		FROM cross_space_relations WHERE tenant_id = $1 AND state = 'active' AND (source_project_id = $2 OR target_project_id = $2)
		ORDER BY id`, scope.args()...)
	if err != nil {
		return err
	}
	types := indexBy(definition.Types, func(kind SpaceType) string { return kind.ID })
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

func (scope configScope) checkProjectOwnedRelationDetachment(ctx context.Context, previous, next ProjectConfig) error {
	if previous.DefinitionSource == nil || previous.DefinitionSource.Kind != "project" ||
		(next.DefinitionSource != nil && next.DefinitionSource.Kind == "project") {
		return nil
	}
	var active bool
	err := scope.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM cross_space_relations
		WHERE tenant_id = $1 AND state = 'active' AND (source_project_id = $2 OR target_project_id = $2))`, scope.args()...).Scan(&active)
	if err == nil && active {
		return conflict("project_definition_cross_space_endpoint_in_use", "项目仍有以自有定义授权的跨空间关系，请先解除再切换定义来源")
	}
	return err
}
