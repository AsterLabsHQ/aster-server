package definition

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

// CreateTemplate creates a template in a space from one of three sources: a copy of a project's
// definition and content, a copy of another template version of the same space, or an empty
// definition authored from scratch. A derived or blank template starts as a draft.
func (s *Service) CreateTemplate(ctx context.Context, actor definitionbiz.Actor, input definitionbiz.CreateTemplateInput) (definitionbiz.Template, error) {
	if err := normalizeProjectTemplateTitle(&input.Name, &input.Description); err != nil {
		return definitionbiz.Template{}, err
	}
	if err := validateProjectTemplateCaptureHash(input.ProjectID, input.CapturePreviewHash); err != nil {
		return definitionbiz.Template{}, err
	}
	spaceAuthored := input.ProjectID == ""
	derived := input.SourceTemplateID != "" || input.SourceTemplateRevision != 0
	if derived && (!configIdentifier.MatchString(input.SourceTemplateID) || input.SourceTemplateRevision < 1 || !spaceAuthored) {
		return definitionbiz.Template{}, invalid("invalid_template_source", "从模板派生须指定当前空间的来源模板和发布版本")
	}
	if spaceAuthored && !input.DraftOnly {
		return definitionbiz.Template{}, invalid("invalid_template_source", "在空间内创建的模板须先创建草稿")
	}
	if spaceAuthored && !configIdentifier.MatchString(input.SpaceID) || !spaceAuthored && input.SpaceID != "" {
		return definitionbiz.Template{}, invalid("invalid_template_source", "请选择来源项目或模板所属空间")
	}
	if !spaceAuthored && !configIdentifier.MatchString(input.ProjectID) {
		return definitionbiz.Template{}, invalid("invalid_project", "请选择有效的来源项目")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.Template, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return definitionbiz.Template{}, err
		}
		var template definitionbiz.Template
		var contents projectTemplateContents
		var err error
		if spaceAuthored {
			if _, err := requireScopedSpaceAdmin(ctx, tx, actor, input.SpaceID, "project_template.manage", true); err != nil {
				return definitionbiz.Template{}, err
			}
			if derived {
				contents, err = deriveProjectTemplateContents(ctx, tx, actor.TenantID(), input)
				if err != nil {
					return definitionbiz.Template{}, err
				}
			} else {
				var definition definitionbiz.ProjectDefinition
				definition.InitializeLists()
				contents = projectTemplateContentsFor(definition, []Module{}, nil, nil, nil, nil)
			}
			template.SpaceID = input.SpaceID
		} else {
			template, contents, err = captureProjectTemplate(ctx, tx, actor, input.ProjectID, true)
			if err != nil {
				return definitionbiz.Template{}, err
			}
			if err := checkProjectTemplateCaptureHash(actor, input.ProjectID, template, contents, input.CapturePreviewHash); err != nil {
				return definitionbiz.Template{}, err
			}
			if !input.DraftOnly {
				if err := contents.validateForPublication(ctx, tx, actor.TenantID(), template.SpaceID); err != nil {
					return definitionbiz.Template{}, err
				}
			}
		}
		template.ID, template.Name, template.Description = uuid.NewString(), input.Name, input.Description
		draft, err := insertProjectTemplateDraft(ctx, tx, actor, template, contents, input.ProjectID)
		if err != nil {
			return definitionbiz.Template{}, err
		}
		template = draft.Template
		if derived {
			data := projectTemplateEventData(template)
			data["sourceTemplateId"], data["sourceTemplateRevision"] = input.SourceTemplateID, input.SourceTemplateRevision
			data["draftRevision"] = draft.DraftRevision
			if err := appendSpaceEvent(ctx, tx, actor, input.SpaceID, "space.project_template_draft_derived",
				eventResource{Type: "project_template", ID: template.ID, Revision: draft.DraftRevision, Name: template.Name},
				s.clock.Now().UTC(), data, data); err != nil {
				return definitionbiz.Template{}, err
			}
		}
		if !input.DraftOnly {
			release, err := writeProjectTemplateRelease(ctx, tx, actor.TenantID(), draft, false)
			if err != nil {
				return definitionbiz.Template{}, err
			}
			template = release.Template
			if err := appendSpaceProjectTemplatePublished(ctx, tx, actor, release.ProjectTemplateRelease); err != nil {
				return definitionbiz.Template{}, err
			}
			data := projectTemplateEventData(template)
			data["configRevision"] = contents.sourceProjectConfigRevision
			if err := s.appendProjectEvent(ctx, tx, actor, input.ProjectID, "project.template_created",
				eventResource{Type: "project_template", ID: template.ID, Revision: template.Revision}, data); err != nil {
				return definitionbiz.Template{}, err
			}
		}
		return template, nil
	})
}

func deriveProjectTemplateContents(ctx context.Context, tx *sql.Tx, tenantID string, input definitionbiz.CreateTemplateInput) (projectTemplateContents, error) {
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
	contents, err := decodeProjectTemplateSnapshot(source.snapshot)
	if err != nil {
		return projectTemplateContents{}, err
	}
	contents.definition.Revision = 0
	contents.definition.InitializeLists()
	return contents, nil
}

// captureProjectTemplate copies a project's own definition and content into new template
// contents, which belong to the project's space.
func captureProjectTemplate(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string, write bool) (definitionbiz.Template, projectTemplateContents, error) {
	revision, err := requireConfigAdmin(ctx, tx, actor, projectID, write)
	if err != nil {
		return definitionbiz.Template{}, projectTemplateContents{}, err
	}
	config, err := readConfig(ctx, tx, actor.TenantID(), projectID, revision)
	if err != nil {
		return definitionbiz.Template{}, projectTemplateContents{}, err
	}
	var template definitionbiz.Template
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE tenant_id = $1 AND id = $2`,
		actor.TenantID(), projectID).Scan(&template.SpaceID); err != nil {
		return definitionbiz.Template{}, projectTemplateContents{}, err
	}
	if _, err := requireScopedSpaceAdmin(ctx, tx, actor, template.SpaceID, "project_template.manage", write); err != nil {
		return definitionbiz.Template{}, projectTemplateContents{}, err
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
	if err != nil {
		return definitionbiz.Template{}, projectTemplateContents{}, err
	}
	// A template's definition has no revision of its own: the draft revision tracks edits.
	definition.Revision = 0
	config.AutomationTemplates, err = captureProjectAutomationTemplatesTx(ctx, tx, actor.TenantID(), projectID, config, &definition)
	if err != nil {
		return definitionbiz.Template{}, projectTemplateContents{}, err
	}
	views, err := snapshotSharedViews(ctx, tx, actor.TenantID(), projectID, config, &definition)
	if err != nil {
		return definitionbiz.Template{}, projectTemplateContents{}, err
	}
	portable := indexBy(views, func(view ProjectTemplateSharedView) string { return view.SourceID })
	for i := range config.Modules {
		if _, exists := portable[config.Modules[i].DefaultViewID]; !exists {
			config.Modules[i].DefaultViewID = ""
		}
	}
	contents := projectTemplateContentsFor(definition, config.Modules, config.TaskTemplates, config.AutomationTemplates,
		config.RecordNumberSeries, views)
	contents.sourceProjectConfigRevision = revision
	return template, contents, nil
}

func (s *Service) TemplateDrafts(ctx context.Context, actor definitionbiz.Actor) ([]definitionbiz.ProjectTemplateDraftSummary, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.ProjectTemplateDraftSummary, error) {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT t.id, d.name, d.description, d.space_id, COALESCE(t.current_revision, 0), d.draft_revision,
			CASE WHEN source_admin.member_id IS NOT NULL THEN COALESCE(d.source_project_id,'') ELSE '' END,
			CASE WHEN source_admin.member_id IS NOT NULL THEN COALESCE(d.source_project_config_revision,0) ELSE 0 END,
			t.lifecycle_revision
			FROM project_template_drafts d JOIN project_templates t ON (t.tenant_id, t.id) = (d.tenant_id, d.template_id)
			LEFT JOIN project_members source_admin ON (source_admin.tenant_id,source_admin.project_id,source_admin.member_id)=
				(d.tenant_id,d.source_project_id,$2) AND `+projectTemplateCaptureSourceAdminSQL+`
			WHERE t.tenant_id = $1 AND t.deleted_at IS NULL AND `+templateHomeActiveSQL+` AND (`+templateManageableToMember+`)
			ORDER BY t.created_at DESC, t.id`, actor.TenantID(), actor.MemberID())
		return querySpaceRows(rows, err, func(row scanner) (definitionbiz.ProjectTemplateDraftSummary, error) {
			var summary definitionbiz.ProjectTemplateDraftSummary
			err := row.Scan(&summary.ID, &summary.Name, &summary.Description, &summary.SpaceID,
				&summary.Revision, &summary.DraftRevision, &summary.ProjectID, &summary.SourceProjectConfigRevision,
				&summary.LifecycleRevision)
			return summary, err
		})
	})
}

func (s *Service) TemplateDraft(ctx context.Context, actor definitionbiz.Actor, templateID string) (definitionbiz.ProjectTemplateDraft, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectTemplateDraft, error) {
		root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, false)
		if err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		draft, err := readProjectTemplateDraft(ctx, tx, actor.TenantID(), root)
		if err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		contents, err := decodeProjectTemplateSnapshot(draft.snapshot)
		if err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		return draft.preview(ctx, tx, actor, &contents)
	})
}

// SaveTemplateDraft edits a template draft, or replaces its contents with a fresh copy of a
// project of the template's space.
func (s *Service) SaveTemplateDraft(ctx context.Context, actor definitionbiz.Actor, templateID string, input definitionbiz.SaveProjectTemplateDraftInput) (definitionbiz.ProjectTemplateDraft, error) {
	if input.DraftRevision < 1 {
		return definitionbiz.ProjectTemplateDraft{}, invalid("invalid_revision", "请提供模板草稿的当前修订号")
	}
	if err := normalizeProjectTemplateTitle(&input.Name, &input.Description); err != nil {
		return definitionbiz.ProjectTemplateDraft{}, err
	}
	if input.ProjectID != "" && !configIdentifier.MatchString(input.ProjectID) {
		return definitionbiz.ProjectTemplateDraft{}, invalid("invalid_project", "请选择有效的来源项目")
	}
	if err := validateProjectTemplateCaptureHash(input.ProjectID, input.CapturePreviewHash); err != nil {
		return definitionbiz.ProjectTemplateDraft{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectTemplateDraft, error) {
		root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, true)
		if err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		draft, err := readProjectTemplateDraft(ctx, tx, actor.TenantID(), root)
		if err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		if input.DraftRevision != draft.DraftRevision {
			return definitionbiz.ProjectTemplateDraft{}, staleProjectTemplateDraft()
		}
		var contents projectTemplateContents
		if input.ProjectID != "" {
			var source definitionbiz.Template
			source, contents, err = captureProjectTemplate(ctx, tx, actor, input.ProjectID, true)
			if err != nil {
				return definitionbiz.ProjectTemplateDraft{}, err
			}
			if source.SpaceID != draft.SpaceID {
				return definitionbiz.ProjectTemplateDraft{}, invalid("template_source_scope_mismatch", "模板只能重新采集同一空间内的项目")
			}
			if err := checkProjectTemplateCaptureHash(actor, input.ProjectID, source, contents, input.CapturePreviewHash); err != nil {
				return definitionbiz.ProjectTemplateDraft{}, err
			}
			draft.ProjectID, draft.SourceProjectConfigRevision = input.ProjectID, contents.sourceProjectConfigRevision
		} else {
			if _, err := requireScopedSpaceAdmin(ctx, tx, actor, draft.SpaceID, "project_template.manage", true); err != nil {
				return definitionbiz.ProjectTemplateDraft{}, err
			}
			contents, err = decodeProjectTemplateSnapshot(draft.snapshot)
			if err != nil {
				return definitionbiz.ProjectTemplateDraft{}, err
			}
		}
		if err := contents.applyDraftEdits(input); err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		if err := validateSpaceActionPolicyGroups(ctx, tx, actor.TenantID(), draft.SpaceID, contents.definition); err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		if err := validateSpaceReadWriteGroupReferences(ctx, tx, actor.TenantID(), draft.SpaceID, contents.definition); err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		if err := validateModuleVisibilityGroups(ctx, tx, actor.TenantID(), draft.SpaceID, contents.config.Modules); err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		draft.DraftRevision++
		draft.Name, draft.Description = input.Name, input.Description
		draft.snapshot, err = contents.snapshot()
		if err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		if err := writeProjectTemplateDraft(ctx, tx, actor.TenantID(), draft); err != nil {
			return definitionbiz.ProjectTemplateDraft{}, err
		}
		return draft.preview(ctx, tx, actor, &contents)
	})
}

func (s *Service) PublishTemplateDraft(ctx context.Context, actor definitionbiz.Actor, templateID string, input definitionbiz.PublishProjectTemplateDraftInput) (definitionbiz.ProjectTemplateRelease, error) {
	draftRevision := input.DraftRevision
	if draftRevision < 1 {
		return definitionbiz.ProjectTemplateRelease{}, invalid("invalid_revision", "请提供待发布模板草稿的修订号")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectTemplateRelease, error) {
		root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, true)
		if err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		if _, err := requireScopedSpaceAdmin(ctx, tx, actor, root.SpaceID, "project_template.manage", true); err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		prior, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+` AND draft_revision = $3`, actor.TenantID(), templateID, draftRevision))
		if err == nil {
			if prior.AutoUpgradeUnfinished != input.AutoUpgradeUnfinished {
				return definitionbiz.ProjectTemplateRelease{}, conflict("project_template_release_options_changed", "模板草稿已按不同的升级选项发布")
			}
			prior.LifecycleRevision = root.LifecycleRevision
			result, err := prior.preview(true)
			if err != nil {
				return definitionbiz.ProjectTemplateRelease{}, err
			}
			if err := prior.addCaptureSource(ctx, tx, actor, true, &result); err != nil {
				return definitionbiz.ProjectTemplateRelease{}, err
			}
			return result, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		draft, contents, err := loadProjectTemplatePublicationDraft(ctx, tx, actor.TenantID(), root, draftRevision)
		if err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		if err := contents.validateForPublication(ctx, tx, actor.TenantID(), draft.SpaceID); err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		draft.snapshot, err = contents.snapshot()
		if err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		stored, err := writeProjectTemplateRelease(ctx, tx, actor.TenantID(), draft, input.AutoUpgradeUnfinished)
		if err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		if err := appendSpaceProjectTemplatePublished(ctx, tx, actor, stored.ProjectTemplateRelease); err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		result := stored.previewContents(&contents, true)
		if err := stored.addCaptureSource(ctx, tx, actor, true, &result); err != nil {
			return definitionbiz.ProjectTemplateRelease{}, err
		}
		return result, nil
	})
}

func appendSpaceProjectTemplatePublished(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, release definitionbiz.ProjectTemplateRelease) error {
	data := projectTemplateEventData(release.Template)
	data["templateRevision"], data["draftRevision"] = release.Revision, release.DraftRevision
	data["autoUpgradeUnfinished"] = release.AutoUpgradeUnfinished
	return appendSpaceEvent(ctx, tx, actor, release.SpaceID, "space.project_template_published",
		eventResource{Type: "project_template", ID: release.ID, Revision: release.Revision, Name: release.Name},
		release.PublishedAt, data, data)
}

func projectTemplateEventData(template definitionbiz.Template) map[string]any {
	return map[string]any{"templateId": template.ID, "spaceId": template.SpaceID}
}
