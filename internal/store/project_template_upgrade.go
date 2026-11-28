package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
)

const templateUpgradeSpace = "spaceConfiguration"

var projectTemplateUpgradeSections = []string{templateUpgradeSpace, templatePartModules, templatePartTaskTemplates, templatePartSharedViews, templatePartAutomationTemplates}

type ProjectTemplateUpgradeResolution struct {
	Section string `json:"section"`
	ID      string `json:"id"`
	Choice  string `json:"choice"`
}

type ProjectTemplateUpgradeInput struct {
	TemplateRevision int64                              `json:"templateRevision"`
	ExpectedRevision int64                              `json:"expectedRevision"`
	Sections         []string                           `json:"sections"`
	Resolutions      []ProjectTemplateUpgradeResolution `json:"resolutions,omitempty"`
}

type ProjectTemplateUpgradePreview struct {
	ProjectRevision  int64                          `json:"projectRevision"`
	TemplateID       string                         `json:"templateId"`
	TemplateRevision int64                          `json:"templateRevision"`
	BaseRevisions    map[string]int64               `json:"baseRevisions"`
	Changes          []ProjectTemplateUpgradeChange `json:"changes"`
	Issues           []ProjectSpaceReleaseIssue     `json:"issues"`
	CanApply         bool                           `json:"canApply"`
	PreviewHash      string                         `json:"previewHash,omitempty"`
}

type projectTemplateUpgradePlan struct {
	previous                   ProjectConfig
	next                       ProjectConfig
	state                      projectTemplateUpgradeState
	localViews                 []SavedView
	nextViews                  []templateViewSnapshot
	preview                    ProjectTemplateUpgradePreview
	changed                    bool
	roleDefaultKeyLimits       map[string]int
	roleDefaultBindingRevision *int64
	crossSpaceFields           *crossSpaceFieldAdoption
}

func (s *Store) PreviewProjectTemplateUpgrade(ctx context.Context, actor Principal, projectID string, input ProjectTemplateUpgradeInput) (ProjectTemplateUpgradePreview, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectTemplateUpgradePreview{}, err
	}
	defer tx.Rollback()
	_, plan, err := planProjectTemplateUpgrade(ctx, tx, actor, projectID, input, false)
	if err != nil {
		return ProjectTemplateUpgradePreview{}, err
	}
	return plan.preview, tx.Commit()
}

func (s *Store) ApplyProjectTemplateUpgrade(ctx context.Context, actor Principal, projectID string, input ProjectTemplateUpgradeInput, previewHash string) (ProjectConfig, error) {
	hash, err := hex.DecodeString(previewHash)
	if err != nil || len(hash) != sha256.Size || hex.EncodeToString(hash) != previewHash {
		return ProjectConfig{}, invalid("invalid_template_upgrade_preview", "请提供有效的模板升级预览摘要")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectConfig{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return ProjectConfig{}, err
	}
	scope, plan, err := planProjectTemplateUpgrade(ctx, tx, actor, projectID, input, true)
	if err != nil {
		return ProjectConfig{}, err
	}
	if !plan.preview.CanApply {
		return ProjectConfig{}, conflict("template_upgrade_blocked", "请解决模板升级预览中的冲突或配置问题")
	}
	if plan.preview.PreviewHash != previewHash {
		return ProjectConfig{}, conflict("stale_template_upgrade_preview", "项目配置或共享视图已变化，请重新预览")
	}
	if !plan.changed {
		return plan.previous, tx.Commit()
	}
	plan.next.Revision = scope.revision + 1
	if err := scope.persistTemplateUpgrade(ctx, actor, plan, input.Sections); err != nil {
		return ProjectConfig{}, err
	}
	return plan.next, tx.Commit()
}

func planProjectTemplateUpgrade(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, input ProjectTemplateUpgradeInput, write bool) (projectReleaseScope, projectTemplateUpgradePlan, error) {
	if input.ExpectedRevision < 1 || input.TemplateRevision < 1 {
		return projectReleaseScope{}, projectTemplateUpgradePlan{}, invalid("invalid_revision", "请提供项目配置修订号和已发布模板版本")
	}
	resolutions, err := projectTemplateUpgradeResolutions(input)
	if err != nil {
		return projectReleaseScope{}, projectTemplateUpgradePlan{}, err
	}
	project, revision, role, err := projectAccessWithRole(ctx, tx, actor, projectID, write)
	if err != nil {
		return projectReleaseScope{}, projectTemplateUpgradePlan{}, err
	}
	if role != "admin" {
		return projectReleaseScope{}, projectTemplateUpgradePlan{}, &Error{Code: "project_admin_required", Message: "需要项目管理员权限", Status: 403}
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, project.SpaceID, write); err != nil {
		return projectReleaseScope{}, projectTemplateUpgradePlan{}, err
	}
	if revision != input.ExpectedRevision {
		return projectReleaseScope{}, projectTemplateUpgradePlan{}, conflict("stale_config_revision", "项目配置已更新，请刷新后重新预览")
	}
	if project.TemplateID == "" || project.TemplateRevision < 1 || input.TemplateRevision < project.TemplateRevision {
		return projectReleaseScope{}, projectTemplateUpgradePlan{}, invalid("invalid_template_upgrade_source", "请选择项目创建模板的有效发布版本")
	}
	scope := projectReleaseScope{configScope: configScope{tx: tx, tenant: actor.TenantID, project: projectID}, spaceID: project.SpaceID, revision: revision}
	scope.groupMappings, err = loadProjectGroupMappings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return projectReleaseScope{}, projectTemplateUpgradePlan{}, err
	}
	plan, err := scope.buildTemplateUpgrade(ctx, actor, project, input, resolutions)
	return scope, plan, err
}

func projectTemplateUpgradeResolutions(input ProjectTemplateUpgradeInput) (map[ProjectTemplateUpgradeConflictKey]string, error) {
	if len(input.Sections) == 0 || len(input.Sections) > len(projectTemplateUpgradeSections) || len(input.Resolutions) > 1024 {
		return nil, invalid("invalid_template_upgrade_sections", "请选择要升级的配置范围")
	}
	sections := make(map[string]bool, len(input.Sections))
	for _, section := range input.Sections {
		if !slices.Contains(projectTemplateUpgradeSections, section) || sections[section] {
			return nil, invalid("invalid_template_upgrade_sections", "模板升级范围无效或重复")
		}
		sections[section] = true
	}
	result := make(map[ProjectTemplateUpgradeConflictKey]string, len(input.Resolutions))
	for _, resolution := range input.Resolutions {
		key := ProjectTemplateUpgradeConflictKey{Section: resolution.Section, ID: resolution.ID}
		if !sections[resolution.Section] || !configIdentifier.MatchString(resolution.ID) ||
			result[key] != "" || (resolution.Choice != "local" && resolution.Choice != "template") {
			return nil, invalid("invalid_template_upgrade_resolution", "冲突决策必须指向不同的所选配置项")
		}
		result[key] = resolution.Choice
	}
	return result, nil
}

func (scope projectReleaseScope) buildTemplateUpgrade(ctx context.Context, actor Principal, project Project, input ProjectTemplateUpgradeInput, resolutions map[ProjectTemplateUpgradeConflictKey]string) (projectTemplateUpgradePlan, error) {
	var available bool
	if err := scope.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_templates t
		WHERE (t.tenant_id, t.id) = ($1, $2) AND t.deleted_at IS NULL AND `+templateHomeActiveSQL+`)`,
		scope.tenant, project.TemplateID).Scan(&available); err != nil {
		return projectTemplateUpgradePlan{}, err
	}
	if !available {
		return projectTemplateUpgradePlan{}, missing("template_release_not_found", "模板发布版本不存在或无法访问")
	}
	initial, err := scope.loadUpgradeTemplate(ctx, project.TemplateID, project.TemplateRevision)
	if err != nil {
		return projectTemplateUpgradePlan{}, err
	}
	state, err := loadProjectTemplateUpgradeState(ctx, scope, project.TemplateID, project.TemplateRevision, initial)
	if err != nil {
		return projectTemplateUpgradePlan{}, err
	}
	previous, err := readConfig(ctx, scope.tx, scope.tenant, scope.project, scope.revision)
	if err != nil {
		return projectTemplateUpgradePlan{}, err
	}
	incoming, err := scope.loadUpgradeTemplate(ctx, project.TemplateID, input.TemplateRevision)
	if err != nil {
		return projectTemplateUpgradePlan{}, err
	}
	plan := projectTemplateUpgradePlan{
		previous: previous, next: previous, state: state,
		preview: ProjectTemplateUpgradePreview{
			ProjectRevision: scope.revision, TemplateID: project.TemplateID, TemplateRevision: input.TemplateRevision,
			BaseRevisions: maps.Clone(state.Revisions), Changes: []ProjectTemplateUpgradeChange{}, Issues: []ProjectSpaceReleaseIssue{},
		},
	}
	if state.Excluded[templatePartAutomationTemplates] && len(previous.AutomationTemplates) == 0 &&
		len(incoming.config.AutomationTemplates) == 0 && !slices.Contains(input.Sections, templatePartAutomationTemplates) {
		delete(plan.preview.BaseRevisions, templatePartAutomationTemplates)
	}
	for _, section := range projectTemplateUpgradeSections {
		if slices.Contains(input.Sections, section) && input.TemplateRevision < state.Revisions[section] {
			plan.issue("template_upgrade_older_version", "所选范围已采用更新版本，请选择相同或更高版本")
			return plan, nil
		}
	}
	stateBefore := state
	stateBefore.Revisions, stateBefore.Excluded, stateBefore.ViewIDs = maps.Clone(state.Revisions), maps.Clone(state.Excluded), maps.Clone(state.ViewIDs)
	if err := scope.mergeTemplateUpgrade(ctx, &plan, project.TemplateID, input, incoming, resolutions); err != nil {
		return projectTemplateUpgradePlan{}, err
	}
	for _, row := range plan.preview.Changes {
		if row.Action == "conflict" {
			delete(resolutions, ProjectTemplateUpgradeConflictKey{Section: row.Section, ID: row.ID})
		}
	}
	if len(resolutions) != 0 {
		return projectTemplateUpgradePlan{}, invalid("invalid_template_upgrade_resolution", "有决策未对应当前预览中的冲突")
	}
	if len(plan.preview.Issues) > 0 || slices.ContainsFunc(plan.preview.Changes, func(row ProjectTemplateUpgradeChange) bool {
		return row.Action == "conflict" && row.Resolution == ""
	}) {
		return plan, nil
	}
	if err := scope.validateTemplateUpgrade(ctx, &plan); err != nil {
		return projectTemplateUpgradePlan{}, err
	}
	if len(plan.preview.Issues) > 0 {
		return plan, nil
	}
	plan.changed = !sameDefinition(stateBefore, plan.state) || !sameDefinition(plan.previous, plan.next) ||
		slices.ContainsFunc(plan.preview.Changes, func(row ProjectTemplateUpgradeChange) bool {
			return row.Section == templatePartSharedViews && row.Action != "preserve"
		})
	plan.preview.CanApply = true
	digest, err := json.Marshal(struct {
		Tenant, Member, Project    string
		Sections                   []string
		Preview                    ProjectTemplateUpgradePreview
		Next                       ProjectConfig
		BeforeViews                []SavedView
		AfterViews                 []templateViewSnapshot
		RoleDefaultBindingRevision *int64                   `json:",omitempty"`
		CrossSpaceFields           *crossSpaceFieldAdoption `json:",omitempty"`
	}{scope.tenant, actor.MemberID, scope.project, slices.Sorted(slices.Values(input.Sections)), plan.preview, plan.next, plan.localViews, plan.nextViews, plan.roleDefaultBindingRevision, plan.crossSpaceFields})
	if err != nil {
		return projectTemplateUpgradePlan{}, err
	}
	hash := sha256.Sum256(digest)
	plan.preview.PreviewHash = hex.EncodeToString(hash[:])
	return plan, nil
}

func (scope projectReleaseScope) loadUpgradeTemplate(ctx context.Context, templateID string, revision int64) (projectTemplateContents, error) {
	result, err := scanProjectTemplateRelease(scope.tx.QueryRowContext(ctx, projectTemplateReleaseQuery+" AND revision = $3", scope.tenant, templateID, revision))
	if errors.Is(err, sql.ErrNoRows) {
		return projectTemplateContents{}, missing("template_release_not_found", "模板发布版本不存在或无法访问")
	}
	if err != nil {
		return projectTemplateContents{}, err
	}
	if result.SpaceID == "" || result.SpaceID != scope.spaceID {
		return projectTemplateContents{}, invalid("invalid_template_upgrade_source", "项目模板升级需要同空间的已发布模板")
	}
	contents, err := decodeProjectTemplateSnapshot(ctx, scope.tx, scope.tenant, result.SpaceID, result.SpaceReleaseRevision, result.snapshot)
	if err != nil {
		return projectTemplateContents{}, err
	}
	if contents.independent {
		source := templateDefinitionSource(templateID, revision)
		contents.release.TemplateDefinitionSource, contents.config.DefinitionSource = source, source
	}
	if len(scope.groupMappings) > 0 {
		remapProjectDefinitionGroups(&contents.release.Configuration, scope.groupMappings)
		contents.config.Types = materializeProjectRelease(*contents.release).Types
		remapTemplateModuleGroups(contents.config.Modules, scope.groupMappings)
	}
	return contents, nil
}

func (scope projectReleaseScope) mergeTemplateUpgrade(ctx context.Context, plan *projectTemplateUpgradePlan, templateID string, input ProjectTemplateUpgradeInput, incoming projectTemplateContents, resolutions map[ProjectTemplateUpgradeConflictKey]string) error {
	if slices.Contains(input.Sections, templateUpgradeSpace) {
		base, err := scope.loadUpgradeTemplate(ctx, templateID, plan.state.Revisions[templateUpgradeSpace])
		if err != nil {
			return err
		}
		mergeTemplateUpgradeSpace(plan, *base.release, *incoming.release, resolutions)
	}
	if err := scope.mergeTemplateUpgradeViews(ctx, plan, templateID, input, incoming.views, resolutions); err != nil {
		return err
	}
	if slices.Contains(input.Sections, templatePartModules) {
		modules := spaceList(slices.Clone(incoming.config.Modules))
		for i := range modules {
			sourceID := modules[i].DefaultViewID
			modules[i].DefaultViewID = plan.state.ViewIDs[sourceID]
			if sourceID != "" && modules[i].DefaultViewID == "" && !plan.state.Excluded[templatePartSharedViews] {
				// A template-side reference matters only if it survives the merge.
				modules[i].DefaultViewID = scope.nextTemplateUpgradeViewID(templateID, sourceID, 0)
			}
		}
		merged, changes, err := mergeProjectTemplateSection(templatePartModules, plan.state.ModuleBase, plan.previous.Modules, modules,
			func(item Module) string { return item.ID }, func(item Module) string { return item.Name }, resolutions)
		if err != nil {
			return err
		}
		plan.next.Modules, plan.state.ModuleBase = merged, modules
		plan.preview.Changes = append(plan.preview.Changes, changes...)
	}
	if slices.Contains(input.Sections, templatePartTaskTemplates) {
		var baseline []TaskTemplate
		if !plan.state.Excluded[templatePartTaskTemplates] {
			base, err := scope.loadUpgradeTemplate(ctx, templateID, plan.state.Revisions[templatePartTaskTemplates])
			if err != nil {
				return err
			}
			baseline = base.config.TaskTemplates
		}
		merged, changes, err := mergeProjectTemplateSection(templatePartTaskTemplates, taskTemplatesForUpgradeMerge(baseline),
			taskTemplatesForUpgradeMerge(plan.previous.TaskTemplates), taskTemplatesForUpgradeMerge(incoming.config.TaskTemplates),
			func(item TaskTemplate) string { return item.ID }, func(item TaskTemplate) string { return item.Name }, resolutions)
		if err != nil {
			return err
		}
		plan.next.TaskTemplates = merged
		plan.preview.Changes = append(plan.preview.Changes, changes...)
	}
	if slices.Contains(input.Sections, templatePartAutomationTemplates) {
		var baseline []AutomationTemplate
		if !plan.state.Excluded[templatePartAutomationTemplates] {
			base, err := scope.loadUpgradeTemplate(ctx, templateID, plan.state.Revisions[templatePartAutomationTemplates])
			if err != nil {
				return err
			}
			baseline = base.config.AutomationTemplates
		}
		merged, changes, err := mergeProjectTemplateSection(templatePartAutomationTemplates, baseline, plan.previous.AutomationTemplates, incoming.config.AutomationTemplates,
			func(item AutomationTemplate) string { return item.ID }, func(item AutomationTemplate) string { return item.Name }, resolutions)
		if err != nil {
			return err
		}
		plan.next.AutomationTemplates = merged
		plan.preview.Changes = append(plan.preview.Changes, changes...)
	}
	for _, section := range input.Sections {
		plan.state.Revisions[section] = input.TemplateRevision
		delete(plan.state.Excluded, section)
	}
	return nil
}

func mergeTemplateUpgradeSpace(plan *projectTemplateUpgradePlan, base, incoming SpaceRelease, resolutions map[ProjectTemplateUpgradeConflictKey]string) {
	incomingConfig := materializeProjectRelease(incoming)
	baseline := ProjectConfig{SpaceReleaseRevision: base.Revision, DefinitionSource: base.TemplateDefinitionSource}
	if sameProjectDefinitionSource(plan.previous, incomingConfig) {
		return
	}
	name := "业务定义（当前" + projectDefinitionLabel(plan.previous) + "，目标" + projectDefinitionLabel(incomingConfig) + "）"
	field := "spaceReleaseRevision"
	if plan.previous.DefinitionSource != nil || incomingConfig.DefinitionSource != nil {
		field = "definitionSource"
	}
	row := ProjectTemplateUpgradeChange{Section: templateUpgradeSpace, ID: templateUpgradeSpace, Name: name, Fields: []string{field}}
	switch {
	case sameProjectDefinitionSource(incomingConfig, baseline):
		row.Action = "preserve"
	case !sameProjectDefinitionSource(plan.previous, baseline):
		row.Action = "conflict"
		row.Resolution = resolutions[ProjectTemplateUpgradeConflictKey{Section: templateUpgradeSpace, ID: templateUpgradeSpace}]
	default:
		row.Action = "update"
	}
	if row.Action == "update" || row.Resolution == "template" {
		plan.next.SpaceReleaseRevision, plan.next.DefinitionSource = incomingConfig.SpaceReleaseRevision, incomingConfig.DefinitionSource
		// Numbering is project-owned after instantiation and revalidated against the updated types.
		plan.next.Types, plan.next.Relations = incomingConfig.Types, incomingConfig.Relations
	}
	plan.preview.Changes = append(plan.preview.Changes, row)
}

func sameProjectDefinitionSource(left, right ProjectConfig) bool {
	return left.SpaceReleaseRevision == right.SpaceReleaseRevision && sameTemplateDefinitionSource(left.DefinitionSource, right.DefinitionSource)
}

func projectDefinitionLabel(config ProjectConfig) string {
	if source := config.DefinitionSource; source != nil {
		if source.Kind == "project" {
			return "项目 v" + strconv.FormatInt(source.ProjectRevision, 10)
		}
		return "模板 v" + strconv.FormatInt(source.TemplateRevision, 10)
	}
	return "空间 v" + strconv.FormatInt(config.SpaceReleaseRevision, 10)
}

func (scope projectReleaseScope) validateTemplateUpgrade(ctx context.Context, plan *projectTemplateUpgradePlan) error {
	if err := scope.checkProjectOwnedRelationDetachment(ctx, plan.previous, plan.next); err != nil {
		return plan.validationIssue(err)
	}
	beforeRelease, err := loadAdoptedSpaceRelease(ctx, scope.tx, scope.tenant, scope.project, scope.revision)
	if err != nil {
		return err
	}
	afterRelease := beforeRelease
	if !sameProjectDefinitionSource(plan.previous, plan.next) {
		if source := plan.next.DefinitionSource; source != nil {
			contents, err := scope.loadUpgradeTemplate(ctx, source.TemplateID, source.TemplateRevision)
			if err != nil {
				return err
			}
			afterRelease = contents.release
		} else {
			target, err := loadScopedSpaceRelease(ctx, scope.tx, scope.tenant, scope.spaceID, plan.next.SpaceReleaseRevision)
			if err != nil {
				return err
			}
			remapProjectDefinitionGroups(&target.Configuration, scope.groupMappings)
			afterRelease = &target
		}
	}
	if beforeRelease == nil || afterRelease == nil {
		return plan.validationIssue(conflict("template_definition_not_adopted", "项目缺少已发布的业务定义"))
	}
	plan.next.TaskTemplates, err = materializeTaskTemplateResources(plan.next.TaskTemplates, &afterRelease.Configuration, true)
	if err != nil {
		return plan.validationIssue(err)
	}
	plan.next, err = normalizeConfigWithCatalog(plan.next, plan.next.managedDefinitions(), &afterRelease.Configuration)
	if err != nil {
		return plan.validationIssue(err)
	}
	if afterRelease != beforeRelease {
		bindings, err := loadProjectRoleDefaultBindings(ctx, scope.tx, scope.tenant, scope.project)
		if err != nil {
			return err
		}
		plan.roleDefaultKeyLimits = projectRoleDefaultKeyLimits(afterRelease)
		plan.roleDefaultBindingRevision = &bindings.Revision
		if err := plan.validationIssue(checkProjectRoleDefaultAdoption(bindings, plan.roleDefaultKeyLimits)); err != nil {
			return err
		}
		plan.crossSpaceFields, err = scope.planCrossSpaceFieldAdoption(ctx, afterRelease)
		if err := plan.validationIssue(err); err != nil {
			return err
		}
	}
	for _, check := range []error{
		scope.checkCompatibility(ctx, plan.previous, plan.next),
		validateModuleVisibilityGroups(ctx, scope.tx, scope.tenant, scope.spaceID, plan.next.Modules),
		validateSpacePermissionGroupReferences(ctx, scope.tx, scope.tenant, scope.spaceID, afterRelease.Configuration),
		validateTaskTemplateCreateForms(afterRelease.Configuration, plan.next.TaskTemplates),
		validateAutomationTemplates(plan.next.AutomationTemplates, plan.next.Types, &afterRelease.Configuration),
		scope.validateTemplateUpgradeViews(ctx, plan, beforeRelease, afterRelease),
	} {
		if err := plan.validationIssue(check); err != nil {
			return err
		}
	}
	plan.next.Revision = scope.revision
	return nil
}

func (plan *projectTemplateUpgradePlan) issue(code, message string) {
	plan.preview.Issues = append(plan.preview.Issues, ProjectSpaceReleaseIssue{Code: code, Message: message})
}

func (plan *projectTemplateUpgradePlan) validationIssue(err error) error {
	var item *Error
	if errors.As(err, &item) {
		plan.issue(item.Code, item.Message)
		return nil
	}
	return err
}

func (scope projectReleaseScope) persistTemplateUpgrade(ctx context.Context, actor Principal, plan projectTemplateUpgradePlan, sections []string) error {
	if err := scope.writeTemplateUpgradeViews(ctx, actor, plan, false); err != nil {
		return err
	}
	if err := scope.persist(ctx, plan.previous, plan.next); err != nil {
		return err
	}
	if plan.roleDefaultKeyLimits != nil {
		if err := pruneProjectRoleDefaultBindings(ctx, scope.tx, scope.tenant, scope.project, plan.roleDefaultKeyLimits); err != nil {
			return err
		}
	}
	if err := scope.persistCrossSpaceFieldAdoption(ctx, actor, plan.crossSpaceFields); err != nil {
		return err
	}
	if err := scope.writeTemplateUpgradeViews(ctx, actor, plan, true); err != nil {
		return err
	}
	if err := persistProjectTemplateUpgradeState(ctx, scope.tx, scope.tenant, scope.project, plan.preview.TemplateID, plan.state); err != nil {
		return err
	}
	if plan.next.SpaceReleaseRevision > 0 && plan.previous.SpaceReleaseRevision != plan.next.SpaceReleaseRevision {
		if err := appendProjectSpaceReleaseAdopted(ctx, scope.tx, actor, scope.project, scope.spaceID, plan.next, plan.previous.SpaceReleaseRevision); err != nil {
			return err
		}
	}
	resource := eventResource{Type: "project_config", ID: scope.project, Revision: plan.next.Revision}
	if err := appendEvent(ctx, scope.tx, actor, scope.project, "project.config_published", resource, map[string]int64{"revision": plan.next.Revision}); err != nil {
		return err
	}
	resolutions := make([]ProjectTemplateUpgradeResolution, 0)
	for _, row := range plan.preview.Changes {
		if row.Resolution != "" {
			resolutions = append(resolutions, ProjectTemplateUpgradeResolution{Section: row.Section, ID: row.ID, Choice: row.Resolution})
		}
	}
	return appendEvent(ctx, scope.tx, actor, scope.project, "project.template_upgraded", resource, map[string]any{
		"templateId": plan.preview.TemplateID, "templateRevision": plan.preview.TemplateRevision, "projectRevision": plan.next.Revision,
		"sections": slices.Sorted(slices.Values(sections)), "previousTemplateRevisions": plan.preview.BaseRevisions,
		"templateRevisions": plan.state.Revisions, "resolutions": resolutions,
	})
}
