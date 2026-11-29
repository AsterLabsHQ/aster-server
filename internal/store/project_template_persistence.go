package store

import (
	"context"
	"database/sql"
	"errors"
)

type projectTemplateDraftState struct {
	ProjectTemplateDraftSummary
	snapshot []byte
}

func (draft projectTemplateDraftState) preview(ctx context.Context, tx *sql.Tx, actor Principal,
	contents *projectTemplateContents,
) (ProjectTemplateDraft, error) {
	if draft.SpaceAuthored && draft.ProjectID != "" {
		visible, err := projectTemplateCaptureSourceVisible(ctx, tx, actor, draft.ProjectID)
		if err != nil {
			return ProjectTemplateDraft{}, err
		}
		if !visible {
			draft.ProjectID, draft.SourceProjectConfigRevision = "", 0
		}
	}
	config, space, views := contents.preview(true)
	return ProjectTemplateDraft{ProjectTemplateDraftSummary: draft.ProjectTemplateDraftSummary, Configuration: config, SpaceConfiguration: space, SharedViews: views}, nil
}

type storedProjectTemplateRelease struct {
	ProjectTemplateRelease
	snapshot                    []byte
	sourceProjectID             string
	sourceProjectConfigRevision int64
}

func (stored storedProjectTemplateRelease) preview(ctx context.Context, tx *sql.Tx, tenantID string, includeRestricted bool) (ProjectTemplateRelease, error) {
	contents, err := decodeProjectTemplateSnapshot(ctx, tx, tenantID, stored.SpaceID, stored.SpaceReleaseRevision, stored.snapshot)
	if err != nil {
		return ProjectTemplateRelease{}, err
	}
	return stored.previewContents(&contents, includeRestricted), nil
}

func (stored storedProjectTemplateRelease) previewContents(contents *projectTemplateContents, includeRestricted bool) ProjectTemplateRelease {
	release := stored.ProjectTemplateRelease
	release.Configuration, release.SpaceConfiguration, release.SharedViews = contents.preview(includeRestricted)
	return release
}

func (stored storedProjectTemplateRelease) addCaptureSource(ctx context.Context, tx *sql.Tx, actor Principal,
	canManage bool, release *ProjectTemplateRelease,
) error {
	if !canManage || stored.sourceProjectID == "" {
		return nil
	}
	visible, err := projectTemplateCaptureSourceVisible(ctx, tx, actor, stored.sourceProjectID)
	if err != nil || !visible {
		return err
	}
	release.SourceProjectID = stored.sourceProjectID
	release.SourceProjectConfigRevision = stored.sourceProjectConfigRevision
	return nil
}

func projectTemplateCaptureSourceVisible(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) (bool, error) {
	var visible bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_members source_admin
		JOIN tenant_members member ON (member.tenant_id,member.id)=(source_admin.tenant_id,source_admin.member_id)
		WHERE (source_admin.tenant_id,source_admin.project_id,source_admin.member_id)=($1,$2,$3)
		AND source_admin.role='admin' AND member.disabled_at IS NULL)`, actor.TenantID, projectID, actor.MemberID).Scan(&visible)
	return visible, err
}

type projectTemplateRoot struct {
	Template
	spaceAuthored bool
}

func loadProjectTemplateRoot(ctx context.Context, tx *sql.Tx, actor Principal, templateID string, edit, lock bool) (projectTemplateRoot, error) {
	if lock {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
			return projectTemplateRoot{}, err
		}
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return projectTemplateRoot{}, err
	}
	query := `SELECT t.id, COALESCE(t.space_id, ''), COALESCE(t.current_revision, 0), t.created_by_member_id, t.space_authored,
		t.snapshot ? 'definition', t.lifecycle_revision
		FROM project_templates t WHERE t.tenant_id = $1 AND t.deleted_at IS NULL AND ` + templateHomeActiveSQL + `
		AND (` + templateVisibleToMember + `) AND t.id = $3`
	if lock {
		query += ` FOR UPDATE OF t`
	}
	var root projectTemplateRoot
	var creator string
	err := tx.QueryRowContext(ctx, query, actor.TenantID, actor.MemberID, templateID).
		Scan(&root.ID, &root.SpaceID, &root.Revision, &creator, &root.spaceAuthored, &root.IndependentDefinitions, &root.LifecycleRevision)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !edit && root.Revision == 0) {
		return projectTemplateRoot{}, missing("template_not_found", "模板不存在或无法访问")
	}
	if err != nil || !edit {
		return root, err
	}
	if root.SpaceID != "" {
		_, err = requireSpaceAdmin(ctx, tx, actor, root.SpaceID, false)
	} else if creator != actor.MemberID {
		err = &Error{Code: "template_admin_required", Message: "需要模板创建者权限", Status: 403}
	}
	return root, err
}

func readProjectTemplateDraft(ctx context.Context, tx *sql.Tx, tenantID string, root projectTemplateRoot) (projectTemplateDraftState, error) {
	result := projectTemplateDraftState{
		ProjectTemplateDraftSummary: ProjectTemplateDraftSummary{Template: root.Template, SpaceAuthored: root.spaceAuthored},
	}
	err := tx.QueryRowContext(ctx, `SELECT draft_revision, COALESCE(source_project_id, ''), COALESCE(source_project_config_revision, 0), name, description,
		COALESCE(space_release_revision, 0), snapshot FROM project_template_drafts WHERE tenant_id = $1 AND template_id = $2`, tenantID, root.ID).
		Scan(&result.DraftRevision, &result.ProjectID, &result.SourceProjectConfigRevision, &result.Name, &result.Description,
			&result.SpaceReleaseRevision, &result.snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return projectTemplateDraftState{}, missing("template_draft_not_found", "模板草稿不存在或无法访问")
	}
	return result, err
}

func staleProjectTemplateDraft() error {
	return conflict("stale_template_draft", "模板草稿已更新，请重新加载后再修改或发布")
}

func insertProjectTemplateDraft(ctx context.Context, tx *sql.Tx, actor Principal, template Template, contents projectTemplateContents, sourceProjectID string, spaceAuthored bool) (projectTemplateDraftState, error) {
	template.LifecycleRevision = 1
	snapshot, err := contents.snapshot()
	if err != nil {
		return projectTemplateDraftState{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_templates
		(tenant_id, id, name, description, created_by_member_id, snapshot, space_id, space_release_revision, space_authored)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8::bigint, 0), $9)`,
		actor.TenantID, template.ID, template.Name, template.Description, actor.MemberID, string(snapshot), template.SpaceID, template.SpaceReleaseRevision, spaceAuthored); err != nil {
		return projectTemplateDraftState{}, err
	}
	draft := projectTemplateDraftState{
		ProjectTemplateDraftSummary: ProjectTemplateDraftSummary{Template: template, DraftRevision: 1, ProjectID: sourceProjectID,
			SourceProjectConfigRevision: contents.sourceProjectConfigRevision, SpaceAuthored: spaceAuthored},
		snapshot: snapshot,
	}
	return draft, writeProjectTemplateDraft(ctx, tx, actor.TenantID, draft)
}

func writeProjectTemplateDraft(ctx context.Context, tx *sql.Tx, tenantID string, draft projectTemplateDraftState) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO project_template_drafts
		(tenant_id, template_id, draft_revision, source_project_id, name, description, space_id, space_release_revision, snapshot,
		 source_project_config_revision)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, NULLIF($7, ''), NULLIF($8::bigint, 0), $9, NULLIF($10::bigint, 0))
		ON CONFLICT (tenant_id, template_id) DO UPDATE SET draft_revision = excluded.draft_revision,
			source_project_id = excluded.source_project_id, name = excluded.name, description = excluded.description,
			space_release_revision = excluded.space_release_revision, snapshot = excluded.snapshot,
			source_project_config_revision = excluded.source_project_config_revision`,
		tenantID, draft.ID, draft.DraftRevision, draft.ProjectID, draft.Name, draft.Description, draft.SpaceID, draft.SpaceReleaseRevision,
		string(draft.snapshot), draft.SourceProjectConfigRevision)
	return err
}

const projectTemplateReleaseColumns = `template_id, revision, COALESCE(draft_revision, 0), name, description,
	COALESCE(space_id, ''), COALESCE(space_release_revision, 0), snapshot ? 'definition', snapshot, published_at,
	COALESCE(source_project_id, ''), COALESCE(source_project_config_revision, 0)`

const projectTemplateReleaseQuery = `SELECT ` + projectTemplateReleaseColumns + ` FROM project_template_revisions
	WHERE tenant_id = $1 AND template_id = $2`

func scanProjectTemplateRelease(row scanner) (storedProjectTemplateRelease, error) {
	var release storedProjectTemplateRelease
	err := row.Scan(&release.ID, &release.Revision, &release.DraftRevision, &release.Name, &release.Description,
		&release.SpaceID, &release.SpaceReleaseRevision, &release.IndependentDefinitions, &release.snapshot, &release.PublishedAt,
		&release.sourceProjectID, &release.sourceProjectConfigRevision)
	release.PublishedAt = release.PublishedAt.UTC()
	return release, err
}

func writeProjectTemplateRelease(ctx context.Context, tx *sql.Tx, tenantID string, draft projectTemplateDraftState) (storedProjectTemplateRelease, error) {
	sourceProjectID := draft.ProjectID
	if draft.SourceProjectConfigRevision == 0 {
		sourceProjectID = ""
	}
	release, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, `INSERT INTO project_template_revisions
		(tenant_id, template_id, revision, draft_revision, name, description, space_id, space_release_revision, snapshot,
		 source_project_id, source_project_config_revision)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8::bigint, 0), $9, NULLIF($10, ''), NULLIF($11::bigint, 0))
		RETURNING `+projectTemplateReleaseColumns, tenantID, draft.ID, draft.Revision+1, draft.DraftRevision,
		draft.Name, draft.Description, draft.SpaceID, draft.SpaceReleaseRevision, string(draft.snapshot), sourceProjectID, draft.SourceProjectConfigRevision))
	if err != nil {
		return storedProjectTemplateRelease{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE project_templates SET current_revision = $3 WHERE tenant_id = $1 AND id = $2`, tenantID, draft.ID, release.Revision); err != nil {
		return storedProjectTemplateRelease{}, err
	}
	release.LifecycleRevision = draft.LifecycleRevision
	return release, nil
}

func (s *Store) TemplateReleases(ctx context.Context, actor Principal, templateID string) ([]Template, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if builtin, ok := findBuiltinProjectTemplate(templateID); ok {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return nil, err
		}
		return []Template{builtin.metadata()}, tx.Commit()
	}
	root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, false, false)
	if err != nil {
		return nil, err
	}
	items, err := queryRows(ctx, tx, func(row scanner) (Template, error) {
		item := Template{LifecycleRevision: root.LifecycleRevision}
		err := row.Scan(&item.ID, &item.Name, &item.Description, &item.SpaceID, &item.SpaceReleaseRevision, &item.Revision, &item.IndependentDefinitions)
		return item, err
	}, `SELECT template_id, name, description, COALESCE(space_id, ''), COALESCE(space_release_revision, 0), revision, snapshot ? 'definition'
		FROM project_template_revisions WHERE tenant_id = $1 AND template_id = $2 ORDER BY revision DESC`, actor.TenantID, templateID)
	if err != nil {
		return nil, err
	}
	return items, tx.Commit()
}

func (s *Store) TemplateRelease(ctx context.Context, actor Principal, templateID string, revision int64) (ProjectTemplateRelease, error) {
	if revision < 1 {
		return ProjectTemplateRelease{}, invalid("invalid_revision", "请提供有效的模板发布版本号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectTemplateRelease{}, err
	}
	defer tx.Rollback()
	if builtin, ok := findBuiltinProjectTemplate(templateID); ok {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return ProjectTemplateRelease{}, err
		}
		metadata := builtin.metadata()
		if revision != metadata.Revision {
			return ProjectTemplateRelease{}, missing("template_release_not_found", "模板发布版本不存在或无法访问")
		}
		config, err := normalizeConfig(builtin.projectConfig())
		if err != nil {
			return ProjectTemplateRelease{}, err
		}
		contents := projectTemplateContents{config: config}
		preview, _, views := contents.preview(true)
		return ProjectTemplateRelease{Template: metadata, Configuration: preview, SharedViews: views}, tx.Commit()
	}
	root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, false, false)
	if err != nil {
		return ProjectTemplateRelease{}, err
	}
	includeRestricted := root.SpaceID == ""
	canManageModules := false
	if root.SpaceID != "" {
		space, err := spaceAccess(ctx, tx, actor, root.SpaceID, false)
		if err != nil {
			return ProjectTemplateRelease{}, err
		}
		includeRestricted = space.Role == "admin"
		canManageModules = includeRestricted
	} else if err := tx.QueryRowContext(ctx, `SELECT created_by_member_id = $3 FROM project_templates WHERE tenant_id = $1 AND id = $2`,
		actor.TenantID, root.ID, actor.MemberID).Scan(&canManageModules); err != nil {
		return ProjectTemplateRelease{}, err
	}
	stored, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+` AND revision = $3`, actor.TenantID, templateID, revision))
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectTemplateRelease{}, missing("template_release_not_found", "模板发布版本不存在或无法访问")
	}
	if err != nil {
		return ProjectTemplateRelease{}, err
	}
	stored.LifecycleRevision = root.LifecycleRevision
	result, err := stored.preview(ctx, tx, actor.TenantID, includeRestricted)
	if err != nil {
		return ProjectTemplateRelease{}, err
	}
	scope := permissionGroupScope{spaceID: root.SpaceID}
	if !includeRestricted {
		groups, err := activePermissionGroupIDs(ctx, tx, actor, scope)
		if err != nil {
			return ProjectTemplateRelease{}, err
		}
		result.filterGroupRestrictedTypes(groups)
	}
	if !canManageModules {
		result.Configuration.Modules, err = filterModuleVisibility(ctx, tx, actor, scope, result.Configuration.Modules)
		if err != nil {
			return ProjectTemplateRelease{}, err
		}
	}
	if err := stored.addCaptureSource(ctx, tx, actor, canManageModules, &result); err != nil {
		return ProjectTemplateRelease{}, err
	}
	return result, tx.Commit()
}
