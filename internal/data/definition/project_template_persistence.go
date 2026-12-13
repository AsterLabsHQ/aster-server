package definition

import (
	"context"
	"database/sql"
	"errors"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

type projectTemplateDraftState struct {
	definitionbiz.ProjectTemplateDraftSummary
	snapshot []byte
}

func (draft projectTemplateDraftState) preview(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor,
	contents *projectTemplateContents,
) (definitionbiz.ProjectTemplateDraft, error) {
	// Only direct administrators of an active source project can see its capture provenance.
	if draft.ProjectID != "" {
		visible, err := projectTemplateCaptureSourceVisible(ctx, tx, actor, draft.ProjectID)
		if err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		if !visible {
			draft.ProjectID, draft.SourceProjectConfigRevision = "", 0
		}
	}
	config, space, views := contents.preview(true)
	return definitionbiz.ProjectTemplateDraft{
		ProjectTemplateDraftSummary: draft.ProjectTemplateDraftSummary,
		Configuration:               config,
		Definition:                  space,
		SharedViews:                 views,
	}, nil
}

type storedProjectTemplateRelease struct {
	definitionbiz.ProjectTemplateRelease
	snapshot                    []byte
	sourceProjectID             string
	sourceProjectConfigRevision int64
}

func (stored storedProjectTemplateRelease) preview(includeRestricted bool) (definitionbiz.ProjectTemplateRelease, error) {
	contents, err := decodeProjectTemplateSnapshot(stored.snapshot)
	if err != nil {
		return definitionbiz.ProjectTemplateRelease{}, err
	}
	return stored.previewContents(&contents, includeRestricted), nil
}

func (stored storedProjectTemplateRelease) previewContents(contents *projectTemplateContents, includeRestricted bool) definitionbiz.ProjectTemplateRelease {
	release := stored.ProjectTemplateRelease
	release.Configuration, release.Definition, release.SharedViews = contents.preview(includeRestricted)
	return release
}

func (stored storedProjectTemplateRelease) addCaptureSource(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor,
	canManage bool, release *definitionbiz.ProjectTemplateRelease,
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

// Both the draft catalog and draft/release details require the same live source grant.
const projectTemplateCaptureSourceAdminSQL = `source_admin.role='admin'
	AND project_scope_is_active(source_admin.tenant_id,source_admin.project_id)`

func projectTemplateCaptureSourceVisible(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string) (bool, error) {
	var visible bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_members source_admin
		JOIN tenant_members member ON (member.tenant_id,member.id)=(source_admin.tenant_id,source_admin.member_id)
		WHERE (source_admin.tenant_id,source_admin.project_id,source_admin.member_id)=($1,$2,$3)
		AND `+projectTemplateCaptureSourceAdminSQL+` AND member.disabled_at IS NULL)`, actor.TenantID(), projectID, actor.MemberID()).Scan(&visible)
	return visible, err
}

const (
	projectTemplateRootQuery = `SELECT t.id, t.space_id, COALESCE(t.current_revision, 0), t.lifecycle_revision
		FROM project_templates t WHERE t.tenant_id = $1 AND t.deleted_at IS NULL AND ` + templateHomeActiveSQL + `
		AND (` + templateVisibleToMember + `) AND t.id = $3`
	projectTemplateRootLockQuery = projectTemplateRootQuery + ` FOR UPDATE OF t`
)

func loadProjectTemplateRoot(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, templateID string, edit, lock bool) (definitionbiz.Template, error) {
	if lock {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return definitionbiz.Template{}, err
		}
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return definitionbiz.Template{}, err
	}
	var root definitionbiz.Template
	var row *sql.Row
	if lock {
		row = tx.QueryRowContext(ctx, projectTemplateRootLockQuery, actor.TenantID(), actor.MemberID(), templateID)
	} else {
		row = tx.QueryRowContext(ctx, projectTemplateRootQuery, actor.TenantID(), actor.MemberID(), templateID)
	}
	err := row.Scan(&root.ID, &root.SpaceID, &root.Revision, &root.LifecycleRevision)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !edit && root.Revision == 0) {
		return definitionbiz.Template{}, missing("template_not_found", "模板不存在或无法访问")
	}
	if err != nil || !edit {
		return root, err
	}
	_, err = requireScopedSpaceAdmin(ctx, tx, actor, root.SpaceID, "project_template.manage", false)
	return root, err
}

func readProjectTemplateDraft(ctx context.Context, tx *sql.Tx, tenantID string, root definitionbiz.Template) (projectTemplateDraftState, error) {
	result := projectTemplateDraftState{
		ProjectTemplateDraftSummary: definitionbiz.ProjectTemplateDraftSummary{Template: root},
	}
	err := tx.QueryRowContext(ctx, `SELECT draft_revision, COALESCE(source_project_id, ''), COALESCE(source_project_config_revision, 0), name, description,
		snapshot FROM project_template_drafts WHERE tenant_id = $1 AND template_id = $2`, tenantID, root.ID).
		Scan(&result.DraftRevision, &result.ProjectID, &result.SourceProjectConfigRevision, &result.Name, &result.Description, &result.snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return projectTemplateDraftState{}, missing("template_draft_not_found", "模板草稿不存在或无法访问")
	}
	return result, err
}

func staleProjectTemplateDraft() error {
	return conflict("stale_template_draft", "模板草稿已更新，请重新加载后再修改或发布")
}

func insertProjectTemplateDraft(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, template definitionbiz.Template, contents projectTemplateContents, sourceProjectID string) (projectTemplateDraftState, error) {
	template.LifecycleRevision = 1
	snapshot, err := contents.snapshot()
	if err != nil {
		return projectTemplateDraftState{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_templates
		(tenant_id, id, name, description, created_by_member_id, snapshot, space_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		actor.TenantID(), template.ID, template.Name, template.Description, actor.MemberID(), string(snapshot), template.SpaceID); err != nil {
		return projectTemplateDraftState{}, err
	}
	draft := projectTemplateDraftState{
		ProjectTemplateDraftSummary: definitionbiz.ProjectTemplateDraftSummary{
			Template:                    template,
			DraftRevision:               1,
			ProjectID:                   sourceProjectID,
			SourceProjectConfigRevision: contents.sourceProjectConfigRevision,
		},
		snapshot: snapshot,
	}
	return draft, writeProjectTemplateDraft(ctx, tx, actor.TenantID(), draft)
}

func writeProjectTemplateDraft(ctx context.Context, tx *sql.Tx, tenantID string, draft projectTemplateDraftState) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO project_template_drafts
		(tenant_id, template_id, draft_revision, source_project_id, name, description, space_id, snapshot, source_project_config_revision)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, $7, $8, NULLIF($9::bigint, 0))
		ON CONFLICT (tenant_id, template_id) DO UPDATE SET draft_revision = excluded.draft_revision,
			source_project_id = excluded.source_project_id, name = excluded.name, description = excluded.description,
			snapshot = excluded.snapshot, source_project_config_revision = excluded.source_project_config_revision`,
		tenantID, draft.ID, draft.DraftRevision, draft.ProjectID, draft.Name, draft.Description, draft.SpaceID,
		string(draft.snapshot), draft.SourceProjectConfigRevision)
	return err
}

const projectTemplateReleaseColumns = `template_id, revision, COALESCE(draft_revision, 0), name, description,
	space_id, snapshot, published_at,
	COALESCE(source_project_id, ''), COALESCE(source_project_config_revision, 0), auto_upgrade_unfinished`

const projectTemplateReleaseQuery = `SELECT ` + projectTemplateReleaseColumns + ` FROM project_template_revisions
	WHERE tenant_id = $1 AND template_id = $2`

func scanProjectTemplateRelease(row scanner) (storedProjectTemplateRelease, error) {
	var release storedProjectTemplateRelease
	err := row.Scan(&release.ID, &release.Revision, &release.DraftRevision, &release.Name, &release.Description,
		&release.SpaceID, &release.snapshot, &release.PublishedAt,
		&release.sourceProjectID, &release.sourceProjectConfigRevision, &release.AutoUpgradeUnfinished)
	release.PublishedAt = release.PublishedAt.UTC()
	return release, err
}

func writeProjectTemplateRelease(ctx context.Context, tx *sql.Tx, tenantID string, draft projectTemplateDraftState, autoUpgradeUnfinished bool) (storedProjectTemplateRelease, error) {
	sourceProjectID := draft.ProjectID
	if draft.SourceProjectConfigRevision == 0 {
		sourceProjectID = ""
	}
	release, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, `INSERT INTO project_template_revisions
		(tenant_id, template_id, revision, draft_revision, name, description, space_id, snapshot,
		 source_project_id, source_project_config_revision, auto_upgrade_unfinished)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''), NULLIF($10::bigint, 0), $11)
		RETURNING `+projectTemplateReleaseColumns, tenantID, draft.ID, draft.Revision+1, draft.DraftRevision,
		draft.Name, draft.Description, draft.SpaceID, string(draft.snapshot), sourceProjectID, draft.SourceProjectConfigRevision, autoUpgradeUnfinished))
	if err != nil {
		return storedProjectTemplateRelease{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE project_templates SET current_revision = $3 WHERE tenant_id = $1 AND id = $2`, tenantID, draft.ID, release.Revision); err != nil {
		return storedProjectTemplateRelease{}, err
	}
	if err := wakeWorkItemTypeReusesAfterPublication(ctx, tx, tenantID, "", draft.ID, false); err != nil {
		return storedProjectTemplateRelease{}, err
	}
	release.LifecycleRevision = draft.LifecycleRevision
	return release, nil
}

func (s *Service) Templates(ctx context.Context, actor definitionbiz.Actor) ([]definitionbiz.Template, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.Template, error) {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return nil, err
		}
		result := builtinTemplates()
		rows, err := tx.QueryContext(ctx, `SELECT t.id, published.name, published.description, published.space_id, published.revision, t.lifecycle_revision
			FROM project_templates t JOIN project_template_revisions published
				ON (published.tenant_id, published.template_id, published.revision) = (t.tenant_id, t.id, t.current_revision)
			WHERE t.tenant_id = $1 AND t.deleted_at IS NULL AND `+templateHomeActiveSQL+` AND (`+templateVisibleToMember+`)
			ORDER BY t.created_at DESC, t.id`, actor.TenantID(), actor.MemberID())
		custom, err := querySpaceRows(rows, err, func(row scanner) (definitionbiz.Template, error) {
			var item definitionbiz.Template
			err := row.Scan(&item.ID, &item.Name, &item.Description, &item.SpaceID, &item.Revision, &item.LifecycleRevision)
			return item, err
		})
		if err != nil {
			return nil, err
		}
		return append(result, custom...), nil
	})
}

func (s *Service) TemplateReleases(ctx context.Context, actor definitionbiz.Actor, templateID string) ([]definitionbiz.Template, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.Template, error) {
		if builtin, ok := findBuiltinProjectTemplate(templateID); ok {
			if err := requireTenantMember(ctx, tx, actor); err != nil {
				return nil, err
			}
			return []definitionbiz.Template{builtin.metadata()}, nil
		}
		root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, false, false)
		if err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT template_id, name, description, space_id, revision
			FROM project_template_revisions WHERE tenant_id = $1 AND template_id = $2 ORDER BY revision DESC`, actor.TenantID(), templateID)
		return querySpaceRows(rows, err, func(row scanner) (definitionbiz.Template, error) {
			item := definitionbiz.Template{LifecycleRevision: root.LifecycleRevision}
			err := row.Scan(&item.ID, &item.Name, &item.Description, &item.SpaceID, &item.Revision)
			return item, err
		})
	})
}

func (s *Service) TemplateRelease(ctx context.Context, actor definitionbiz.Actor, templateID string, revision int64) (definitionbiz.ProjectTemplateRelease, error) {
	if revision < 1 {
		return definitionbiz.ProjectTemplateRelease{}, invalid("invalid_revision", "请提供有效的模板发布版本号")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectTemplateRelease, error) {
		if builtin, ok := findBuiltinProjectTemplate(templateID); ok {
			if err := requireTenantMember(ctx, tx, actor); err != nil {
				return definitionbiz.ProjectTemplateRelease{}, err
			}
			metadata := builtin.metadata()
			if revision != metadata.Revision {
				return definitionbiz.ProjectTemplateRelease{}, missing("template_release_not_found", "模板发布版本不存在或无法访问")
			}
			contents, err := builtin.contents()
			if err != nil {
				return definitionbiz.ProjectTemplateRelease{}, err
			}
			preview, definition, views := contents.preview(true)
			return definitionbiz.ProjectTemplateRelease{Template: metadata, Configuration: preview, Definition: definition, SharedViews: views}, nil
		}
		root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, false, false)
		if err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		space, err := spaceAccess(ctx, tx, actor, root.SpaceID, false)
		if err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		includeRestricted := space.Role == "admin"
		stored, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+` AND revision = $3`, actor.TenantID(), templateID, revision))
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.ProjectTemplateRelease{}, missing("template_release_not_found", "模板发布版本不存在或无法访问")
		}
		if err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		stored.LifecycleRevision = root.LifecycleRevision
		result, err := stored.preview(includeRestricted)
		if err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		if !includeRestricted {
			if err := filterTemplateReleaseMemberVisibility(ctx, tx, actor, root.SpaceID, &result); err != nil {
				return definitionbiz.ProjectTemplateRelease{}, err
			}
		}
		if err := stored.addCaptureSource(ctx, tx, actor, includeRestricted, &result); err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		return result, nil
	})
}
