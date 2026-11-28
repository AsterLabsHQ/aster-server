package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

func requireConfigAdmin(ctx context.Context, tx *sql.Tx, principal Principal, projectID string, write bool) (int64, error) {
	_, revision, err := projectAccess(ctx, tx, principal, projectID, write)
	if err != nil {
		return 0, err
	}
	var role string
	err = tx.QueryRowContext(ctx, `SELECT role FROM project_members
		WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3`, principal.TenantID, projectID, principal.MemberID).Scan(&role)
	if err != nil {
		return 0, err
	}
	if role != "admin" {
		return 0, &Error{Code: "project_admin_required", Message: "需要项目管理员权限", Status: 403}
	}
	return revision, nil
}

func readConfig(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (ProjectConfig, error) {
	types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
	if err != nil {
		return ProjectConfig{}, err
	}
	modules, err := loadProjectModules(ctx, tx, tenantID, projectID)
	if err != nil {
		return ProjectConfig{}, err
	}
	relations, err := queryRows(ctx, tx, scanRelation, `SELECT `+relationColumns+
		` FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 ORDER BY id`, tenantID, projectID)
	if err != nil {
		return ProjectConfig{}, err
	}
	taskTemplates, err := loadTaskTemplates(ctx, tx, tenantID, projectID, revision)
	if err != nil {
		return ProjectConfig{}, err
	}
	var releaseRevision, templateRevision, projectDefinitionRevision int64
	var templateID string
	var automationTemplates []AutomationTemplate
	var numberSeries []RecordNumberSeries
	if revision > 0 {
		var automationJSON, numberSeriesJSON []byte
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(space_release_revision, 0), COALESCE(definition_template_id, ''),
			COALESCE(definition_template_revision, 0), COALESCE(definition_project_revision, 0),
			snapshot->'automationTemplates', snapshot->'recordNumberSeries' FROM project_config_revisions
			WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`, tenantID, projectID, revision).
			Scan(&releaseRevision, &templateID, &templateRevision, &projectDefinitionRevision, &automationJSON, &numberSeriesJSON); err != nil {
			return ProjectConfig{}, err
		}
		if len(automationJSON) > 0 {
			if err := json.Unmarshal(automationJSON, &automationTemplates); err != nil {
				return ProjectConfig{}, err
			}
		}
		if len(numberSeriesJSON) > 0 {
			if err := json.Unmarshal(numberSeriesJSON, &numberSeries); err != nil {
				return ProjectConfig{}, err
			}
		}
	}
	source := templateDefinitionSource(templateID, templateRevision)
	if projectDefinitionRevision > 0 {
		source = projectDefinitionSource(projectID, projectDefinitionRevision)
	}
	return ProjectConfig{Revision: revision, SpaceReleaseRevision: releaseRevision, DefinitionSource: source,
		Types: types, Modules: modules, Relations: relations, TaskTemplates: taskTemplates, AutomationTemplates: automationTemplates,
		RecordNumberSeries: numberSeries}, nil
}

func (s *Store) Config(ctx context.Context, principal Principal, projectID string) (ProjectConfig, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectConfig{}, err
	}
	defer tx.Rollback()
	revision, err := requireConfigAdmin(ctx, tx, principal, projectID, false)
	if err != nil {
		return ProjectConfig{}, err
	}
	result, err := readConfig(ctx, tx, principal.TenantID, projectID, revision)
	if err != nil {
		return ProjectConfig{}, err
	}
	return result, tx.Commit()
}

func (s *Store) PublishConfig(ctx context.Context, principal Principal, projectID string, input ProjectConfig) (ProjectConfig, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectConfig{}, err
	}
	defer tx.Rollback()
	revision, err := requireConfigAdmin(ctx, tx, principal, projectID, true)
	if err != nil {
		return ProjectConfig{}, err
	}
	if input.Revision != revision {
		return ProjectConfig{}, conflict("stale_config_revision", "项目配置已更新，请刷新后再发布")
	}
	previous, err := readConfig(ctx, tx, principal.TenantID, projectID, revision)
	if err != nil {
		return ProjectConfig{}, err
	}
	if input.TaskTemplates == nil {
		input.TaskTemplates = previous.TaskTemplates
	}
	if input.AutomationTemplates == nil {
		input.AutomationTemplates = previous.AutomationTemplates
	}
	if input.RecordNumberSeries == nil {
		input.RecordNumberSeries = previous.RecordNumberSeries
	}
	if input.Modules == nil {
		input.Modules = keepModulesForTypes(previous.Modules, input.Types)
	}
	oldTypes := indexBy(previous.Types, func(kind Type) string { return kind.ID })
	for index := range input.Types {
		kind := &input.Types[index]
		previousKind := oldTypes[kind.ID]
		if kind.Workflow == nil {
			kind.Workflow = previousKind.Workflow
		}
		if kind.WorkTimeTracking == "" {
			kind.WorkTimeTracking = previousKind.WorkTimeTracking
		}
		if input.TypeAvailabilitySpecified != nil && !input.TypeAvailabilitySpecified[index] {
			kind.Disabled = previousKind.Disabled
		}
	}
	input.TypeAvailabilitySpecified = nil
	if err := checkManagedProjectConfig(previous, input); err != nil {
		return ProjectConfig{}, err
	}
	input.SpaceReleaseRevision = previous.SpaceReleaseRevision
	input.DefinitionSource = previous.DefinitionSource
	var definition *SpaceConfiguration
	if input.managedDefinitions() && (len(input.TaskTemplates) != 0 || len(input.AutomationTemplates) != 0 ||
		projectConfigUsesFormulaRollups(previous) || slices.ContainsFunc(input.Types, func(kind Type) bool { return kind.OverallSchedule != nil })) {
		release, err := loadAdoptedSpaceRelease(ctx, tx, principal.TenantID, projectID, revision)
		if err != nil {
			return ProjectConfig{}, err
		}
		if release == nil {
			return ProjectConfig{}, missing("space_release_not_found", "项目采用的空间发布版本不存在")
		}
		definition = &release.Configuration
	}
	input.TaskTemplates, err = materializeTaskTemplateResources(input.TaskTemplates, definition, true)
	if err != nil {
		return ProjectConfig{}, err
	}
	input, err = normalizeConfigWithCatalog(input, input.managedDefinitions(), definition)
	if err != nil {
		return ProjectConfig{}, err
	}
	if definition != nil {
		if err := validateTaskTemplateCreateForms(*definition, input.TaskTemplates); err != nil {
			return ProjectConfig{}, err
		}
	}
	if err := validateAutomationTemplates(input.AutomationTemplates, input.Types, definition); err != nil {
		return ProjectConfig{}, err
	}
	scope := configScope{tx: tx, tenant: principal.TenantID, project: projectID}
	if err := scope.checkCompatibility(ctx, previous, input); err != nil {
		return ProjectConfig{}, err
	}
	if err := scope.checkModuleDefaultViews(ctx, previous, input); err != nil {
		return ProjectConfig{}, err
	}
	input.Revision++
	if err := scope.persist(ctx, previous, input); err != nil {
		return ProjectConfig{}, err
	}
	if err := appendEvent(ctx, tx, principal, projectID, "project.config_published",
		eventResource{Type: "project_config", ID: projectID, Revision: input.Revision},
		map[string]int64{"revision": input.Revision}); err != nil {
		return ProjectConfig{}, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectConfig{}, err
	}
	return input, nil
}

func requireTenantMember(ctx context.Context, tx *sql.Tx, principal Principal) error {
	if principal.IsApplication() {
		return applicationOperationForbidden()
	}
	active, err := tenantMemberActive(ctx, tx, principal.TenantID, principal.MemberID)
	if err == nil && !active {
		return &Error{Code: "tenant_membership_required", Message: "需要组织成员权限", Status: 403}
	}
	return err
}

func (s *Store) Templates(ctx context.Context, principal Principal) ([]Template, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, principal); err != nil {
		return nil, err
	}
	result := builtinTemplates()
	custom, err := queryRows(ctx, tx, func(row scanner) (Template, error) {
		var item Template
		err := row.Scan(&item.ID, &item.Name, &item.Description, &item.SpaceID, &item.SpaceReleaseRevision, &item.Revision, &item.IndependentDefinitions, &item.LifecycleRevision)
		return item, err
	}, `SELECT t.id, published.name, published.description, COALESCE(published.space_id, ''),
			COALESCE(published.space_release_revision, 0), published.revision, published.owns_definition, t.lifecycle_revision
		FROM project_templates t JOIN project_template_revisions published
			ON (published.tenant_id, published.template_id, published.revision) = (t.tenant_id, t.id, t.current_revision)
		WHERE t.tenant_id = $1 AND t.deleted_at IS NULL AND `+templateHomeActiveSQL+` AND (`+templateVisibleToMember+`)
		ORDER BY t.created_at DESC, t.id`, principal.TenantID, principal.MemberID)
	if err != nil {
		return nil, err
	}
	return append(result, custom...), tx.Commit()
}

func (s *Store) CreateProject(ctx context.Context, principal Principal, input CreateProjectInput) (Project, error) {
	if err := normalizeProjectCreation(&input); err != nil {
		return Project{}, err
	}
	// Replays must see a successful prior creation after waiting for its key lock.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Project{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, principal.TenantID, false); err != nil {
		return Project{}, err
	}
	if err := requireTenantMember(ctx, tx, principal); err != nil {
		return Project{}, err
	}
	var requestHash [32]byte
	if input.IdempotencyKey != "" {
		var replay Project
		replay, requestHash, err = projectCreationReplay(ctx, tx, principal, input)
		if err != nil {
			return Project{}, err
		}
		if replay.ID != "" {
			return replay, tx.Commit()
		}
	}
	if len(input.CrossProjectDateRuleBindings) > 0 {
		if input.PreviewHash == "" {
			return Project{}, invalid("project_creation_cross_project_date_rule_bindings_preview_required", "使用日期规则绑定建项时须重新预检并提交摘要")
		}
		// Keep the seed-space authorization ahead of peer checks without taking a
		// space lock before the peer project locks.
		if input.SpaceID != "" {
			if _, err := requireSpaceAdmin(ctx, tx, principal, input.SpaceID, false); err != nil {
				return Project{}, err
			}
		}
		if err := lockProjectCrossProjectDateRuleBindingProjects(ctx, tx, principal, "", input.CrossProjectDateRuleBindings); err != nil {
			if isProjectCrossProjectDateRuleBindingUnavailable(err) {
				return Project{}, conflict("stale_project_creation_preview", "项目版本或依赖已变化，请重新预检")
			}
			return Project{}, err
		}
	}
	plan, err := prepareProjectCreation(ctx, tx, principal, input, true)
	if err != nil {
		return Project{}, err
	}
	if len(input.GroupMappings) != 0 && input.PreviewHash == "" {
		return Project{}, invalid("project_creation_group_mapping_preview_required", "使用权限组映射建项时须重新预检并提交摘要")
	}
	if input.PreviewHash != "" {
		preview, err := plan.preview(ctx, tx, principal, input, true)
		if err != nil {
			return Project{}, err
		}
		if !preview.CanCreate || preview.PreviewHash != input.PreviewHash {
			return Project{}, conflict("stale_project_creation_preview", "项目版本或依赖已变化，请重新预检")
		}
	} else if len(plan.sourceGroupIDs) > 0 {
		groups, err := plan.previewGroups(ctx, tx, principal.TenantID, input.SpaceID, nil, true)
		if err != nil {
			return Project{}, err
		}
		if groups.blocked {
			return Project{}, invalid("project_creation_permission_group_missing", "部分配置引用的权限组在目标空间中不可用")
		}
	}
	config := plan.config
	id, err := newSystemID()
	if err != nil {
		return Project{}, err
	}
	result := Project{ID: id, Name: input.Name, SpaceID: input.SpaceID, LifecycleRevision: 1}
	if plan.templateRevision > 0 {
		result.TemplateID, result.TemplateRevision = input.TemplateID, plan.templateRevision
	}
	if result.SpaceID == "" {
		result.SpaceID = result.ID
		if err := insertSpace(ctx, tx, principal, result.SpaceID, result.Name); err != nil {
			return Project{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, name, space_id, template_id, template_revision)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), NULLIF($6::bigint, 0))`,
		principal.TenantID, result.ID, result.Name, result.SpaceID, result.TemplateID, result.TemplateRevision); err != nil {
		return Project{}, err
	}
	if err := persistProjectGroupMappings(ctx, tx, principal.TenantID, result.ID, input.GroupMappings); err != nil {
		return Project{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
		VALUES ($1, $2, $3, 'admin')`, principal.TenantID, result.ID, principal.MemberID); err != nil {
		return Project{}, err
	}
	scope := configScope{tx: tx, tenant: principal.TenantID, project: result.ID}
	viewIDs, err := restoreSharedViews(ctx, tx, principal, result.ID, plan.sharedViews)
	if err != nil {
		return Project{}, err
	}
	for i := range config.Modules {
		config.Modules[i].DefaultViewID = viewIDs[config.Modules[i].DefaultViewID]
	}
	if err := scope.persist(ctx, ProjectConfig{}, config); err != nil {
		return Project{}, err
	}
	if err := scope.checkModuleDefaultViews(ctx, ProjectConfig{}, config); err != nil {
		return Project{}, err
	}
	if plan.templateRevision > 0 && config.managedDefinitions() {
		if err := recordProjectTemplateUpgradeCreation(ctx, tx, principal, result, input.TemplateParts, viewIDs, config.Modules); err != nil {
			return Project{}, err
		}
	}
	createdData := map[string]any{"spaceId": result.SpaceID}
	var mappedGroups int
	for source, target := range input.GroupMappings {
		if source != target {
			mappedGroups++
		}
	}
	if mappedGroups > 0 {
		createdData["permissionGroupMappingCount"] = mappedGroups
	}
	if input.IncludeSampleData {
		createdData["includeSampleData"] = true
	}
	if config.SpaceReleaseRevision > 0 {
		createdData["spaceReleaseRevision"] = config.SpaceReleaseRevision
	}
	if input.TemplateID != "" {
		createdData["templateId"] = input.TemplateID
	}
	if input.TemplateParts != nil {
		createdData["templateParts"] = *input.TemplateParts
	}
	if result.TemplateRevision > 0 {
		createdData["templateRevision"] = result.TemplateRevision
	}
	if err := appendEvent(ctx, tx, principal, result.ID, "project.created",
		eventResource{Type: "project", ID: result.ID, Revision: 1}, createdData); err != nil {
		return Project{}, err
	}
	if len(input.CrossProjectDateRuleBindings) > 0 {
		if err := persistProjectCrossProjectDateRuleBindings(ctx, tx, principal, result.ID, 1, input.CrossProjectDateRuleBindings); err != nil {
			return Project{}, err
		}
	}
	if config.SpaceReleaseRevision > 0 {
		if err := appendProjectSpaceReleaseAdopted(ctx, tx, principal, result.ID, result.SpaceID, config, 0); err != nil {
			return Project{}, err
		}
	}
	if input.IncludeSampleData {
		if err := seedProjectTemplateSamples(ctx, tx, principal, result.ID, config.Revision, input.TemplateID); err != nil {
			return Project{}, err
		}
	}
	if input.IdempotencyKey != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_creation_idempotency
			(tenant_id, member_id, key, request_hash, project_id) VALUES ($1, $2, $3, $4, $5)`,
			principal.TenantID, principal.MemberID, input.IdempotencyKey, requestHash[:], result.ID); err != nil {
			return Project{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Project{}, err
	}
	return result, nil
}

const templateVisibleToMember = `t.space_id IS NULL OR EXISTS (SELECT 1 FROM space_effective_members m
	WHERE (m.tenant_id, m.space_id, m.member_id) = (t.tenant_id, t.space_id, $2))`

const templateHomeActiveSQL = `(t.space_id IS NULL OR EXISTS (SELECT 1 FROM active_spaces home
	WHERE (home.tenant_id, home.id) = (t.tenant_id, t.space_id)))`

type releaseProjectTemplateSnapshot struct {
	Modules             []Module               `json:"modules"`
	TaskTemplates       []TaskTemplate         `json:"taskTemplates,omitempty"`
	AutomationTemplates []AutomationTemplate   `json:"automationTemplates,omitempty"`
	RecordNumberSeries  []RecordNumberSeries   `json:"recordNumberSeries,omitzero"`
	SharedViews         []templateViewSnapshot `json:"sharedViews,omitempty"`
	Definition          *SpaceConfiguration    `json:"definition,omitempty"`
}

type projectTemplateSource struct {
	config         ProjectConfig
	sharedViews    []templateViewSnapshot
	customRevision int64
	definition     *SpaceConfiguration
}

func loadProjectTemplate(ctx context.Context, tx *sql.Tx, principal Principal, input CreateProjectInput) (projectTemplateSource, error) {
	if builtin, ok := findBuiltinProjectTemplate(input.TemplateID); ok {
		return projectTemplateSource{config: builtin.projectConfig()}, nil
	}
	var raw []byte
	var spaceID string
	var releaseRevision, templateRevision int64
	err := tx.QueryRowContext(ctx, `SELECT published.snapshot, COALESCE(published.space_id, ''),
			COALESCE(published.space_release_revision, 0), published.revision
		FROM project_templates t JOIN project_template_revisions published
			ON (published.tenant_id, published.template_id, published.revision) =
				(t.tenant_id, t.id, COALESCE(NULLIF($4::bigint, 0), t.current_revision))
		WHERE t.tenant_id = $1 AND t.deleted_at IS NULL AND `+templateHomeActiveSQL+` AND (`+templateVisibleToMember+`)
		AND t.id = $3 AND t.current_revision IS NOT NULL`,
		principal.TenantID, principal.MemberID, input.TemplateID, input.TemplateRevision).
		Scan(&raw, &spaceID, &releaseRevision, &templateRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return projectTemplateSource{}, missing("template_not_found", "模板版本不存在或无法访问")
	}
	if err != nil {
		return projectTemplateSource{}, err
	}
	if spaceID != "" {
		if input.SpaceID == "" {
			return projectTemplateSource{}, invalid("space_template_requires_space", "使用空间项目模板时请选择该模板所属空间")
		}
		if input.SpaceID != spaceID {
			return projectTemplateSource{}, invalid("space_template_scope_mismatch", "空间项目模板只能在其所属空间内使用")
		}
	}
	contents, err := decodeProjectTemplateSnapshot(ctx, tx, principal.TenantID, spaceID, releaseRevision, raw)
	if err != nil {
		return projectTemplateSource{}, err
	}
	if contents.independent {
		contents.config.DefinitionSource = templateDefinitionSource(input.TemplateID, templateRevision)
	}
	if contents.release != nil && includesProjectTemplatePart(input.TemplateParts, templatePartTaskTemplates) {
		if err := validateTaskTemplateCreateForms(contents.release.Configuration, contents.config.TaskTemplates); err != nil {
			return projectTemplateSource{}, err
		}
	}
	var definition *SpaceConfiguration
	if contents.release != nil {
		definition = &contents.release.Configuration
	}
	return projectTemplateSource{config: contents.config, sharedViews: contents.views, customRevision: templateRevision, definition: definition}, nil
}
