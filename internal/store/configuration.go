package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/planningkit"
)

// requireConfigAdmin requires a direct project administrator for commands
// such as membership, application grants and cross-space operations.
func requireConfigAdmin(ctx context.Context, tx *sql.Tx, principal Principal, projectID string, write bool) (int64, error) {
	_, revision, role, err := projectAccessWithRole(ctx, tx, principal, projectID, write)
	if err != nil {
		return 0, err
	}
	if role != "admin" {
		return 0, &Error{Code: "project_admin_required", Message: "需要项目管理员权限", Status: 403}
	}
	return revision, nil
}

// manageProjectConfiguration grants project and space administrators authority
// over this project's configuration. memberRole remains the actor's actual
// project role for callers that also need to enforce work item access.
func manageProjectConfiguration(ctx context.Context, tx *sql.Tx, principal Principal, projectID string, write bool) (revision int64, memberRole string, err error) {
	scope, err := recordAuthorizationContext(tx, principal, projectID, "project_definition.manage")
	if err != nil {
		return 0, "", err
	}
	if write {
		if err := lockTenantDirectory(ctx, tx, principal.TenantID, false); err != nil {
			return 0, "", err
		}
	}
	const query = `SELECT COALESCE(p.current_config_revision, 0), p.space_id, COALESCE(m.role, ''), COALESCE(s.role, '')
		FROM projects p
		JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(p.tenant_id,$2)
		LEFT JOIN project_members m ON (m.tenant_id,m.project_id,m.member_id)=(p.tenant_id,p.id,tm.id)
		LEFT JOIN space_effective_members s ON (s.tenant_id,s.space_id,s.member_id)=(p.tenant_id,p.space_id,tm.id)
		WHERE (p.tenant_id,p.id)=($1,$3) AND project_scope_is_active(p.tenant_id,p.id)
		AND (m.role IS NOT NULL OR s.role = 'admin') AND ` + tenantMemberActiveSQL
	var spaceID, projectRole string
	read := func(lock bool) error {
		statement := query
		if lock {
			statement += " FOR UPDATE OF p"
		}
		err := scope.Transaction().QueryRowContext(ctx, statement, scope.Subject().TenantID(), scope.Subject().MemberID(), scope.ProjectID()).
			Scan(&revision, &spaceID, &memberRole, &projectRole)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("project_not_found", "项目不存在或无法访问")
		}
		return err
	}
	if err := read(write); err != nil {
		return 0, "", err
	}
	if write {
		if err := read(false); err != nil {
			return 0, "", err
		}
		if memberRole != "admin" && projectRole == "admin" {
			// Hold the home space after the project to serialize changes to
			// effective space membership with this mutation.
			if err := tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
				principal.TenantID, spaceID).Scan(&spaceID); err != nil {
				return 0, "", err
			}
			if err := read(false); err != nil {
				return 0, "", err
			}
		}
	}
	if memberRole != "admin" && projectRole != "admin" {
		return 0, "", &Error{Code: "project_admin_required", Message: "需要项目或空间管理员权限", Status: 403}
	}
	return revision, memberRole, nil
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
	var automationTemplates []AutomationTemplate
	var numberSeries []RecordNumberSeries
	if revision > 0 {
		var automationJSON, numberSeriesJSON []byte
		if err := tx.QueryRowContext(ctx, `SELECT snapshot->'automationTemplates', snapshot->'recordNumberSeries' FROM project_config_revisions
			WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`, tenantID, projectID, revision).
			Scan(&automationJSON, &numberSeriesJSON); err != nil {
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
	return ProjectConfig{Revision: revision, Types: types, Modules: modules, Relations: relations, TaskTemplates: taskTemplates, AutomationTemplates: automationTemplates,
		RecordNumberSeries: numberSeries}, nil
}

func (s *Store) Config(ctx context.Context, principal Principal, projectID string) (ProjectConfig, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectConfig{}, err
	}
	defer tx.Rollback()
	revision, _, err := manageProjectConfiguration(ctx, tx, principal, projectID, false)
	if err != nil {
		return ProjectConfig{}, err
	}
	result, err := readConfig(ctx, tx, principal.TenantID, projectID, revision)
	if err != nil {
		return ProjectConfig{}, err
	}
	return result, tx.Commit()
}

// ProjectContentInput is the project content edited directly on a project: everything in its
// configuration except the definition, which changes only through definition drafts. A nil
// section keeps the current one.
type ProjectContentInput struct {
	Revision            int64                `json:"revision"`
	Modules             []Module             `json:"modules,omitempty"`
	TaskTemplates       []TaskTemplate       `json:"taskTemplates,omitempty"`
	AutomationTemplates []AutomationTemplate `json:"automationTemplates,omitempty"`
	RecordNumberSeries  []RecordNumberSeries `json:"recordNumberSeries,omitempty"`
}

func (s *Store) PublishConfig(ctx context.Context, principal Principal, projectID string, input ProjectContentInput) (ProjectConfig, error) {
	ctx = s.withNotificationWriter(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectConfig{}, err
	}
	defer tx.Rollback()
	revision, _, err := manageProjectConfiguration(ctx, tx, principal, projectID, true)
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
	definition, err := loadProjectDefinition(ctx, tx, principal.TenantID, projectID, revision)
	if err != nil {
		return ProjectConfig{}, err
	}
	next := previous
	if input.Modules != nil {
		next.Modules = input.Modules
	}
	if input.TaskTemplates != nil {
		next.TaskTemplates = input.TaskTemplates
	}
	if input.AutomationTemplates != nil {
		next.AutomationTemplates = input.AutomationTemplates
	}
	if input.RecordNumberSeries != nil {
		next.RecordNumberSeries = input.RecordNumberSeries
	}
	next.TaskTemplates, err = materializeTaskTemplateResources(next.TaskTemplates, &definition, true)
	if err != nil {
		return ProjectConfig{}, err
	}
	next, err = normalizeConfigWithCatalog(next, &definition)
	if err != nil {
		return ProjectConfig{}, err
	}
	if err := validateTaskTemplateCreateForms(definition, next.TaskTemplates); err != nil {
		return ProjectConfig{}, err
	}
	if err := validateAutomationTemplates(next.AutomationTemplates, next.Types, &definition); err != nil {
		return ProjectConfig{}, err
	}
	scope := configScope{tx: tx, tenant: principal.TenantID, project: projectID}
	if err := scope.checkModuleDefaultViews(ctx, previous, next, &definition, &definition); err != nil {
		return ProjectConfig{}, err
	}
	next.Revision++
	if err := scope.persist(ctx, previous, next, definition, definitionPublication{}); err != nil {
		return ProjectConfig{}, err
	}
	if err := appendEvent(ctx, tx, principal, projectID, "project.config_published",
		eventResource{Type: "project_config", ID: projectID, Revision: next.Revision},
		map[string]int64{"revision": next.Revision}); err != nil {
		return ProjectConfig{}, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectConfig{}, err
	}
	return next, nil
}

func requireTenantMember(ctx context.Context, tx *sql.Tx, principal Principal) error {
	if principal.IsApplication() {
		return applicationOperationForbidden()
	}
	active, err := tenantMemberActive(ctx, tx, principal.TenantID, principal.MemberID)
	if err == nil && !active {
		return tenantMembershipRequired()
	}
	return err
}

func tenantMembershipRequired() error {
	return &Error{Code: "tenant_membership_required", Message: "需要组织成员权限", Status: 403}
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
		err := row.Scan(&item.ID, &item.Name, &item.Description, &item.SpaceID, &item.Revision, &item.LifecycleRevision)
		return item, err
	}, `SELECT t.id, published.name, published.description, published.space_id, published.revision, t.lifecycle_revision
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
	ctx = s.withNotificationWriter(ctx)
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
		// Keep the space authorization ahead of peer checks without taking a
		// space lock before the peer project locks.
		if _, err := spaceAccess(ctx, tx, principal, input.SpaceID, false); err != nil {
			return Project{}, err
		}
		writer, err := s.planningWriterOrErr()
		if err != nil {
			return Project{}, err
		}
		if err := writer.LockPeerProjects(ctx, tx, PlanningActor(principal), "", input.CrossProjectDateRuleBindings); err != nil {
			if planningkit.IsProjectCrossProjectDateRuleBindingUnavailable(err) {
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, name, space_id, template_id, template_revision)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), NULLIF($6::bigint, 0))`,
		principal.TenantID, result.ID, result.Name, result.SpaceID, result.TemplateID, result.TemplateRevision); err != nil {
		return Project{}, err
	}
	if err := writeCatalogSearchTitle(ctx, tx, principal.TenantID, result.ID, "project", result.ID, result.Name); err != nil {
		return Project{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
		VALUES ($1, $2, $3, 'admin')`, principal.TenantID, result.ID, principal.MemberID); err != nil {
		return Project{}, err
	}
	scope := configScope{tx: tx, tenant: principal.TenantID, project: result.ID}
	viewIDs, err := restoreSharedViews(ctx, tx, principal, result.ID, plan.sharedViews, plan.definition)
	if err != nil {
		return Project{}, err
	}
	if result.TemplateRevision > 0 {
		if err := scope.saveProjectTemplateBindings(ctx, viewIDs, input.GroupMappings); err != nil {
			return Project{}, err
		}
	}
	for i := range config.Modules {
		config.Modules[i].DefaultViewID = viewIDs[config.Modules[i].DefaultViewID]
	}
	if err := scope.persist(ctx, ProjectConfig{}, config, *plan.definition, definitionPublication{}); err != nil {
		return Project{}, err
	}
	if err := scope.checkModuleDefaultViews(ctx, ProjectConfig{}, config, nil, plan.definition); err != nil {
		return Project{}, err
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
		writer, err := s.planningWriterOrErr()
		if err != nil {
			return Project{}, err
		}
		if err := writer.PersistBindings(ctx, tx, PlanningActor(principal), result.ID, 1, input.CrossProjectDateRuleBindings); err != nil {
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

const templateVisibleToMember = `EXISTS (SELECT 1 FROM space_effective_members m
	WHERE (m.tenant_id, m.space_id, m.member_id) = (t.tenant_id, t.space_id, $2))`

const templateHomeActiveSQL = `EXISTS (SELECT 1 FROM active_spaces home
	WHERE (home.tenant_id, home.id) = (t.tenant_id, t.space_id))`

// projectTemplateSource is the template version a new project copies; revision is zero for a
// built-in template.
type projectTemplateSource struct {
	contents projectTemplateContents
	revision int64
}

func loadProjectTemplate(ctx context.Context, tx *sql.Tx, principal Principal, input CreateProjectInput) (projectTemplateSource, error) {
	if builtin, ok := findBuiltinProjectTemplate(input.TemplateID); ok {
		contents, err := builtin.contents()
		return projectTemplateSource{contents: contents}, err
	}
	var raw []byte
	var spaceID string
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT published.snapshot, published.space_id, published.revision
		FROM project_templates t JOIN project_template_revisions published
			ON (published.tenant_id, published.template_id, published.revision) =
				(t.tenant_id, t.id, COALESCE(NULLIF($4::bigint, 0), t.current_revision))
		WHERE t.tenant_id = $1 AND t.deleted_at IS NULL AND `+templateHomeActiveSQL+` AND (`+templateVisibleToMember+`)
		AND t.id = $3 AND t.current_revision IS NOT NULL`,
		principal.TenantID, principal.MemberID, input.TemplateID, input.TemplateRevision).
		Scan(&raw, &spaceID, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return projectTemplateSource{}, missing("template_not_found", "模板版本不存在或无法访问")
	}
	if err != nil {
		return projectTemplateSource{}, err
	}
	if input.SpaceID != spaceID {
		return projectTemplateSource{}, invalid("space_template_scope_mismatch", "空间项目模板只能在其所属空间内使用")
	}
	contents, err := decodeProjectTemplateSnapshot(raw)
	return projectTemplateSource{contents: contents, revision: revision}, err
}
