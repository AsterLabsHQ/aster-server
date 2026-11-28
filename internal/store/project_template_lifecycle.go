package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

func (s *Store) CreateTemplate(ctx context.Context, actor Principal, input CreateTemplateInput) (Template, error) {
	if err := normalizeProjectTemplateTitle(&input.Name, &input.Description); err != nil {
		return Template{}, err
	}
	if err := validateProjectTemplateCaptureHash(input.ProjectID, input.CapturePreviewHash); err != nil {
		return Template{}, err
	}
	spaceAuthored := input.ProjectID == ""
	derived := input.SourceTemplateID != "" || input.SourceTemplateRevision != 0
	if derived {
		if !configIdentifier.MatchString(input.SourceTemplateID) || input.SourceTemplateRevision < 1 ||
			!spaceAuthored || input.SpaceReleaseRevision != 0 || !input.DraftOnly {
			return Template{}, invalid("invalid_template_source", "从模板派生须指定当前空间的来源模板和发布版本，并先创建草稿")
		}
		input.IndependentDefinitions = true
	}
	if input.IndependentDefinitions && !input.DraftOnly {
		return Template{}, invalid("invalid_template_source", "独立配置模板须在空间内先创建草稿")
	}
	if spaceAuthored && (!configIdentifier.MatchString(input.SpaceID) || input.SpaceReleaseRevision < 0 ||
		(input.SpaceReleaseRevision == 0 && !input.IndependentDefinitions)) ||
		!spaceAuthored && (input.SpaceID != "" || input.SpaceReleaseRevision != 0) {
		return Template{}, invalid("invalid_template_source", "请选择来源项目或空间，使用共享定义时须指定空间配置版本")
	}
	if !spaceAuthored && !configIdentifier.MatchString(input.ProjectID) {
		return Template{}, invalid("invalid_project", "请选择有效的来源项目")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Template{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return Template{}, err
	}
	var template Template
	var contents projectTemplateContents
	if spaceAuthored {
		if _, err := requireSpaceAdmin(ctx, tx, actor, input.SpaceID, true); err != nil {
			return Template{}, err
		}
		if derived {
			contents, err = deriveProjectTemplateContents(ctx, tx, actor.TenantID, input)
			if err != nil {
				return Template{}, err
			}
		} else {
			var release SpaceRelease
			if input.SpaceReleaseRevision > 0 {
				release, err = loadScopedSpaceRelease(ctx, tx, actor.TenantID, input.SpaceID, input.SpaceReleaseRevision)
				if err != nil {
					return Template{}, err
				}
			}
			if input.IndependentDefinitions {
				definition := release.Configuration
				definition.Revision = 1
				definition.initializeLists()
				release = SpaceRelease{Configuration: definition}
			}
			contents = projectTemplateContents{config: materializeProjectRelease(release), release: &release, independent: input.IndependentDefinitions}
			if err := contents.validate(); err != nil {
				return Template{}, err
			}
		}
		template.SpaceID, template.SpaceReleaseRevision = input.SpaceID, contents.release.Revision
		template.IndependentDefinitions = contents.independent
	} else {
		template, contents, err = captureProjectTemplate(ctx, tx, actor, input.ProjectID, true, input.IndependentDefinitions)
		if err != nil {
			return Template{}, err
		}
		if err := checkProjectTemplateCaptureHash(actor, input.ProjectID, template, contents, input.CapturePreviewHash); err != nil {
			return Template{}, err
		}
		if !input.DraftOnly {
			if contents.independent {
				err = contents.validateForPublication(ctx, tx, actor.TenantID, template.SpaceID)
			} else {
				err = contents.validateAutomationPresets()
				if err == nil {
					err = validateModuleVisibilityGroups(ctx, tx, actor.TenantID, template.SpaceID, contents.config.Modules)
				}
			}
			if err != nil {
				return Template{}, err
			}
		}
	}
	template.ID, template.Name, template.Description = uuid.NewString(), input.Name, input.Description
	draft, err := insertProjectTemplateDraft(ctx, tx, actor, template, contents, input.ProjectID, spaceAuthored || input.IndependentDefinitions)
	if err != nil {
		return Template{}, err
	}
	template = draft.Template
	if derived {
		data := projectTemplateEventData(template)
		data["sourceTemplateId"], data["sourceTemplateRevision"] = input.SourceTemplateID, input.SourceTemplateRevision
		data["draftRevision"] = draft.DraftRevision
		if err := appendSpaceConfigEvent(ctx, tx, actor, input.SpaceID, "space.project_template_draft_derived",
			eventResource{Type: "project_template", ID: template.ID, Revision: draft.DraftRevision},
			nil, time.Now().UTC(), data, data); err != nil {
			return Template{}, err
		}
	}
	if !input.DraftOnly {
		release, err := writeProjectTemplateRelease(ctx, tx, actor.TenantID, draft)
		if err != nil {
			return Template{}, err
		}
		template = release.Template
		if spaceAuthored {
			if err := appendSpaceProjectTemplatePublished(ctx, tx, actor, release.ProjectTemplateRelease); err != nil {
				return Template{}, err
			}
		} else {
			data := projectTemplateEventData(template)
			data["configRevision"] = contents.config.Revision
			if err := appendEvent(ctx, tx, actor, input.ProjectID, "project.template_created",
				eventResource{Type: "project_template", ID: template.ID, Revision: template.Revision}, data); err != nil {
				return Template{}, err
			}
		}
	}
	return template, tx.Commit()
}

func deriveProjectTemplateContents(ctx context.Context, tx *sql.Tx, tenantID string, input CreateTemplateInput) (projectTemplateContents, error) {
	// The caller holds the target space admin lock. Only a release belonging to
	// that same space and tenant may supply the unfiltered authoring snapshot.
	source, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+` AND revision = $3 AND space_id = $4
		AND EXISTS (SELECT 1 FROM project_templates WHERE (tenant_id, id) = ($1, $2) AND deleted_at IS NULL)`,
		tenantID, input.SourceTemplateID, input.SourceTemplateRevision, input.SpaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return projectTemplateContents{}, missing("template_release_not_found", "模板发布版本不存在或无法访问")
	}
	if err != nil {
		return projectTemplateContents{}, err
	}
	contents, err := decodeProjectTemplateSnapshot(ctx, tx, tenantID, source.SpaceID, source.SpaceReleaseRevision, source.snapshot)
	if err != nil {
		return projectTemplateContents{}, err
	}
	definition := contents.release.Configuration
	definition.Revision = 1
	definition.initializeLists()
	contents.release = &SpaceRelease{Configuration: definition}
	contents.config.SpaceReleaseRevision = 0
	contents.config.DefinitionSource = nil
	contents.independent = true
	return contents, nil
}

func captureProjectTemplate(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, write, independent bool) (Template, projectTemplateContents, error) {
	revision, err := requireConfigAdmin(ctx, tx, actor, projectID, write)
	if err != nil {
		return Template{}, projectTemplateContents{}, err
	}
	if independent && revision == 0 {
		return Template{}, projectTemplateContents{}, conflict("project_unpublished", "项目配置尚未发布")
	}
	config, err := readConfig(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return Template{}, projectTemplateContents{}, err
	}
	template := Template{SpaceReleaseRevision: config.SpaceReleaseRevision}
	var release *SpaceRelease
	managed := config.managedDefinitions()
	if managed || independent {
		if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE tenant_id = $1 AND id = $2`,
			actor.TenantID, projectID).Scan(&template.SpaceID); err != nil {
			return Template{}, projectTemplateContents{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, template.SpaceID, write); err != nil {
			return Template{}, projectTemplateContents{}, err
		}
	}
	if managed {
		published, err := loadAdoptedSpaceRelease(ctx, tx, actor.TenantID, projectID, revision)
		if err != nil {
			return Template{}, projectTemplateContents{}, err
		}
		if published == nil {
			return Template{}, projectTemplateContents{}, conflict("template_source_definition_missing", "来源项目当前的配置定义不可用")
		}
		release = published
		template.IndependentDefinitions = config.DefinitionSource != nil || published.hasProjectGroupMappings
		if template.IndependentDefinitions {
			definition := published.Configuration
			definition.Revision = 1
			release = &SpaceRelease{Configuration: definition}
			template.SpaceReleaseRevision, config.SpaceReleaseRevision = 0, 0
			config.DefinitionSource = nil
		}
	}
	config.AutomationTemplates, err = captureProjectAutomationTemplates(ctx, tx, actor.TenantID, projectID, config, release)
	if err != nil {
		return Template{}, projectTemplateContents{}, err
	}
	views, err := snapshotSharedViews(ctx, tx, actor.TenantID, projectID, config, release)
	if err != nil {
		return Template{}, projectTemplateContents{}, err
	}
	portable := indexBy(views, func(view ProjectTemplateSharedView) string { return view.SourceID })
	for i := range config.Modules {
		if _, exists := portable[config.Modules[i].DefaultViewID]; !exists {
			config.Modules[i].DefaultViewID = ""
		}
	}
	contents := projectTemplateContents{config: config, views: views, release: release, independent: template.IndependentDefinitions,
		sourceProjectConfigRevision: revision}
	if independent && !template.IndependentDefinitions {
		if err := promoteProjectTemplateCapture(ctx, tx, actor.TenantID, projectID, &template, &contents); err != nil {
			return Template{}, projectTemplateContents{}, err
		}
	}
	return template, contents, nil
}

func (s *Store) TemplateDrafts(ctx context.Context, actor Principal) ([]ProjectTemplateDraftSummary, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return nil, err
	}
	items, err := queryRows(ctx, tx, func(row scanner) (ProjectTemplateDraftSummary, error) {
		var summary ProjectTemplateDraftSummary
		err := row.Scan(&summary.ID, &summary.Name, &summary.Description, &summary.SpaceID, &summary.SpaceReleaseRevision,
			&summary.Revision, &summary.DraftRevision, &summary.ProjectID, &summary.SourceProjectConfigRevision, &summary.SpaceAuthored,
			&summary.IndependentDefinitions, &summary.LifecycleRevision)
		return summary, err
	}, `SELECT t.id, d.name, d.description, COALESCE(d.space_id, ''), COALESCE(d.space_release_revision, 0),
		COALESCE(t.current_revision, 0), d.draft_revision,
		CASE WHEN NOT t.space_authored OR source_admin.member_id IS NOT NULL THEN COALESCE(d.source_project_id,'') ELSE '' END,
		CASE WHEN NOT t.space_authored OR source_admin.member_id IS NOT NULL THEN COALESCE(d.source_project_config_revision,0) ELSE 0 END,
		t.space_authored, d.snapshot ? 'definition', t.lifecycle_revision
		FROM project_template_drafts d JOIN project_templates t ON (t.tenant_id, t.id) = (d.tenant_id, d.template_id)
		LEFT JOIN project_members source_admin ON (source_admin.tenant_id,source_admin.project_id,source_admin.member_id)=
			(d.tenant_id,d.source_project_id,$2) AND source_admin.role='admin'
		WHERE t.tenant_id = $1 AND t.deleted_at IS NULL AND `+templateHomeActiveSQL+` AND (`+templateManageableToMember+`)
		ORDER BY t.created_at DESC, t.id`, actor.TenantID, actor.MemberID)
	if err != nil {
		return nil, err
	}
	return items, tx.Commit()
}

func (s *Store) TemplateDraft(ctx context.Context, actor Principal, templateID string) (ProjectTemplateDraft, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	defer tx.Rollback()
	root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, false)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	draft, err := readProjectTemplateDraft(ctx, tx, actor.TenantID, root)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	contents, err := decodeProjectTemplateSnapshot(ctx, tx, actor.TenantID, draft.SpaceID, draft.SpaceReleaseRevision, draft.snapshot)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	result, err := draft.preview(ctx, tx, actor, &contents)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	return result, tx.Commit()
}

func (s *Store) SaveTemplateDraft(ctx context.Context, actor Principal, templateID string, input SaveProjectTemplateDraftInput) (ProjectTemplateDraft, error) {
	if input.DraftRevision < 1 {
		return ProjectTemplateDraft{}, invalid("invalid_revision", "请提供模板草稿的当前修订号")
	}
	if err := normalizeProjectTemplateTitle(&input.Name, &input.Description); err != nil {
		return ProjectTemplateDraft{}, err
	}
	if input.ProjectID != "" && !configIdentifier.MatchString(input.ProjectID) {
		return ProjectTemplateDraft{}, invalid("invalid_project", "请选择有效的来源项目")
	}
	if err := validateProjectTemplateCaptureHash(input.ProjectID, input.CapturePreviewHash); err != nil {
		return ProjectTemplateDraft{}, err
	}
	if input.SpaceReleaseRevision != nil && (*input.SpaceReleaseRevision < 1 || input.ProjectID != "") {
		return ProjectTemplateDraft{}, invalid("invalid_template_source", "切换空间配置版本时须指定有效版本，且不能同时指定来源项目")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	defer tx.Rollback()
	root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, true)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	draft, err := readProjectTemplateDraft(ctx, tx, actor.TenantID, root)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	if input.DraftRevision != draft.DraftRevision {
		return ProjectTemplateDraft{}, staleProjectTemplateDraft()
	}
	spaceCaptured := draft.SpaceAuthored && draft.IndependentDefinitions && draft.ProjectID != ""
	if (draft.SpaceAuthored && !spaceCaptured && input.ProjectID != "") || (!draft.SpaceAuthored && input.SpaceReleaseRevision != nil) {
		return ProjectTemplateDraft{}, invalid("template_source_scope_mismatch", "模板草稿的来源方式不可更改")
	}
	if (draft.IndependentDefinitions && input.SpaceReleaseRevision != nil) || (!draft.IndependentDefinitions && input.SpaceConfiguration != nil) {
		return ProjectTemplateDraft{}, invalid("template_source_scope_mismatch", "独立定义与共享空间配置版本使用各自的编辑方式")
	}
	var contents projectTemplateContents
	if input.ProjectID != "" {
		var source Template
		source, contents, err = captureProjectTemplate(ctx, tx, actor, input.ProjectID, true, draft.IndependentDefinitions)
		if err != nil {
			return ProjectTemplateDraft{}, err
		}
		if source.SpaceID != draft.SpaceID || source.IndependentDefinitions != draft.IndependentDefinitions {
			return ProjectTemplateDraft{}, invalid("template_source_scope_mismatch", "模板只能重新采集同空间、同定义来源方式的项目")
		}
		if err := checkProjectTemplateCaptureHash(actor, input.ProjectID, source, contents, input.CapturePreviewHash); err != nil {
			return ProjectTemplateDraft{}, err
		}
		draft.ProjectID, draft.SpaceReleaseRevision = input.ProjectID, source.SpaceReleaseRevision
		draft.SourceProjectConfigRevision = contents.sourceProjectConfigRevision
	} else {
		if draft.SpaceID != "" {
			if _, err := requireSpaceAdmin(ctx, tx, actor, draft.SpaceID, true); err != nil {
				return ProjectTemplateDraft{}, err
			}
		}
		contents, err = decodeProjectTemplateSnapshot(ctx, tx, actor.TenantID, draft.SpaceID, draft.SpaceReleaseRevision, draft.snapshot)
		if err != nil {
			return ProjectTemplateDraft{}, err
		}
		if input.SpaceReleaseRevision != nil && *input.SpaceReleaseRevision != draft.SpaceReleaseRevision {
			release, err := loadScopedSpaceRelease(ctx, tx, actor.TenantID, draft.SpaceID, *input.SpaceReleaseRevision)
			if err != nil {
				return ProjectTemplateDraft{}, err
			}
			config := materializeProjectRelease(release)
			config.Modules, config.TaskTemplates = contents.config.Modules, contents.config.TaskTemplates
			config.AutomationTemplates = contents.config.AutomationTemplates
			config.RecordNumberSeries = contents.config.RecordNumberSeries
			contents.config, contents.release = config, &release
			draft.SpaceReleaseRevision = release.Revision
		}
	}
	if err := contents.applyDraftEdits(input); err != nil {
		return ProjectTemplateDraft{}, err
	}
	if contents.independent {
		definition := contents.release.Configuration
		if err := validateSpaceActionPolicyGroups(ctx, tx, actor.TenantID, draft.SpaceID, definition); err != nil {
			return ProjectTemplateDraft{}, err
		}
		if err := validateSpaceReadWriteGroupReferences(ctx, tx, actor.TenantID, draft.SpaceID, definition); err != nil {
			return ProjectTemplateDraft{}, err
		}
	}
	if err := validateModuleVisibilityGroups(ctx, tx, actor.TenantID, draft.SpaceID, contents.config.Modules); err != nil {
		return ProjectTemplateDraft{}, err
	}
	draft.DraftRevision++
	draft.Name, draft.Description = input.Name, input.Description
	draft.snapshot, err = contents.snapshot()
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	if err := writeProjectTemplateDraft(ctx, tx, actor.TenantID, draft); err != nil {
		return ProjectTemplateDraft{}, err
	}
	result, err := draft.preview(ctx, tx, actor, &contents)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	return result, tx.Commit()
}

func (s *Store) PublishTemplateDraft(ctx context.Context, actor Principal, templateID string, draftRevision int64) (ProjectTemplateRelease, error) {
	if draftRevision < 1 {
		return ProjectTemplateRelease{}, invalid("invalid_revision", "请提供待发布模板草稿的修订号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return ProjectTemplateRelease{}, err
	}
	defer tx.Rollback()
	root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, true)
	if err != nil {
		return ProjectTemplateRelease{}, err
	}
	prior, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+` AND draft_revision = $3`, actor.TenantID, templateID, draftRevision))
	if err == nil {
		prior.LifecycleRevision = root.LifecycleRevision
		if root.SpaceID != "" {
			if _, err := requireSpaceAdmin(ctx, tx, actor, root.SpaceID, true); err != nil {
				return ProjectTemplateRelease{}, err
			}
		}
		result, err := prior.preview(ctx, tx, actor.TenantID, true)
		if err != nil {
			return ProjectTemplateRelease{}, err
		}
		if err := prior.addCaptureSource(ctx, tx, actor, true, &result); err != nil {
			return ProjectTemplateRelease{}, err
		}
		return result, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ProjectTemplateRelease{}, err
	}
	draft, contents, err := loadProjectTemplatePublicationDraft(ctx, tx, actor, root, draftRevision, true)
	if err != nil {
		return ProjectTemplateRelease{}, err
	}
	if err := validateProjectTemplatePublication(ctx, tx, actor.TenantID, draft, &contents); err != nil {
		return ProjectTemplateRelease{}, err
	}
	draft.snapshot, err = contents.snapshot()
	if err != nil {
		return ProjectTemplateRelease{}, err
	}
	stored, err := writeProjectTemplateRelease(ctx, tx, actor.TenantID, draft)
	if err != nil {
		return ProjectTemplateRelease{}, err
	}
	if draft.SpaceAuthored {
		if err := appendSpaceProjectTemplatePublished(ctx, tx, actor, stored.ProjectTemplateRelease); err != nil {
			return ProjectTemplateRelease{}, err
		}
	} else {
		data := projectTemplateEventData(stored.Template)
		data["templateRevision"], data["draftRevision"] = stored.Revision, stored.DraftRevision
		if err := appendEvent(ctx, tx, actor, draft.ProjectID, "project.template_published",
			eventResource{Type: "project_template", ID: templateID, Revision: stored.Revision}, data); err != nil {
			return ProjectTemplateRelease{}, err
		}
	}
	result := stored.previewContents(&contents, true)
	if err := stored.addCaptureSource(ctx, tx, actor, true, &result); err != nil {
		return ProjectTemplateRelease{}, err
	}
	return result, tx.Commit()
}

func appendSpaceProjectTemplatePublished(ctx context.Context, tx *sql.Tx, actor Principal, release ProjectTemplateRelease) error {
	data := projectTemplateEventData(release.Template)
	data["templateRevision"], data["draftRevision"] = release.Revision, release.DraftRevision
	// A template can publish multiple versions against the same space configuration release.
	return appendSpaceConfigEvent(ctx, tx, actor, release.SpaceID, "space.project_template_published",
		eventResource{Type: "project_template", ID: release.ID, Revision: release.Revision},
		nil, release.PublishedAt, data, data)
}

func projectTemplateEventData(template Template) map[string]any {
	data := map[string]any{"templateId": template.ID}
	if template.SpaceID != "" {
		data["spaceId"] = template.SpaceID
	}
	if template.SpaceReleaseRevision > 0 {
		data["spaceReleaseRevision"] = template.SpaceReleaseRevision
	}
	if template.IndependentDefinitions {
		data["independentDefinitions"] = true
	}
	return data
}
